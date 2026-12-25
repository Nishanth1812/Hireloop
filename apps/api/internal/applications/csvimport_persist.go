package applications

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
)

// CSVImportRetentionWindow is the replay window for a CSV import operation.
// It matches the 7-day default of cleanup_csv_import_operations() in migration
// 019. A retry with the same operation ID is guaranteed to return the saved
// result only within this window; afterwards it is treated as a new operation
// and the caller must generate a fresh random ID. Clients are told this window
// so a lost response can be retried safely.
const CSVImportRetentionWindow = 7 * 24 * time.Hour

var (
	// ErrCSVImportConflict means the owner already used this operation ID with
	// a different selected payload or decisions. The recorded result is never
	// overwritten.
	ErrCSVImportConflict = errors.New("csv import: operation ID reused with a different payload")

	// ErrCSVImportInvalidOperation means the operation ID is not a valid UUID.
	ErrCSVImportInvalidOperation = errors.New("csv import: invalid operation ID")

	// ErrCSVImportInvalid means the confirmation itself is malformed: an
	// unknown row, an invalid selected row, or a missing/illegal decision.
	ErrCSVImportInvalid = errors.New("csv import: invalid confirmation")

	// ErrCSVImportStaleReview means a possible match changed after the review.
	// The caller must show a fresh review and generate a new operation ID.
	ErrCSVImportStaleReview = errors.New("csv import: possible matches changed since review")
)

// CSVImportOutcome is the durable result of one confirmation. IDs are the new
// application IDs in selection order. Replayed reports that the operation had
// already committed and its saved result was returned instead of creating rows.
type CSVImportOutcome struct {
	OperationID string   `json:"operation_id"`
	IDs         []string `json:"ids"`
	Replayed    bool     `json:"replayed"`
}

