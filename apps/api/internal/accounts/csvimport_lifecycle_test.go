package accounts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const csvImportTestDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestCSVImportOperationsAreExportedAndErased proves the idempotency records
// are accounted for in an archive and removed by account erasure for both
// owner-key variants (Clerk subject and bound Supabase UUID).
func TestCSVImportOperationsAreExportedAndErased(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "csvimport_export", false)

	ids := map[string]string{
		f.subject:    "11111111-1111-4111-8111-111111111111",
		f.supabaseID: "22222222-2222-4222-8222-222222222222",
	}
	for owner, opID := range ids {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO csv_import_operations (id, user_id, request_digest, result_ids)
			VALUES ($1, $2, $3, ARRAY[$4::uuid])`, opID, owner, csvImportTestDigest, f.appID); err != nil {
			t.Fatalf("seed operation for %s: %v", owner, err)
		}
	}

	store := &Store{DB: db, VerifiedEmail: stubEmail("csvimport@example.test")}
	export, err := store.Export(ctx, f.subject)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(export.CSVImportOperations) != 2 {
		t.Fatalf("exported operations = %d, want 2", len(export.CSVImportOperations))
	}
	found := map[string]bool{}
	for _, op := range export.CSVImportOperations {
		found[op.OperationID] = true
		if op.RequestDigest != csvImportTestDigest || op.CreatedAt == "" || len(op.ResultIDs) != 1 || op.ResultIDs[0] != f.appID {
			t.Fatalf("exported operation = %+v", op)
		}
	}
	for _, id := range ids {
		if !found[id] {
			t.Fatalf("operation %s missing from export", id)
		}
	}
	// Retained records must not reintroduce internal owner keys or raw payloads.
	if strings.Contains(mustMarshalExport(t, export), `"user_id"`) {
		t.Fatal("export leaked an internal owner key through CSV import records")
	}

	if _, err := store.Delete(ctx, f.subject); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = ANY($1::text[])`, f.owners).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("operations survived erasure: %d, %v", remaining, err)
	}
}

// TestCSVImportOperationsAreErasedByReconcile covers the restore path: a
// tombstoned owner's operations are removed even when Delete was never called
// on this database.
func TestCSVImportOperationsAreErasedByReconcile(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	subject := "clerk_csv_reconcile_" + newUUID(t)
	const opID = "33333333-3333-4333-8333-333333333333"
	if _, err := db.ExecContext(ctx, `
		INSERT INTO csv_import_operations (id, user_id, request_digest, result_ids)
		VALUES ($1, $2, $3, '{}')`, opID, subject, csvImportTestDigest); err != nil {
		t.Fatalf("seed operation: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletions (clerk_subject, state) VALUES ($1, 'pending')`, subject); err != nil {
		t.Fatalf("seed tombstone: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM account_deletions WHERE clerk_subject = $1`, subject); err != nil {
			t.Errorf("cleanup tombstone: %v", err)
		}
	})

	store := &Store{DB: db}
	if _, err := store.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM csv_import_operations WHERE user_id = $1`, subject).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("operation survived reconcile: %d, %v", remaining, err)
	}
}

func mustMarshalExport(t *testing.T, export Export) string {
	t.Helper()
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatalf("marshal export: %v", err)
	}
	return string(raw)
}
