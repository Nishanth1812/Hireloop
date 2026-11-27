package applications

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func csvImportRows() []Input {
	return []Input{
		{Company: "Acme Corp", Role: "Engineer", Status: StatusApplied, Channel: "campus", AppliedOn: "2026-01-15"},
		{Company: "Globex Inc", Role: "Designer", Status: StatusSaved},
	}
}

// csvReview wraps plain rows in the confirmation snapshot the store now
// expects. Row numbers mirror the physical CSV rows a preview would show.
func csvReview(rows []Input) CSVImportReview {
	review := CSVImportReview{Rows: make([]CSVImportSelectedRow, len(rows)), Selected: make([]int, len(rows))}
	for i, in := range rows {
		rowNumber := i + 2
		review.Rows[i] = CSVImportSelectedRow{RowNumber: rowNumber, Application: in}
		review.Selected[i] = rowNumber
	}
	return review
}

func csvRowsDigest(t *testing.T, rows []Input) string {
	t.Helper()
	review := csvReview(rows)
	digest, err := CanonicalCSVDigest(review.Rows, nil)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	return digest
}

func TestNewCSVImportOperationIDIsFreshAndValid(t *testing.T) {
	first, err := NewCSVImportOperationID()
	if err != nil {
		t.Fatalf("generate id: %v", err)
	}
	second, err := NewCSVImportOperationID()
	if err != nil {
		t.Fatalf("generate second id: %v", err)
	}
	if !ValidID(first) || !ValidID(second) {
		t.Fatalf("generated ids are not UUIDs: %q, %q", first, second)
	}
	if first == second {
		t.Fatal("two confirmations must not share an operation ID")
	}
}

func TestCanonicalCSVDigestIsDeterministicAndPayloadBound(t *testing.T) {
	rows := csvImportRows()
	first, err := CanonicalCSVDigest(csvReview(rows).Rows, nil)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	second, err := CanonicalCSVDigest(csvReview(rows).Rows, nil)
	if err != nil {
		t.Fatalf("digest again: %v", err)
	}
	if first != second {
		t.Fatalf("digest is not deterministic: %q vs %q", first, second)
	}
	if len(first) != 64 || strings.ToLower(first) != first {
		t.Fatalf("digest is not lowercase hex SHA-256: %q", first)
	}

	changed := csvImportRows()
	changed[1].Role = "Staff Designer"
	other, err := CanonicalCSVDigest(csvReview(changed).Rows, nil)
	if err != nil {
		t.Fatalf("changed digest: %v", err)
	}
	if other == first {
		t.Fatal("changing a selected row must change the digest")
	}

	// Decisions are part of the binding payload, and their order is not.
	decisions := []CSVImportDecision{
		{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: "a"},
		{RowNumber: 3, Decision: CSVDecisionKeep, MatchKey: "b"},
	}
	withDecisions, err := CanonicalCSVDigest(csvReview(rows).Rows, decisions)
	if err != nil {
		t.Fatalf("digest with decisions: %v", err)
	}
	if withDecisions == first {
		t.Fatal("changing a decision must change the digest")
	}
	reordered, err := CanonicalCSVDigest(csvReview(rows).Rows, []CSVImportDecision{decisions[1], decisions[0]})
	if err != nil {
		t.Fatalf("reordered digest: %v", err)
	}
	if reordered != withDecisions {
		t.Fatal("decision order must not change the digest")
	}
	if _, err := CanonicalCSVDigest(nil, nil); err == nil {
		t.Fatal("empty selection must not produce a digest")
	}
}

func TestConfirmCSVImportValidatesBeforeTouchingStore(t *testing.T) {
	var store PostgresStore
	if _, err := store.ConfirmCSVImport(context.Background(), "owner", "00000000-0000-0000-0000-000000000001", csvReview(csvImportRows())); err == nil {
		t.Fatal("nil store must fail cleanly")
	}
	ctx := context.Background()
	if _, err := confirmCSVImport(ctx, nil, "owner", "00000000-0000-0000-0000-000000000001", csvReview(csvImportRows())); err == nil {
		t.Fatal("nil database must fail cleanly")
	}
	if _, err := confirmCSVImport(ctx, nil, "owner", "not-a-uuid", csvReview(csvImportRows())); !errors.Is(err, ErrCSVImportInvalidOperation) {
		t.Fatalf("invalid operation id error = %v, want ErrCSVImportInvalidOperation", err)
	}
	if _, err := confirmCSVImport(ctx, nil, "  ", "00000000-0000-0000-0000-000000000001", csvReview(csvImportRows())); err == nil {
		t.Fatal("blank owner must be rejected")
	}
	invalid := csvImportRows()
	invalid[0].Status = "invalid-stage"
	if _, err := confirmCSVImport(ctx, nil, "owner", "00000000-0000-0000-0000-000000000001", csvReview(invalid)); err == nil {
		t.Fatal("invalid selected row must be rejected")
	}
}

