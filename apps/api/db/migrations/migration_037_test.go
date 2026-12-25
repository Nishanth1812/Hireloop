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

func TestReminderRetentionAcceptedMigration(t *testing.T) {
	applied := migrationStatements(t, 37)
	for _, fragment := range []string{
		"CREATE OR REPLACE FUNCTION public.cleanup_reminder_retention()",
		"'accepted', 'delivered', 'exhausted', 'suppressed', 'permanent_failed'",
		"GRANT EXECUTE ON FUNCTION public.cleanup_reminder_retention() TO CURRENT_USER",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 037 is missing %q", fragment)
		}
	}
	if !strings.Contains(rawMigration(t, 37), "Rollback:") {
		t.Error("migration 037 must document rollback")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(37)
	if err != nil {
		t.Fatalf("migration 037 down missing: %v", err)
	}
	defer reader.Close()
	downBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	downSQL := string(downBytes)
	if strings.Contains(downSQL, "'accepted'") {
		t.Error("migration 037 down should restore the previous definition without 'accepted'")
	}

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

	owner := "migration_037_" + time.Now().UTC().Format("20060102150405.000000000")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	var appID, taskOld, taskRecent, jobOld, jobRecent string
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO public.applications (user_id, company, role, status) VALUES ($1, 'Acme', 'Eng', 'saved') RETURNING id::text`,
		owner).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO public.tasks (user_id, application_id, title, status, due_precision, due_at, time_zone)
		 VALUES ($1, $2, 'Old', 'open', 'instant', now() + interval '48 hours', 'UTC') RETURNING id::text`,
		owner, appID).Scan(&taskOld); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO public.tasks (user_id, application_id, title, status, due_precision, due_at, time_zone)
		 VALUES ($1, $2, 'Recent', 'open', 'instant', now() + interval '48 hours', 'UTC') RETURNING id::text`,
		owner, appID).Scan(&taskRecent); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO public.reminder_jobs (user_id, task_id, due_at, true_deadline, reminder_timing, delivery_state, delivery_version, updated_at)
		 VALUES ($1, $2, now(), now() + interval '48 hours', '2h_before', 'accepted', 1, now() - interval '8 days') RETURNING id::text`,
		owner, taskOld).Scan(&jobOld); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO public.reminder_jobs (user_id, task_id, due_at, true_deadline, reminder_timing, delivery_state, delivery_version, updated_at)
		 VALUES ($1, $2, now(), now() + interval '48 hours', '2h_before', 'accepted', 1, now() - interval '1 day') RETURNING id::text`,
		owner, taskRecent).Scan(&jobRecent); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO public.reminder_delivery_payloads (job_id, delivery_version, recipient, subject, text_body)
		 VALUES ($1, 1, 'old@example.test', 'Subj', 'Body'), ($2, 1, 'new@example.test', 'Subj', 'Body')`,
		jobOld, jobRecent); err != nil {
		t.Fatal(err)
	}
	evtPending := "evt-037-pending-" + owner
	evtApplied := "evt-037-applied-" + owner
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO public.reminder_email_events (provider_event_id, provider_email_id, job_id, event_type, target_state, delivery_version, resolution, received_at)
		 VALUES ($1, 'email-037-old', $2, 'email.sent', 'accepted', 1, 'pending', now() - interval '8 days'),
		        ($3, 'email-037-old', $2, 'email.sent', 'accepted', 1, 'applied', now() - interval '8 days')`,
		evtPending, jobOld, evtApplied); err != nil {
		t.Fatal(err)
	}

	var deletedPayloads, deletedEvents int
	if err := tx.QueryRowContext(ctx, `SELECT * FROM public.cleanup_reminder_retention()`).Scan(&deletedPayloads, &deletedEvents); err != nil {
		t.Fatalf("cleanup_reminder_retention: %v", err)
	}
	var oldLeft, recentLeft, pendingLeft, appliedLeft int
	_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM public.reminder_delivery_payloads WHERE job_id = $1`, jobOld).Scan(&oldLeft)
	_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM public.reminder_delivery_payloads WHERE job_id = $1`, jobRecent).Scan(&recentLeft)
	_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM public.reminder_email_events WHERE provider_event_id = $1`, evtPending).Scan(&pendingLeft)
	_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM public.reminder_email_events WHERE provider_event_id = $1`, evtApplied).Scan(&appliedLeft)
	if oldLeft != 0 || recentLeft != 1 || pendingLeft != 0 || appliedLeft != 1 {
		t.Fatalf("post-cleanup counts oldPayload=%d recentPayload=%d pendingEvt=%d appliedEvt=%d, want 0/1/0/1",
			oldLeft, recentLeft, pendingLeft, appliedLeft)
	}

	// Verify down migration restores previous behavior (does not delete old accepted payload).
	if _, err := tx.ExecContext(ctx, downSQL); err != nil {
		t.Fatalf("apply 037 down: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO public.reminder_delivery_payloads (job_id, delivery_version, recipient, subject, text_body)
		 VALUES ($1, 1, 'old@example.test', 'Subj', 'Body')`, jobOld); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT * FROM public.cleanup_reminder_retention()`).Scan(&deletedPayloads, &deletedEvents); err != nil {
		t.Fatalf("cleanup after down: %v", err)
	}
	_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM public.reminder_delivery_payloads WHERE job_id = $1`, jobOld).Scan(&oldLeft)
	if oldLeft != 1 {
		t.Fatalf("after down migration, old accepted payload count = %d, want 1", oldLeft)
	}
}
