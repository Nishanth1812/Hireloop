package applications

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// CSVImportSelectedRow is one parsed CSV row with its physical row number. The
// number is the stable identity a reviewer sees in the preview and the key used
// by the confirm request for per-row decisions.
type CSVImportSelectedRow struct {
	RowNumber   int   `json:"row_number"`
	Application Input `json:"application"`
}

// CSVPossibleMatch is a suggestion only. ID is opaque to the UI: existing
// applications use their UUID, while a duplicate inside the uploaded file uses
// `row:<physical row number>`. Nothing is ever merged or overwritten from it.
type CSVPossibleMatch struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// CSVImportDecision is an explicit reviewer choice for one flagged row.
// MatchKey is the fingerprint of the matches the reviewer actually saw; the
// server recomputes it from the current data before writing anything.
type CSVImportDecision struct {
	RowNumber int    `json:"row_number"`
	Decision  string `json:"decision"`
	MatchKey  string `json:"match_key"`
}

// CSVImportReview is the complete confirmation snapshot: every parsed row (so
// in-file matches can be recomputed), the rows selected for creation, and the
// reviewer's explicit decisions. The server never stores this payload.
type CSVImportReview struct {
	Rows      []CSVImportSelectedRow `json:"rows"`
	Selected  []int                  `json:"selected_rows"`
	Decisions []CSVImportDecision    `json:"acknowledgements"`
}

const (
	CSVDecisionKeep = "keep"
	CSVDecisionSkip = "skip"

	// CSVMatchKeyEmpty is the stable, documented fingerprint for a row with no
	// possible matches. A reviewer acknowledges such a row with exactly this
	// value; the client never invents a fingerprint.
	CSVMatchKeyEmpty = ""

	// CSVImportMaxMatchKeyLength bounds an opaque review fingerprint sent by a
	// client. A real key is CSVMatchKeyEmpty or 64 lowercase hex characters.
	CSVImportMaxMatchKeyLength = sha256.Size * 2
)

