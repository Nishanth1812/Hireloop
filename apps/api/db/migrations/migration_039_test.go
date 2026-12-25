package migrations

import (
	"context"
	"database/sql"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestReminderAndDeletionIndexesMigration(t *testing.T) {
	applied := migrationStatements(t, 39)
	for _, fragment := range []string{
		"DROP INDEX IF EXISTS public.reminder_jobs_claim_idx",
		"CREATE INDEX reminder_jobs_claim_idx",
		"ON public.reminder_jobs (due_at, id)",
		"WHERE delivery_state IN ('scheduled', 'leased', 'failed', 'uncertain')",
		"CREATE INDEX IF NOT EXISTS reminder_jobs_user_task_idx",
		"CREATE INDEX IF NOT EXISTS account_deletions_pending_retry_idx",
		"DROP INDEX IF EXISTS public.reminder_provider_emails_job_idx",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 039 is missing %q", fragment)
		}
	}
	if !strings.Contains(rawMigration(t, 39), "Rollback:") {
		t.Error("migration 039 must document rollback")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(39)
	if err != nil {
		t.Fatalf("migration 039 down missing: %v", err)
	}
	defer reader.Close()
	downBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	downSQL := string(downBytes)

	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		return
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	// Verify exact indexes exist and duplicate index is dropped.
	var claimDef, ownerDef, pendingDef string
	if err := db.QueryRowContext(ctx,
		`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'reminder_jobs_claim_idx'`).Scan(&claimDef); err != nil {
		t.Fatalf("reminder_jobs_claim_idx missing: %v", err)
	}
	if !strings.Contains(claimDef, "WHERE") || !strings.Contains(claimDef, "due_at, id") {
		t.Fatalf("unexpected reminder_jobs_claim_idx def: %s", claimDef)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'reminder_jobs_user_task_idx'`).Scan(&ownerDef); err != nil {
		t.Fatalf("reminder_jobs_user_task_idx missing: %v", err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'account_deletions_pending_retry_idx'`).Scan(&pendingDef); err != nil {
		t.Fatalf("account_deletions_pending_retry_idx missing: %v", err)
	}
	var dupCount, uniqCount int
	_ = db.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'reminder_provider_emails_job_idx'`).Scan(&dupCount)
	_ = db.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'reminder_provider_emails_job_version_idx'`).Scan(&uniqCount)
	if dupCount != 0 || uniqCount != 1 {
		t.Fatalf("provider email indexes dup=%d uniq=%d, want 0/1", dupCount, uniqCount)
	}

	// Prove with EXPLAIN that the partial indexes are usable for ClaimDue and Pending.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}

	explainPlan := func(query string, args ...any) string {
		rows, err := tx.QueryContext(ctx, "EXPLAIN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN failed: %v", err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}

	now := time.Now().UTC()
	claimPlan := explainPlan(`
		SELECT id FROM public.reminder_jobs
		WHERE delivery_state IN ('scheduled', 'leased', 'failed', 'uncertain')
			AND due_at <= $1
			AND (retry_at IS NULL OR retry_at <= $1)
			AND (delivery_state <> 'leased' OR lease_until IS NULL OR lease_until <= $1)
		ORDER BY due_at ASC, id ASC LIMIT 25 FOR UPDATE SKIP LOCKED`, now)
	if !strings.Contains(claimPlan, "reminder_jobs_claim_idx") {
		t.Fatalf("ClaimDue plan did not use reminder_jobs_claim_idx:\n%s", claimPlan)
	}

	pendingPlan := explainPlan(`
		SELECT clerk_subject, COALESCE(supabase_user_id, ''), created_at
		FROM public.account_deletions
		WHERE state = 'pending'
			AND updated_at <= now() - interval '1 minute'
		ORDER BY updated_at, created_at, clerk_subject LIMIT 2`)
	if !strings.Contains(pendingPlan, "account_deletions_pending_retry_idx") {
		t.Fatalf("Pending deletions plan did not use account_deletions_pending_retry_idx:\n%s", pendingPlan)
	}

	// Verify down migration executes cleanly and restores the previous indexes.
	if _, err := tx.ExecContext(ctx, downSQL); err != nil {
		t.Fatalf("apply 039 down: %v", err)
	}
	_ = tx.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'reminder_provider_emails_job_idx'`).Scan(&dupCount)
	if dupCount != 1 {
		t.Fatalf("after down migration, reminder_provider_emails_job_idx count = %d, want 1", dupCount)
	}
}