// NewCSVImportOperationID returns a fresh random version-4 UUID for one
// intentional confirmation. Generate a new ID for every confirmation; a retry
// must resend the exact same ID instead of generating another one.
func NewCSVImportOperationID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("csv import: operation id: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// csvImportDigestPayload is the canonical form hashed into request_digest.
// Struct fields are emitted in declaration order and decisions are sorted by
// row number, so encoding/json produces a byte-for-byte identical encoding for
// the same selection and decisions. The version tag lets a future format be
// rejected explicitly instead of being mistaken for the old one.
type csvImportDigestPayload struct {
	Version   string                 `json:"v"`
	Selected  []CSVImportSelectedRow `json:"rows"`
	Decisions []CSVImportDecision    `json:"decisions"`
}

const csvImportDigestVersion = "csv-import-v2"

// CanonicalCSVDigest returns the lowercase hex SHA-256 digest of the exact
// selected rows and reviewer decisions. Rows must already be normalized
// (Input.Valid trims in place). Any change to a selected value, its row number
// or a decision changes the digest; providing a different operation ID does
// not, which lets an intentional repeat reuse the same rows. No raw CSV or
// preview payload leaves this function.
func CanonicalCSVDigest(selected []CSVImportSelectedRow, decisions []CSVImportDecision) (string, error) {
	if len(selected) == 0 {
		return "", errors.New("csv import: no selected rows")
	}
	data, err := json.Marshal(csvImportDigestPayload{
		Version:   csvImportDigestVersion,
		Selected:  selected,
		Decisions: canonicalCSVIDecisions(decisions),
	})
	if err != nil {
		return "", fmt.Errorf("csv import: canonical payload: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// canonicalCSVIDecisions returns a deterministic copy, so a retry can send
// acknowledgements in any order without changing the request digest.
func canonicalCSVIDecisions(decisions []CSVImportDecision) []CSVImportDecision {
	canonical := make([]CSVImportDecision, 0, len(decisions))
	canonical = append(canonical, decisions...)
	sort.Slice(canonical, func(left, right int) bool {
		if canonical[left].RowNumber != canonical[right].RowNumber {
			return canonical[left].RowNumber < canonical[right].RowNumber
		}
		if canonical[left].Decision != canonical[right].Decision {
			return canonical[left].Decision < canonical[right].Decision
		}
		return canonical[left].MatchKey < canonical[right].MatchKey
	})
	return canonical
}

// ConfirmCSVImport persists one confirmed batch. It must be called BEFORE any
// duplicate/match recheck: an operation that was already saved is replayed
// straight from its record, so its own newly created rows cannot be mistaken
// for changed matches that need renewed review.
//
// The owner is the verified session subject; never a client-supplied value.
// The caller generates a fresh random operationID for each intentional import
// and resends the identical ID, owner, review and decisions on a retry. Reusing
// the ID with different rows or decisions returns ErrCSVImportConflict. A
// different ID is an intentional repeat and creates a new batch even when the
// rows are identical.
//
// The claim, possible-match recheck, all selected rows, their normal `created`
// events and the operation record commit in ONE transaction. The claim's
// deletion guard takes the owner advisory lock on the same statement, so a
// recheck cannot race another write or an account erasure. Changed matches,
// including a match that newly appears on a row with no acknowledgement,
// return ErrCSVImportStaleReview and roll the transaction back with no writes.
func (s PostgresStore) ConfirmCSVImport(ctx context.Context, userID, operationID string, review CSVImportReview) (CSVImportOutcome, error) {
	if s.DB == nil {
		return CSVImportOutcome{}, errors.New("csv import: store unavailable")
	}
	return confirmCSVImport(ctx, s.DB, userID, operationID, review)
}

func confirmCSVImport(ctx context.Context, db *sql.DB, userID, operationID string, review CSVImportReview) (CSVImportOutcome, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return CSVImportOutcome{}, fmt.Errorf("%w: owner required", ErrCSVImportInvalid)
	}
	if !ValidID(operationID) {
		return CSVImportOutcome{}, fmt.Errorf("%w: %q", ErrCSVImportInvalidOperation, operationID)
	}
	if len(review.Rows) > CSVImportMaxRows || len(review.Selected) > CSVImportMaxRows || len(review.Decisions) > CSVImportMaxRows {
		return CSVImportOutcome{}, fmt.Errorf("%w: too many rows or decisions (maximum %d)", ErrCSVImportInvalid, CSVImportMaxRows)
	}
	if len(review.Selected) == 0 {
		return CSVImportOutcome{}, fmt.Errorf("%w: no selected rows", ErrCSVImportInvalid)
	}

	rows := csvNormalizedRows(review.Rows)
	rowByNumber := make(map[int]Input, len(rows))
	for _, row := range rows {
		if row.RowNumber <= 0 {
			return CSVImportOutcome{}, fmt.Errorf("%w: invalid row number", ErrCSVImportInvalid)
		}
		if _, exists := rowByNumber[row.RowNumber]; exists {
			return CSVImportOutcome{}, fmt.Errorf("%w: duplicate row number %d", ErrCSVImportInvalid, row.RowNumber)
		}
		rowByNumber[row.RowNumber] = row.Application
	}

	// Only selected rows are inserted. A selected row must pass the same
	// validation as application creation; invalid unselected rows are fine.
	selected := make([]CSVImportSelectedRow, 0, len(review.Selected))
	selectedNumbers := make(map[int]bool, len(review.Selected))
	for _, rowNumber := range review.Selected {
		if selectedNumbers[rowNumber] {
			return CSVImportOutcome{}, fmt.Errorf("%w: duplicate selected row %d", ErrCSVImportInvalid, rowNumber)
		}
		selectedNumbers[rowNumber] = true
		in, exists := rowByNumber[rowNumber]
		if !exists {
			return CSVImportOutcome{}, fmt.Errorf("%w: unknown selected row %d", ErrCSVImportInvalid, rowNumber)
		}
		if !in.Valid() {
			return CSVImportOutcome{}, fmt.Errorf("%w: selected row %d is invalid", ErrCSVImportInvalid, rowNumber)
		}
		selected = append(selected, CSVImportSelectedRow{RowNumber: rowNumber, Application: in})
	}

	decisions := canonicalCSVIDecisions(review.Decisions)
	seenDecisions := make(map[int]bool, len(decisions))
	for _, decision := range decisions {
		if _, exists := rowByNumber[decision.RowNumber]; !exists {
			return CSVImportOutcome{}, fmt.Errorf("%w: decision for unknown row %d", ErrCSVImportInvalid, decision.RowNumber)
		}
		if seenDecisions[decision.RowNumber] {
			return CSVImportOutcome{}, fmt.Errorf("%w: duplicate decision for row %d", ErrCSVImportInvalid, decision.RowNumber)
		}
		if decision.Decision != CSVDecisionKeep && decision.Decision != CSVDecisionSkip {
			return CSVImportOutcome{}, fmt.Errorf("%w: unknown decision %q", ErrCSVImportInvalid, decision.Decision)
		}
		// Fingerprints are opaque, fixed-size server-issued values. Reject
		// invented encodings before they enter the request digest; the exact
		// comparison below remains authoritative.
		if !ValidCSVMatchKey(decision.MatchKey) {
			return CSVImportOutcome{}, fmt.Errorf("%w: malformed match key for row %d", ErrCSVImportInvalid, decision.RowNumber)
		}
		if selectedNumbers[decision.RowNumber] && decision.Decision != CSVDecisionKeep {
			return CSVImportOutcome{}, fmt.Errorf("%w: selected row %d was skipped", ErrCSVImportInvalid, decision.RowNumber)
		}
		seenDecisions[decision.RowNumber] = true
	}

	digest, err := CanonicalCSVDigest(selected, decisions)
	if err != nil {
		return CSVImportOutcome{}, err
	}

	if db == nil {
		return CSVImportOutcome{}, errors.New("csv import: store unavailable")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return CSVImportOutcome{}, err
	}
	defer tx.Rollback()

	// Claim the operation. The (user_id, id) primary key is the database
	// uniqueness boundary: a concurrent request for the same key blocks here
	// until the winner commits (or rolls back). The deletion guard BEFORE
	// INSERT trigger takes the owner advisory lock on this same statement, so
	// an account erasure cannot slip between the claim and the writes.
	var claimed string
	err = tx.QueryRowContext(ctx, `
		INSERT INTO csv_import_operations (id, user_id, request_digest, result_ids)
		VALUES ($1, $2, $3, '{}')
		ON CONFLICT (user_id, id) DO NOTHING
		RETURNING id`, operationID, userID, digest).Scan(&claimed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return CSVImportOutcome{}, fmt.Errorf("csv import: claim operation: %w", err)
	}

	if errors.Is(err, sql.ErrNoRows) {
		// Someone else owns this key. Read the saved result immediately,
		// before any duplicate or match logic, and never re-run creation.
		var savedDigest string
		var savedIDs []string
		if err := tx.QueryRowContext(ctx, `
			SELECT request_digest, result_ids::text[]
			FROM csv_import_operations WHERE user_id = $1 AND id = $2`,
			userID, operationID).Scan(&savedDigest, pq.Array(&savedIDs)); err != nil {
			return CSVImportOutcome{}, fmt.Errorf("csv import: read operation: %w", err)
		}
		if savedDigest != digest {
			return CSVImportOutcome{}, fmt.Errorf("%w: operation %s", ErrCSVImportConflict, operationID)
		}
		if len(savedIDs) == 0 {
			return CSVImportOutcome{}, errors.New("csv import: operation has no recorded result")
		}
		return CSVImportOutcome{OperationID: operationID, IDs: savedIDs, Replayed: true}, nil
	}

	// The claim holds the owner advisory lock, so this recheck and the writes
	// below observe one serialized view. All owner application writes take the
	// same lock from migration 017's deletion guard, so no other confirmation
	// can add a matching row between the recheck and the inserts.
	matches, err := csvMatches(ctx, tx, userID, rows)
	if err != nil {
		return CSVImportOutcome{}, err
	}
	if err := csvVerifyReviewMatches(rows, matches, review.Selected, decisions); err != nil {
		return CSVImportOutcome{}, err
	}

	ids, err := insertCSVRows(ctx, tx, userID, selected)
	if err != nil {
		return CSVImportOutcome{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE csv_import_operations SET result_ids = $3::uuid[]
		WHERE user_id = $1 AND id = $2`, userID, operationID, ids); err != nil {
		return CSVImportOutcome{}, fmt.Errorf("csv import: record result: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return CSVImportOutcome{}, err
	}
	return CSVImportOutcome{OperationID: operationID, IDs: ids, Replayed: false}, nil
}

// insertCSVRows writes the selected applications and their creation events in
// two statements and returns the new ids in selection order. The ids are made
// here because INSERT ... RETURNING does not promise input order.
func insertCSVRows(ctx context.Context, tx *sql.Tx, userID string, selected []CSVImportSelectedRow) ([]string, error) {
	const fields = 11
	ids := make([]string, len(selected))
	columns := make([][]string, fields)
	for i := range columns {
		columns[i] = make([]string, len(selected))
	}
	for i, row := range selected {
		id, err := NewCSVImportOperationID()
		if err != nil {
			return nil, err
		}
		ids[i] = id
		in := row.Application
		for column, value := range [fields]string{in.Company, in.Role, in.Status, in.Source, in.Address, in.URL,
			in.Channel, in.JobID, in.AppliedOn, in.ApplicationEmail, in.Notes} {
			columns[column][i] = value
		}
	}
	args := []any{userID, ids}
	for _, column := range columns {
		args = append(args, column)
	}
	// Empty optional values become SQL NULL, matching Create. Rows and their
	// creation events commit together, so the ledger is never missing.
	if _, err := tx.ExecContext(ctx, `INSERT INTO applications
		(user_id, id, company, role, status, source, address, url, channel, job_id, applied_on, application_email, notes)
		SELECT $1, r.id, r.company, r.role, r.status, r.source, r.address, r.url,
			NULLIF(r.channel, ''), r.job_id, NULLIF(r.applied_on, '')::date, r.application_email, r.notes
		FROM unnest($2::uuid[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[],
			$9::text[], $10::text[], $11::text[], $12::text[], $13::text[])
			AS r(id, company, role, status, source, address, url, channel, job_id, applied_on, application_email, notes)`,
		args...); err != nil {
		return nil, fmt.Errorf("csv import: create applications: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO application_events (user_id, application_id, event_type, to_status)
		SELECT $1, r.id, $2, r.status FROM unnest($3::uuid[], $4::text[]) AS r(id, status)`,
		userID, EventCreated, ids, columns[2]); err != nil {
		return nil, fmt.Errorf("csv import: creation events: %w", err)
	}
	return ids, nil
}

// csvVerifyReviewMatches recomputes every acknowledgement from the current
// matches and demands an explicit keep for rows flagged now. It has no database
// dependency so the stale-review invariants stay directly testable. Callers
// must have validated the row numbers before invoking it.
func csvVerifyReviewMatches(rows []CSVImportSelectedRow, matches [][]CSVPossibleMatch, selected []int, decisions []CSVImportDecision) error {
	indexByNumber := make(map[int]int, len(rows))
	for i, row := range rows {
		indexByNumber[row.RowNumber] = i
	}
	decisionByNumber := make(map[int]CSVImportDecision, len(decisions))
	for _, decision := range decisions {
		i, ok := indexByNumber[decision.RowNumber]
		if !ok || i >= len(matches) {
			return fmt.Errorf("%w: decision for unknown row %d", ErrCSVImportInvalid, decision.RowNumber)
		}
		if decision.MatchKey != CSVMatchKey(matches[i]) {
			return fmt.Errorf("%w: row %d", ErrCSVImportStaleReview, decision.RowNumber)
		}
		decisionByNumber[decision.RowNumber] = decision
	}
	for _, rowNumber := range selected {
		i, ok := indexByNumber[rowNumber]
		if !ok || i >= len(matches) {
			return fmt.Errorf("%w: unknown selected row %d", ErrCSVImportInvalid, rowNumber)
		}
		if len(matches[i]) == 0 {
			continue
		}
		decision, ok := decisionByNumber[rowNumber]
		if !ok {
			// The reviewer acknowledged no matches for this row. It is flagged
			// now, so matches appeared after review: a fresh review and a fresh
			// operation ID are required. Never import it silently.
			return fmt.Errorf("%w: row %d has a new match without an acknowledgement", ErrCSVImportStaleReview, rowNumber)
		}
		if decision.Decision != CSVDecisionKeep {
			return fmt.Errorf("%w: row %d needs an explicit keep decision", ErrCSVImportInvalid, rowNumber)
		}
	}
	return nil
}

// CleanupCSVImportOperations deletes operation records older than the replay
// window and returns the number removed. It calls the same database function
// the worker runs, and is exposed so operators can verify retention bounds.
func CleanupCSVImportOperations(ctx context.Context, db *sql.DB) (int, error) {
	if db == nil {
		return 0, errors.New("csv import: store unavailable")
	}
	var deleted int
	err := db.QueryRowContext(ctx, `SELECT cleanup_csv_import_operations()`).Scan(&deleted)
	return deleted, err
}