// CSVMatchKey returns the canonical, bounded fingerprint of a set of possible
// matches. IDs are sorted, then hashed as an unambiguous sequence of 8-byte
// big-endian length prefixes followed by raw ID bytes. The result is always 64
// lowercase hex characters, however many matches a file produces, so a
// duplicate-heavy file cannot create an unbounded acknowledgement. Preview
// exposes this value as match_key and confirm recomputes it; clients must copy
// it verbatim rather than reconstructing it from match IDs.
func CSVMatchKey(matches []CSVPossibleMatch) string {
	if len(matches) == 0 {
		return CSVMatchKeyEmpty
	}
	ids := make([]string, 0, len(matches))
	for _, match := range matches {
		ids = append(ids, match.ID)
	}
	sort.Strings(ids)
	h := sha256.New()
	var prefix [8]byte
	for _, id := range ids {
		binary.BigEndian.PutUint64(prefix[:], uint64(len(id)))
		_, _ = h.Write(prefix[:])
		_, _ = h.Write([]byte(id))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ValidCSVMatchKey reports whether key is a well-formed server-issued
// fingerprint. It rejects client-invented encodings before they enter the
// request digest; correctness is still enforced by recomputation at confirm.
func ValidCSVMatchKey(key string) bool {
	if key == CSVMatchKeyEmpty {
		return true
	}
	if len(key) != CSVImportMaxMatchKeyLength {
		return false
	}
	for _, char := range key {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// csvBusinessKey is the documented possible-match rule: exact company, role,
// job_id and applied_on. Blank job_id / applied_on match only blank values,
// never a provided one. Values are already trimmed by Input.Valid. NUL cannot
// appear in a validated field, so it is a safe separator.
func csvBusinessKey(in Input) string {
	return strings.Join([]string{in.Company, in.Role, in.JobID, in.AppliedOn}, "\x00")
}

func csvMatchLabel(in Input) string {
	return in.Company + " — " + in.Role
}

type csvQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// CSVImportMatches finds owner-scoped possible matches for every parsed row.
// Existing applications are read only by their business-key columns; no raw
// CSV or preview payload is stored. Both *sql.DB and *sql.Tx satisfy csvQueryer,
// so preview and the confirmation transaction share one implementation.
func (s PostgresStore) CSVImportMatches(ctx context.Context, userID string, rows []CSVImportSelectedRow) ([][]CSVPossibleMatch, error) {
	if s.DB == nil {
		return nil, errors.New("csv import: store unavailable")
	}
	return csvMatches(ctx, s.DB, userID, rows)
}

// Normalize a copy before matching: the parser may have produced values with
// surrounding whitespace, and existing rows are stored in trimmed form.
func csvNormalizedRows(rows []CSVImportSelectedRow) []CSVImportSelectedRow {
	normalized := make([]CSVImportSelectedRow, len(rows))
	copy(normalized, rows)
	for i := range normalized {
		_ = normalized[i].Application.Valid()
	}
	return normalized
}

func csvMatches(ctx context.Context, q csvQueryer, userID string, rows []CSVImportSelectedRow) ([][]CSVPossibleMatch, error) {
	normalized := csvNormalizedRows(rows)
	result := make([][]CSVPossibleMatch, len(normalized))
	if len(normalized) == 0 {
		return result, nil
	}

	existing := make(map[string][]CSVPossibleMatch)
	companies, roles := make([]string, len(normalized)), make([]string, len(normalized))
	for i, row := range normalized {
		companies[i], roles[i] = row.Application.Company, row.Application.Role
	}
	dbRows, err := q.QueryContext(ctx, `
		SELECT id, company, role, COALESCE(job_id, ''), COALESCE(applied_on::text, '')
		FROM applications WHERE user_id = $1
		  AND (company, role) IN (SELECT * FROM unnest($2::text[], $3::text[]))`, userID, companies, roles)
	if err != nil {
		return nil, fmt.Errorf("csv import: match lookup: %w", err)
	}
	for dbRows.Next() {
		var id, company, role, jobID, appliedOn string
		if err := dbRows.Scan(&id, &company, &role, &jobID, &appliedOn); err != nil {
			_ = dbRows.Close()
			return nil, fmt.Errorf("csv import: scan match: %w", err)
		}
		in := Input{Company: company, Role: role, JobID: jobID, AppliedOn: appliedOn}
		if in.Company == "" || in.Role == "" {
			continue
		}
		key := csvBusinessKey(in)
		existing[key] = append(existing[key], CSVPossibleMatch{ID: id, Label: csvMatchLabel(in)})
	}
	if err := dbRows.Err(); err != nil {
		_ = dbRows.Close()
		return nil, fmt.Errorf("csv import: match rows: %w", err)
	}
	_ = dbRows.Close()

	// Rows in the same file that share a business key are also suggestions.
	// The physical row number is stable between preview and a retry of the
	// same file, but never identifies an existing record to overwrite.
	inFile := make(map[string][]int)
	for _, row := range normalized {
		if row.Application.Company == "" || row.Application.Role == "" {
			continue
		}
		key := csvBusinessKey(row.Application)
		inFile[key] = append(inFile[key], row.RowNumber)
	}

	for i, row := range normalized {
		if row.Application.Company == "" || row.Application.Role == "" {
			continue
		}
		key := csvBusinessKey(row.Application)
		matches := make([]CSVPossibleMatch, 0, len(existing[key])+len(inFile[key]))
		matches = append(matches, existing[key]...)
		for _, rowNumber := range inFile[key] {
			if rowNumber == row.RowNumber {
				continue
			}
			matches = append(matches, CSVPossibleMatch{
				ID:    fmt.Sprintf("row:%d", rowNumber),
				Label: fmt.Sprintf("Row %d in this file: %s", rowNumber, csvMatchLabel(row.Application)),
			})
		}
		sort.Slice(matches, func(left, right int) bool { return matches[left].ID < matches[right].ID })
		result[i] = matches
	}
	return result, nil
}