// openCSVImportStore reuses the shared opt-in SQL harness and adds cleanup for
// the operation records these tests create. It never connects unless the test
// database variable is set explicitly.
func openCSVImportStore(t *testing.T) (PostgresStore, *sql.DB, string) {
	t.Helper()
	store, db, owner := openIntegrationStore(t)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM csv_import_operations WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup csv import operations: %v", err)
		}
	})
	return store, db, owner
}

func countCSVApplications(t *testing.T, ctx context.Context, db *sql.DB, owner string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM applications WHERE user_id = $1`, owner).Scan(&n); err != nil {
		t.Fatalf("count applications: %v", err)
	}
	return n
}

func countCSVEvents(t *testing.T, ctx context.Context, db *sql.DB, owner, applicationID string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM application_events WHERE user_id = $1 AND application_id = $2`, owner, applicationID).Scan(&n); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}

// TestCSVImportConfirmBatchCreates ApplicationsAndCreationEvents proves the
// whole selected batch and its normal creation history commit together.
func TestCSVImportConfirmBatchCreatesApplicationsAndCreationEvents(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	rows := csvImportRows()
	outcome, err := store.ConfirmCSVImport(ctx, owner, "00000000-0000-0000-0000-000000000001", csvReview(rows))
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if outcome.Replayed || len(outcome.IDs) != len(rows) {
		t.Fatalf("outcome = %+v, want a fresh batch of %d rows", outcome, len(rows))
	}
	if countCSVApplications(t, ctx, db, owner) != len(rows) {
		t.Fatal("not every selected row was created")
	}
	for i, id := range outcome.IDs {
		if !ValidID(id) {
			t.Fatalf("result id %q is not a UUID", id)
		}
		if got := countCSVEvents(t, ctx, db, owner, id); got != 1 {
			t.Fatalf("application %d has %d events, want one creation event", i, got)
		}
		var eventType, toStatus string
		if err := db.QueryRowContext(ctx, `SELECT event_type, to_status FROM application_events WHERE application_id = $1`, id).Scan(&eventType, &toStatus); err != nil {
			t.Fatalf("read creation event: %v", err)
		}
		if eventType != EventCreated || toStatus != rows[i].Status {
			t.Fatalf("creation event = (%q, %q), want (%q, %q)", eventType, toStatus, EventCreated, rows[i].Status)
		}
	}
}

// TestCSVImportConfirmReplaysBeforeDuplicateRecheck proves a lost response
// returns the saved IDs without creating a second batch, even though the first
// batch's own rows would now look like matches.
func TestCSVImportConfirmReplaysBeforeDuplicateRecheck(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const opID = "00000000-0000-0000-0000-000000000002"
	rows := csvImportRows()
	first, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(rows))
	if err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	replay, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(rows))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !replay.Replayed {
		t.Fatal("replay must be reported as replayed")
	}
	if replay.OperationID != opID || len(replay.IDs) != len(first.IDs) {
		t.Fatalf("replay = %+v, first = %+v", replay, first)
	}
	for i := range first.IDs {
		if replay.IDs[i] != first.IDs[i] {
			t.Fatalf("replay id %d changed: %q vs %q", i, replay.IDs[i], first.IDs[i])
		}
	}
	if got := countCSVApplications(t, ctx, db, owner); got != len(rows) {
		t.Fatalf("replay created %d total applications, want %d", got, len(rows))
	}
}

// TestCSVImportConfirmConflictAndIntentionalRepeat pins both sides of the
// operation contract: the same ID with different rows is rejected, while a
// fresh ID with identical rows is an allowed intentional repeat.
func TestCSVImportConfirmConflictAndIntentionalRepeat(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const opID = "00000000-0000-0000-0000-000000000003"
	rows := csvImportRows()
	first, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(rows))
	if err != nil {
		t.Fatalf("first confirm: %v", err)
	}

	changed := csvImportRows()
	changed[0].Company = "Different Company"
	if _, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(changed)); !errors.Is(err, ErrCSVImportConflict) {
		t.Fatalf("changed payload error = %v, want ErrCSVImportConflict", err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != len(rows) {
		t.Fatalf("conflicting replay wrote rows: %d applications", got)
	}
	var digest string
	if err := db.QueryRowContext(ctx, `SELECT request_digest FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, opID).Scan(&digest); err != nil {
		t.Fatalf("read operation record: %v", err)
	}

	review := csvReview(rows)
	matches, err := store.CSVImportMatches(ctx, owner, review.Rows)
	if err != nil {
		t.Fatalf("review repeat matches: %v", err)
	}
	for i, row := range review.Rows {
		if len(matches[i]) > 0 {
			review.Decisions = append(review.Decisions, CSVImportDecision{RowNumber: row.RowNumber, Decision: CSVDecisionKeep, MatchKey: CSVMatchKey(matches[i])})
		}
	}
	repeat, err := store.ConfirmCSVImport(ctx, owner, "00000000-0000-0000-0000-000000000004", review)
	if err != nil {
		t.Fatalf("intentional repeat: %v", err)
	}
	if repeat.Replayed || len(repeat.IDs) != len(rows) {
		t.Fatalf("repeat = %+v, want a fresh batch", repeat)
	}
	for i := range first.IDs {
		if repeat.IDs[i] == first.IDs[i] {
			t.Fatalf("intentional repeat reused id %q", first.IDs[i])
		}
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 2*len(rows) {
		t.Fatalf("after repeat there are %d applications, want %d", got, 2*len(rows))
	}
}

// TestCSVImportConfirmIsOwnerScoped proves the same operation ID under a
// different verified owner is a separate operation, not a replay or a failure.
func TestCSVImportConfirmIsOwnerScoped(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	other := randomOwner(t)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM csv_import_operations WHERE user_id = $1`, other); err != nil {
			t.Errorf("cleanup second owner operations: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM applications WHERE user_id = $1`, other); err != nil {
			t.Errorf("cleanup second owner applications: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const opID = "00000000-0000-0000-0000-000000000005"
	rows := csvImportRows()
	first, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(rows))
	if err != nil {
		t.Fatalf("first owner confirm: %v", err)
	}
	second, err := store.ConfirmCSVImport(ctx, other, opID, csvReview(rows))
	if err != nil {
		t.Fatalf("second owner confirm: %v", err)
	}
	if second.Replayed {
		t.Fatal("a different owner must not replay another owner's operation")
	}
	for i := range first.IDs {
		if second.IDs[i] == first.IDs[i] {
			t.Fatal("operation IDs must be owner-scoped")
		}
	}
	// A changed payload under the other owner conflicts with its own record.
	changed := csvImportRows()
	changed[0].Role = "Staff Engineer"
	if _, err := store.ConfirmCSVImport(ctx, other, opID, csvReview(changed)); !errors.Is(err, ErrCSVImportConflict) {
		t.Fatalf("second owner conflict = %v, want ErrCSVImportConflict", err)
	}
}

// TestCSVImportConfirmRollsBackWholeBatch injects a failure on the creation
// event insert and proves neither the applications nor the operation record
// survive. The client can safely retry the operation ID.
func TestCSVImportConfirmRollsBackWholeBatch(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const functionName = "hireloop_test_reject_csv_event"
	const triggerName = "hireloop_test_reject_csv_event"
	if _, err := db.ExecContext(ctx, `CREATE OR REPLACE FUNCTION public.`+functionName+`()
		RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'csv event write blocked'; END; $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER `+triggerName+` BEFORE INSERT ON public.application_events
		FOR EACH ROW EXECUTE FUNCTION public.`+functionName+`()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = db.ExecContext(cleanupCtx, `DROP TRIGGER IF EXISTS `+triggerName+` ON public.application_events`)
		_, _ = db.ExecContext(cleanupCtx, `DROP FUNCTION IF EXISTS public.`+functionName+`()`)
	})

	const opID = "00000000-0000-0000-0000-000000000006"
	if _, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(csvImportRows())); err == nil {
		t.Fatal("confirm succeeded despite a failing creation-event insert")
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 0 {
		t.Fatalf("%d applications survived a rolled-back batch", got)
	}
	var operations int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, opID).Scan(&operations); err != nil || operations != 0 {
		t.Fatalf("operation record survived rollback: %d, %v", operations, err)
	}
}

// TestCSVImportConfirmRespectsTombstoneGuard proves the deletion guard covers
// the new table: a tombstoned owner cannot create a new operation or rows.
func TestCSVImportConfirmRespectsTombstoneGuard(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM account_deletions WHERE clerk_subject = $1`, owner); err != nil {
			t.Errorf("cleanup tombstone: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletions (clerk_subject, state) VALUES ($1, 'pending')`, owner); err != nil {
		t.Fatalf("seed tombstone: %v", err)
	}
	_, err := store.ConfirmCSVImport(ctx, owner, "00000000-0000-0000-0000-000000000007", csvReview(csvImportRows()))
	if err == nil || !strings.Contains(err.Error(), "account owner is deleted") {
		t.Fatalf("confirm under tombstone = %v, want deletion guard error", err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 0 {
		t.Fatalf("tombstoned owner has %d applications", got)
	}
}

// TestCSVImportConcurrentConfirmSerializesAndReplays races two identical
// confirmations. The database uniqueness boundary must let one create the
// batch and the other replay it, never create two batches or report an error.
func TestCSVImportConcurrentConfirmSerializesAndReplays(t *testing.T) {
	store, _, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const opID = "00000000-0000-0000-0000-000000000008"
	rows := csvImportRows()
	type result struct {
		outcome CSVImportOutcome
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			outcome, err := store.ConfirmCSVImport(ctx, owner, opID, csvReview(rows))
			results <- result{outcome, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("concurrent confirm errors: %v, %v", first.err, second.err)
	}
	replays := 0
	if first.outcome.Replayed {
		replays++
	}
	if second.outcome.Replayed {
		replays++
	}
	if replays != 1 {
		t.Fatalf("expected exactly one replay, got %d", replays)
	}
	if len(first.outcome.IDs) != len(rows) || len(second.outcome.IDs) != len(rows) {
		t.Fatalf("outcomes = %+v, %+v", first, second)
	}
	for i := range first.outcome.IDs {
		if first.outcome.IDs[i] != second.outcome.IDs[i] {
			t.Fatalf("concurrent confirmations returned different id %d", i)
		}
	}
}

// TestCSVImportRetentionCleanup removes only records past the replay window
// and reports the count. Fresh records remain replayable.
func TestCSVImportRetentionCleanup(t *testing.T) {
	_, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const staleID = "00000000-0000-0000-0000-000000000009"
	const freshID = "00000000-0000-0000-0000-00000000000a"
	digest := csvRowsDigest(t, csvImportRows())
	for _, opID := range []string{staleID, freshID} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO csv_import_operations (id, user_id, request_digest, result_ids)
			VALUES ($1, $2, $3, ARRAY[]::uuid[])`, opID, owner, digest); err != nil {
			t.Fatalf("seed operation: %v", err)
		}
	}
	if CSVImportRetentionWindow != 7*24*time.Hour {
		t.Fatalf("retention window drifted from the SQL default: %v", CSVImportRetentionWindow)
	}
	if _, err := db.ExecContext(ctx, `UPDATE csv_import_operations SET created_at = now() - interval '8 days' WHERE user_id = $1 AND id = $2`, owner, staleID); err != nil {
		t.Fatalf("age operation: %v", err)
	}

	deleted, err := CleanupCSVImportOperations(ctx, db)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if deleted < 1 {
		t.Fatalf("cleanup deleted %d records, want at least 1", deleted)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, freshID).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("fresh operation was deleted: %d, %v", remaining, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, staleID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("stale operation survived: %d, %v", remaining, err)
	}
}

// TestCSVImportStoreRejectsOversizedBatch bounds the confirmation surface even
// when the caller bypasses the bounded parser.
func TestCSVImportStoreRejectsOversizedBatch(t *testing.T) {
	rows := make([]Input, maxDataRows+1)
	for i := range rows {
		rows[i] = Input{Company: "Acme", Role: "Engineer", Status: StatusSaved}
	}
	if _, err := confirmCSVImport(context.Background(), nil, "owner", "00000000-0000-0000-0000-00000000000b", csvReview(rows)); err == nil || !strings.Contains(fmt.Sprint(err), "too many") {
		t.Fatalf("oversized batch error = %v, want a bound error", err)
	}
}

// seedCSVMatch creates one owner application that matches the first import
// row, and returns the review fingerprint the reviewer would have seen.
func seedCSVMatch(t *testing.T, ctx context.Context, store PostgresStore, owner string) (CSVImportReview, string) {
	t.Helper()
	row := csvImportRows()[0]
	if _, err := store.Create(ctx, owner, Input{
		Company: row.Company, Role: row.Role, Status: StatusSaved, AppliedOn: row.AppliedOn,
	}); err != nil {
		t.Fatalf("seed matching application: %v", err)
	}
	review := csvReview(csvImportRows())
	matches, err := store.CSVImportMatches(ctx, owner, review.Rows)
	if err != nil {
		t.Fatalf("matches: %v", err)
	}
	if len(matches[0]) != 1 || matches[0][0].ID == "" {
		t.Fatalf("seeded row should have one existing match: %+v", matches[0])
	}
	return review, CSVMatchKey(matches[0])
}

// TestCSVImportConfirmRejectsStaleReviewInTransaction proves a changed match
// aborts the whole claim: no applications, events or operation record survive.
func TestCSVImportConfirmRejectsStaleReviewInTransaction(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	review, matchKey := seedCSVMatch(t, ctx, store, owner)
	// A well-formed but different key: a stale review, not a malformed request.
	staleKey := CSVMatchKey([]CSVPossibleMatch{{ID: "match-from-earlier-review"}})
	if staleKey == matchKey {
		t.Fatalf("stale key equals the current key: %q", matchKey)
	}
	review.Decisions = []CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: staleKey}}
	const opID = "00000000-0000-0000-0000-00000000000c"
	if _, err := store.ConfirmCSVImport(ctx, owner, opID, review); !errors.Is(err, ErrCSVImportStaleReview) {
		t.Fatalf("stale review error = %v, want ErrCSVImportStaleReview", err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 1 {
		t.Fatalf("%d applications survived a stale review, want only the seeded one", got)
	}
	var operations int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, opID).Scan(&operations); err != nil || operations != 0 {
		t.Fatalf("operation record survived stale review: %d, %v", operations, err)
	}

	// A fresh operation with the correct snapshot succeeds against the same
	// existing match; the existing record is never modified or merged.
	review.Decisions[0].MatchKey = matchKey
	accepted, err := store.ConfirmCSVImport(ctx, owner, "00000000-0000-0000-0000-00000000000d", review)
	if err != nil {
		t.Fatalf("fresh review: %v", err)
	}
	if accepted.Replayed || len(accepted.IDs) != len(review.Selected) {
		t.Fatalf("fresh review outcome = %+v", accepted)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 1+len(review.Selected) {
		t.Fatalf("applications = %d, want seeded row plus selected batch", got)
	}
}

// TestCSVImportConfirmRejectsNewMatchWithoutAcknowledgement shows that a
// possible match appearing after review is stale review (409), not an invalid
// confirmation. The reviewer never saw it, so a fresh review is required.
func TestCSVImportConfirmRejectsNewMatchWithoutAcknowledgement(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	review := csvReview(csvImportRows())
	matches, err := store.CSVImportMatches(ctx, owner, review.Rows)
	if err != nil {
		t.Fatalf("matches: %v", err)
	}
	if len(matches[0]) != 0 || len(matches[1]) != 0 {
		t.Fatalf("fixture should start with no matches: %+v", matches)
	}

	// A matching application appears after the review. No acknowledgement
	// exists for it because the reviewer never saw a possible match.
	row := csvImportRows()[0]
	if _, err := store.Create(ctx, owner, Input{
		Company: row.Company, Role: row.Role, Status: StatusSaved, AppliedOn: row.AppliedOn,
	}); err != nil {
		t.Fatalf("seed matching application: %v", err)
	}
	const opID = "00000000-0000-0000-0000-000000000011"
	if _, err := store.ConfirmCSVImport(ctx, owner, opID, review); !errors.Is(err, ErrCSVImportStaleReview) {
		t.Fatalf("new match error = %v, want ErrCSVImportStaleReview", err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 1 {
		t.Fatalf("%d applications survived a new match, want only the seeded one", got)
	}
	var operations int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, opID).Scan(&operations); err != nil || operations != 0 {
		t.Fatalf("operation record survived a new match: %d, %v", operations, err)
	}
}

// TestCSVImportConfirmRejectsChangedMatch pins the other stale-review path:
// an acknowledged row whose current fingerprint no longer matches.
func TestCSVImportConfirmRejectsChangedMatch(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	review, matchKey := seedCSVMatch(t, ctx, store, owner)
	review.Decisions = []CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: matchKey}}
	row := csvImportRows()[0]
	if _, err := store.Create(ctx, owner, Input{
		Company: row.Company, Role: row.Role, Status: StatusSaved, AppliedOn: row.AppliedOn,
	}); err != nil {
		t.Fatalf("seed second matching application: %v", err)
	}
	const opID = "00000000-0000-0000-0000-000000000012"
	if _, err := store.ConfirmCSVImport(ctx, owner, opID, review); !errors.Is(err, ErrCSVImportStaleReview) {
		t.Fatalf("changed match error = %v, want ErrCSVImportStaleReview", err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != 2 {
		t.Fatalf("%d applications survived a changed match, want only the two seeded ones", got)
	}
	var operations int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1 AND id = $2`, owner, opID).Scan(&operations); err != nil || operations != 0 {
		t.Fatalf("operation record survived a changed match: %d, %v", operations, err)
	}
}

// TestCSVImportMatchesAreOwnerScoped proves a matching row owned by somebody
// else is never suggested, even with an identical business key.
func TestCSVImportMatchesAreOwnerScoped(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	other := randomOwner(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, `DELETE FROM applications WHERE user_id = $1`, other); err != nil {
			t.Errorf("cleanup other owner applications: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	row := csvImportRows()[0]
	review := csvReview(csvImportRows())
	if _, err := store.Create(ctx, other, Input{
		Company: row.Company, Role: row.Role, Status: StatusSaved, AppliedOn: row.AppliedOn,
	}); err != nil {
		t.Fatalf("seed other owner row: %v", err)
	}
	matches, err := store.CSVImportMatches(ctx, owner, review.Rows)
	if err != nil {
		t.Fatalf("matches: %v", err)
	}
	if len(matches[0]) != 0 {
		t.Fatalf("another owner's row leaked into matches: %+v", matches[0])
	}

	own, err := store.Create(ctx, owner, Input{
		Company: row.Company, Role: row.Role, Status: StatusSaved, AppliedOn: row.AppliedOn,
	})
	if err != nil {
		t.Fatalf("seed owner row: %v", err)
	}
	matches, err = store.CSVImportMatches(ctx, owner, review.Rows)
	if err != nil {
		t.Fatalf("matches: %v", err)
	}
	if len(matches[0]) != 1 || matches[0][0].ID != own.ID {
		t.Fatalf("owner's own match missing: %+v", matches[0])
	}
}

// TestCSVImportDifferentOperationsRecheckConcurrently races two DIFFERENT
// operation IDs with the same rows. The owner lock must make the loser see the
// winner's new rows as changed matches and refuse to create a second batch.
func TestCSVImportDifferentOperationsRecheckConcurrently(t *testing.T) {
	store, db, owner := openCSVImportStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	type result struct {
		outcome CSVImportOutcome
		err     error
	}
	results := make(chan result, 2)
	for _, opID := range []string{
		"00000000-0000-0000-0000-00000000000f",
		"00000000-0000-0000-0000-000000000010",
	} {
		go func(id string) {
			outcome, err := store.ConfirmCSVImport(ctx, owner, id, csvReview(csvImportRows()))
			results <- result{outcome, err}
		}(opID)
	}
	first, second := <-results, <-results
	if (first.err == nil) == (second.err == nil) {
		t.Fatalf("expected one success and one stale review, got %+v / %+v", first, second)
	}
	failed := first
	if first.err == nil {
		failed = second
	}
	if !errors.Is(failed.err, ErrCSVImportStaleReview) {
		t.Fatalf("loser error = %v, want ErrCSVImportStaleReview", failed.err)
	}
	if got := countCSVApplications(t, ctx, db, owner); got != len(csvImportRows()) {
		t.Fatalf("concurrent different imports created %d applications, want %d", got, len(csvImportRows()))
	}
}
