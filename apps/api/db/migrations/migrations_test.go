package migrations

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestEmbeddedInitialMigration(t *testing.T) {
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	version, err := source.First()
	if err != nil || version != 1 {
		t.Fatalf("first migration = %d, %v", version, err)
	}
	reader, _, err := source.ReadUp(version)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(data), "CREATE TABLE public.applications") || !strings.Contains(string(data), "ENABLE ROW LEVEL SECURITY") {
		t.Fatalf("missing schema or RLS: %v", err)
	}
}

// TestMigrationsAreContiguous makes sure a new migration can never be added
// out of order or with a duplicated version, which golang-migrate would either
// skip or apply unpredictably.
func TestMigrationsAreContiguous(t *testing.T) {
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	version, err := source.First()
	if err != nil {
		t.Fatal(err)
	}
	for want := uint(1); ; want++ {
		if version != want {
			t.Fatalf("migration version = %d, want %d", version, want)
		}
		if _, _, err := source.ReadUp(version); err != nil {
			t.Fatalf("read migration %d: %v", version, err)
		}
		next, err := source.Next(version)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Fatalf("next migration after %d: %v", version, err)
		}
		version = next
	}
}

// TestManualFieldsMigrationIsAdditive pins the Phase 2 field migration: the new
// columns are additive, preserve existing rows, and stay date-only for
// applied_on so no time is invented.
func TestManualFieldsMigrationIsAdditive(t *testing.T) {
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadUp(5)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	// Check the statements, not the comments: the rollback notes legitimately
	// mention DROP COLUMN.
	statements := make([]string, 0)
	for _, line := range strings.Split(body, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			statements = append(statements, trimmed)
		}
	}
	applied := strings.Join(statements, "\n")
	for _, column := range []string{"url", "channel", "job_id", "applied_on", "notes"} {
		if !strings.Contains(applied, "ADD COLUMN "+column) {
			t.Errorf("migration 005 does not add column %q", column)
		}
	}
	if !strings.Contains(applied, "ADD COLUMN applied_on date") {
		t.Error("applied_on must be date-only, never a timestamp")
	}
	if strings.Contains(applied, "NOT NULL") {
		t.Error("new columns must stay nullable so existing rows remain valid")
	}
	if strings.Contains(applied, "DROP COLUMN") || strings.Contains(applied, "DELETE FROM") {
		t.Error("migration 005 must not remove or rewrite existing data")
	}
	if !strings.Contains(body, "Rollback:") {
		t.Error("migration 005 must document how to reverse it")
	}
}

// TestTasksMigrationIsAdditive pins the Phase 3 schema rule: migration 006
// creates a new owner-scoped table and never rewrites an existing record. Its
// date-only and instant columns stay distinct, and rollback is documented.
func TestTasksMigrationIsAdditive(t *testing.T) {
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadUp(6)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	statements := make([]string, 0)
	for _, line := range strings.Split(body, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			statements = append(statements, trimmed)
		}
	}
	applied := strings.Join(statements, "\n")
	for _, fragment := range []string{
		"CREATE TABLE public.tasks",
		"user_id text NOT NULL",
		"due_date date",
		"due_at timestamptz",
		"time_zone text",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 006 is missing %q", fragment)
		}
	}
	if strings.Contains(applied, "ALTER TABLE public.applications") ||
		strings.Contains(applied, "DROP ") || strings.Contains(applied, "DELETE FROM") {
		t.Error("migration 006 must not change or remove existing data")
	}
	if !strings.Contains(body, "Rollback:") {
		t.Error("migration 006 must document how to reverse it")
	}
}

// migrationStatements returns the migration body with comment lines
// removed, so policy prose about DROP/DELETE cannot trip the additive-schema
// checks the way the rollback notes legitimately do.
func migrationStatements(t *testing.T, version uint) string {
	t.Helper()
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadUp(version)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	statements := make([]string, 0)
	for _, line := range strings.Split(string(data), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			statements = append(statements, trimmed)
		}
	}
	return strings.Join(statements, "\n")
}

func rawMigration(t *testing.T, version uint) string {
	t.Helper()
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadUp(version)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestReminderJobsMigrationIsAdditive pins the Phase 4 durable-reminder core
// schema: one new owner-scoped table with an explicit delivery state machine
// and one job per task, both documented as reversible, and no change to any
// existing table or row.
func TestReminderJobsMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 7)
	for _, fragment := range []string{
		"CREATE TABLE public.reminder_jobs",
		"user_id text",
		"task_id uuid",
		"due_at timestamptz",
		"delivery_state text",
		"'scheduled'", "'leased'", "'accepted'", "'delivered'", "'uncertain'",
		"'failed'", "'exhausted'", "'suppressed'",
		"CREATE UNIQUE INDEX reminder_jobs_task_idx",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 007 is missing %q", fragment)
		}
	}
	if strings.Contains(applied, "ALTER TABLE public.applications") ||
		strings.Contains(applied, "ALTER TABLE public.tasks") ||
		strings.Contains(applied, "DROP ") || strings.Contains(applied, "DELETE FROM") {
		t.Error("migration 007 must not change or remove existing data")
	}
	if !strings.Contains(rawMigration(t, 7), "Rollback:") {
		t.Error("migration 007 must document how to reverse it")
	}
}

// TestUserNotificationSettingsMigrationIsAdditive pins the Phase 4 notification
// control schema: one new owner-scoped table, defaulting reminders on,
// forward-only and reversible by dropping the table.
func TestUserNotificationSettingsMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 8)
	for _, fragment := range []string{
		"CREATE TABLE public.user_notification_settings",
		"user_id text PRIMARY KEY",
		"reminders_enabled boolean NOT NULL DEFAULT true",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 008 is missing %q", fragment)
		}
	}
	if strings.Contains(applied, "ALTER TABLE public.applications") ||
		strings.Contains(applied, "ALTER TABLE public.tasks") ||
		strings.Contains(applied, "DROP ") || strings.Contains(applied, "DELETE FROM") {
		t.Error("migration 008 must not change or remove existing data")
	}
	if !strings.Contains(rawMigration(t, 8), "Rollback:") {
		t.Error("migration 008 must document how to reverse it")
	}
}

// TestResendCorrelationMigrationIsAdditive pins the Resend-wiring schema:
// versioned delivery evidence, the provider email mapping, and the event
// ledger. The delivery-state check is extended, not dropped, and nothing
// drops or deletes rows.
func TestResendCorrelationMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 9)
	for _, fragment := range []string{
		"delivery_version int NOT NULL DEFAULT 0",
		"CHECK (delivery_version >= 0)",
		"ADD COLUMN provider_email_id text",
		"ADD COLUMN provider_version int",
		"'permanent_failed'",
		"CREATE TABLE public.reminder_email_events",
		"provider_event_id text PRIMARY KEY",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 009 is missing %q", fragment)
		}
	}
	if !strings.Contains(applied, "'permanent_failed'") {
		t.Error("migration 009 must add the permanent_failed delivery state")
	}
	if strings.Contains(applied, "DROP TABLE") || strings.Contains(applied, "DELETE FROM") {
		t.Error("migration 009 must not remove or rewrite existing data")
	}
	if !strings.Contains(rawMigration(t, 9), "Rollback:") {
		t.Error("migration 009 must document how to reverse it")
	}
}

// TestReminderRetentionCleanupMigrationIsAdditive pins the Phase 4 retention
// cleanup schema: a unique index on provider-emails (job_id, delivery_version)
// and a cleanup function. No data is dropped or rewritten by the migration
// itself (the function contains DELETEs for scheduled cleanup, which is its
// purpose).
func TestReminderRetentionCleanupMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 11)
	for _, fragment := range []string{
		"CREATE UNIQUE INDEX reminder_provider_emails_job_version_idx",
		"CREATE OR REPLACE FUNCTION public.cleanup_reminder_retention",
		"RETURNS TABLE(deleted_payloads int, deleted_pending_events int)",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 011 is missing %q", fragment)
		}
	}
	// The migration creates a cleanup function that contains DELETE statements
	// for its operational purpose. The migration itself must not contain
	// top-level DROP TABLE or DELETE FROM that would execute immediately.
	raw := rawMigration(t, 11)
	for _, forbidden := range []string{
		"DROP TABLE",
		"DROP COLUMN",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 011 must not contain top-level %q", forbidden)
		}
	}
	// Top-level DELETE FROM (outside function body) would be a data rewrite.
	// We allow DELETE inside the function body (which starts with $$).
	if idx := strings.Index(raw, "DELETE FROM"); idx >= 0 && idx < strings.Index(raw, "$$") {
		t.Error("migration 011 must not contain top-level DELETE FROM")
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 011 must document how to reverse it")
	}
}

// TestReminderRetentionFixesMigrationIsAdditive pins the Phase 4 retention
// cleanup fixes (followup to 011): the cleanup function is replaced to fix
// DELETE RETURNING INTO, add superseded-version payload cleanup, and add
// uncorrelated pending event cleanup. No data columns are removed.
func TestReminderRetentionFixesMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 12)
	for _, fragment := range []string{
		"CREATE OR REPLACE FUNCTION public.cleanup_reminder_retention",
		"RETURNS TABLE(deleted_payloads int, deleted_pending_events int)",
		"dp.delivery_version < rj.delivery_version", // superseded version cleanup
		"ee.job_id IS NULL",                         // uncorrelated event cleanup
		"GET DIAGNOSTICS payload_count = ROW_COUNT", // no RETURNING INTO
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 012 is missing %q", fragment)
		}
	}
	// The migration replaces the cleanup function; no top-level DROP/DELETE.
	raw := rawMigration(t, 12)
	for _, forbidden := range []string{
		"DROP TABLE",
		"DROP COLUMN",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 012 must not contain top-level %q", forbidden)
		}
	}
	if idx := strings.Index(raw, "DELETE FROM"); idx >= 0 && idx < strings.Index(raw, "$$") {
		t.Error("migration 012 must not contain top-level DELETE FROM")
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 012 must document how to reverse it")
	}
}

// TestAdvanceReminderTimingMigrationIsAdditive pins the Phase 4 advance
// reminder timing migration: adds reminder_timing and true_deadline columns,
// replaces the per-task unique index with per-task-per-timing, and adds
// deadline_passed suppression reason. No existing rows are rewritten.
func TestAdvanceReminderTimingMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 13)
	for _, fragment := range []string{
		"ADD COLUMN reminder_timing",
		"ADD COLUMN true_deadline",
		"CHECK (reminder_timing IN ('24h_before', '2h_before', 'at_deadline'))",
		"DROP INDEX IF EXISTS public.reminder_jobs_task_idx",
		"CREATE UNIQUE INDEX IF NOT EXISTS reminder_jobs_task_timing_idx",
		"deadline_passed",
		"reminder_jobs_true_deadline_check",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 013 is missing %q", fragment)
		}
	}
	// The migration adds columns and indexes; no top-level DROP TABLE or DELETE FROM data.
	// ALTER COLUMN SET NOT NULL is NOT used (true_deadline stays nullable with CHECK).
	// DROP COLUMN appears only in the rollback comment, not in executable SQL.
	raw := rawMigration(t, 13)
	for _, forbidden := range []string{
		"DROP TABLE",
		"ALTER COLUMN",
		"SET NOT NULL",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 013 must not contain top-level %q", forbidden)
		}
	}
	// DROP COLUMN is forbidden in executable SQL (rollback comment is allowed).
	if idx := strings.Index(raw, "DROP COLUMN"); idx >= 0 {
		// Check if it's in a comment (preceded by -- on the same line).
		lineStart := strings.LastIndex(raw[:idx], "\n")
		if lineStart < 0 {
			lineStart = 0
		}
		line := raw[lineStart:idx]
		if !strings.Contains(line, "--") {
			t.Error("migration 013 must not contain executable DROP COLUMN")
		}
	}
	if idx := strings.Index(raw, "DELETE FROM"); idx >= 0 && idx < strings.Index(raw, "$$") {
		t.Error("migration 013 must not contain top-level DELETE FROM")
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 013 must document how to reverse it")
	}
}

// TestTasksUserAppIndexMigrationIsAdditive pins migration 014: adds a
// composite index on tasks(user_id, application_id) for SuppressByApplication.
func TestTasksUserAppIndexMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 14)
	for _, fragment := range []string{
		"CREATE INDEX IF NOT EXISTS tasks_user_app_idx",
		"ON public.tasks (user_id, application_id)",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 014 is missing %q", fragment)
		}
	}
	raw := rawMigration(t, 14)
	for _, forbidden := range []string{
		"DROP TABLE",
		"DROP COLUMN",
		"DELETE FROM",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 014 must not contain top-level %q", forbidden)
		}
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 014 must document how to reverse it")
	}
}

// TestDateApproxRemindersMigrationIsAdditive pins migration 015: it stores the
// browser zone for date-only tasks and the day/zone for approximate jobs, and
// widens the timing/true-deadline checks without rewriting or dropping data.
func TestDateApproxRemindersMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 15)
	for _, fragment := range []string{
		"ADD COLUMN reminder_zone text",
		"tasks_reminder_zone_shape_check",
		"reminder_zone IS NULL OR due_precision = 'date'",
		"day_before_approx",
		"morning_of_approx",
		"ADD COLUMN due_day date",
		"due_day IS NOT NULL AND reminder_zone IS NOT NULL AND true_deadline IS NULL",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 015 is missing %q", fragment)
		}
	}
	raw := rawMigration(t, 15)
	for _, forbidden := range []string{
		"DROP TABLE",
		"DELETE FROM",
		"UPDATE public.",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 015 must not contain top-level %q", forbidden)
		}
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 015 must document how to reverse it")
	}
}

// TestTaskCategoriesMigrationIsAdditive pins migration 021: it stores only the
// two explicit user categories in one nullable column, so legacy tasks stay
// uncategorized with no backfill and derived groups are never persisted.
func TestTaskCategoriesMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 21)
	for _, fragment := range []string{
		"ALTER TABLE public.tasks",
		"ADD COLUMN category text CHECK",
		"category IS NULL OR category IN ('review_needed', 'waiting_on_employer')",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 021 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"DROP TABLE",
		"DROP COLUMN",
		"DELETE FROM",
		"UPDATE public.",
		"INSERT INTO",
	} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 021 must not contain %q", forbidden)
		}
	}
	if !strings.Contains(rawMigration(t, 21), "Rollback:") {
		t.Error("migration 021 must document how to reverse it")
	}
}

// TestApplicationTrackingMigrationIsAdditive pins migration 016: the status
// check is widened (existing saved/applied rows map to themselves), and a new
// owner-scoped event ledger is created with RLS and a cascading FK. No existing
// row is rewritten and no historical events are fabricated.
func TestApplicationTrackingMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 16)
	for _, fragment := range []string{
		"ALTER TABLE public.applications ADD CONSTRAINT applications_status_check",
		"status IN ('saved', 'applied', 'interviewing', 'offer', 'accepted', 'rejected', 'withdrawn')",
		"CREATE TABLE public.application_events",
		"user_id text NOT NULL",
		"application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE",
		"event_type text NOT NULL",
		"'created'", "'stage_changed'",
		"from_status text",
		"to_status text",
		"note text",
		"length(trim(note)) <= 500",
		"occurred_at timestamptz NOT NULL DEFAULT now()",
		"CREATE INDEX application_events_owner_app_time_idx",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 016 is missing %q", fragment)
		}
	}
	raw := rawMigration(t, 16)
	for _, forbidden := range []string{
		"DROP TABLE",
		"DELETE FROM",
		"UPDATE public.",
		"INSERT INTO public.application_events",
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("migration 016 must not contain %q", forbidden)
		}
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 016 must document how to reverse it")
	}
	if !strings.Contains(raw, "data loss") {
		t.Error("migration 016 must document the rollback data-loss condition")
	}
}

// TestApplicationTrackingConstraintsAgainstConfiguredDatabase exercises the
// real constraints migration 016 installs: the expanded stage check, the
// bounded event note, and the cascading owner-scoped ledger. It is opt-in and
// uses only a synthetic owner in a disposable database.
func TestApplicationTrackingConstraintsAgainstConfiguredDatabase(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to exercise migration 016 against the configured database")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal("open configured test database")
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal("connect to configured test database")
	}
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	owner := "migration-016-test-" + time.Now().UTC().Format(time.RFC3339Nano)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM public.applications WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup test owner: %v", err)
		}
	})

	var appID string
	if err := db.QueryRowContext(ctx,
		`INSERT INTO public.applications (user_id, company, role, status) VALUES ($1, 'Acme', 'Engineer', 'interviewing') RETURNING id`,
		owner).Scan(&appID); err != nil {
		t.Fatalf("expanded status was rejected: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO public.applications (user_id, company, role, status) VALUES ($1, 'Acme', 'Engineer', 'bogus')`,
		owner); err == nil {
		t.Fatal("unknown status was accepted")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO public.application_events (user_id, application_id, event_type, from_status, to_status, note)
		 VALUES ($1, $2, 'stage_changed', 'saved', 'interviewing', $3)`,
		owner, appID, strings.Repeat("x", 501)); err == nil {
		t.Fatal("overlong event note was accepted")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO public.application_events (user_id, application_id, event_type, from_status, to_status)
		 VALUES ($1, $2, 'stage_changed', 'saved', 'interviewing')`,
		owner, appID); err != nil {
		t.Fatalf("valid stage event was rejected: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM public.application_events WHERE user_id = $1 AND application_id = $2`,
		owner, appID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("events = %d, err = %v", count, err)
	}
}

// TestAccountDeletionsMigrationIsAdditive pins migration 017: the durable
// deletion journal is service-only (RLS, no end-user policy), stores only
// opaque owner identifiers and a pending/completed state, is unique per Clerk
// subject with an index on the bound Supabase id, and installs a write guard
// that serializes owner writes against a deletion. Its down migration refuses
// to discard a non-empty history instead of silently reopening resurrection.
func TestAccountDeletionsMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 17)
	for _, fragment := range []string{
		"CREATE TABLE public.account_deletions",
		"clerk_subject text PRIMARY KEY",
		"supabase_user_id text",
		"state text NOT NULL DEFAULT 'pending'",
		"CHECK (state IN ('pending', 'completed'))",
		"created_at timestamptz NOT NULL DEFAULT now()",
		"updated_at timestamptz NOT NULL DEFAULT now()",
		"completed_at timestamptz",
		"CREATE UNIQUE INDEX account_deletions_supabase_idx",
		"ENABLE ROW LEVEL SECURITY",
		"CREATE OR REPLACE FUNCTION public.account_deletion_guard()",
		"pg_advisory_xact_lock",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 017 is missing %q", fragment)
		}
	}
	// The journal holds opaque identifiers only: no email, no account content.
	for _, forbidden := range []string{"email_address", "recipient", "payload", "notes"} {
		if strings.Contains(strings.ToLower(applied), forbidden) {
			t.Errorf("migration 017 must not store %q in the deletion journal", forbidden)
		}
	}
	// The guard must cover every owner-scoped table so no write path can
	// recreate a deleted owner's rows.
	for _, table := range []string{
		"applications", "application_events", "tasks", "reminder_jobs",
		"user_notification_settings", "reminder_provider_emails",
	} {
		if !strings.Contains(applied, "ON public."+table) {
			t.Errorf("migration 017 does not guard writes to %s", table)
		}
	}
	raw := rawMigration(t, 17)
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 017 must document how to reverse it")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(17)
	if err != nil {
		t.Fatalf("migration 017 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	downBody := string(down)
	for _, fragment := range []string{
		"RAISE EXCEPTION",
		"deletion history is not empty",
		"DROP TABLE IF EXISTS public.account_deletions",
	} {
		if !strings.Contains(downBody, fragment) {
			t.Errorf("migration 017 down is missing %q", fragment)
		}
	}
}

func TestApplicationEmailIdentitiesMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 31)
	for _, fragment := range []string{
		"CREATE TABLE public.application_email_identities",
		"user_id text NOT NULL",
		"email_address text NOT NULL",
		"label text NOT NULL",
		"verified_at timestamptz",
		"verification_code_hash bytea",
		"verification_expires_at timestamptz",
		"verification_attempts integer NOT NULL DEFAULT 0",
		"verification_sent_at timestamptz",
		"CREATE UNIQUE INDEX application_email_identities_owner_email_idx",
		"CREATE TABLE public.application_email_identity_sends",
		"user_id text NOT NULL",
		"sent_at timestamptz NOT NULL DEFAULT now()",
		"ENABLE ROW LEVEL SECURITY",
		"CREATE TRIGGER account_deletion_guard",
		"ON public.application_email_identities",
		"ON public.application_email_identity_sends",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 031 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{"verification_code text", "raw_code", "plaintext_code"} {
		if strings.Contains(strings.ToLower(applied), forbidden) {
			t.Errorf("migration 031 must not store %q", forbidden)
		}
	}

	raw := rawMigration(t, 31)
	if !strings.Contains(raw, "Rollback:") || !strings.Contains(raw, "refuses to discard") {
		t.Error("migration 031 must document that rollback preserves existing identities")
	}
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	downReader, _, err := source.ReadDown(31)
	if err != nil {
		t.Fatalf("migration 031 must have a down migration: %v", err)
	}
	defer downReader.Close()
	down, err := io.ReadAll(downReader)
	if err != nil {
		t.Fatal(err)
	}
	downBody := string(down)
	for _, fragment := range []string{
		"RAISE EXCEPTION",
		"refusing to roll back",
		"DROP TABLE IF EXISTS public.application_email_identities",
		"DROP TABLE IF EXISTS public.application_email_identity_sends",
	} {
		if !strings.Contains(downBody, fragment) {
			t.Errorf("migration 031 down is missing %q", fragment)
		}
	}
}

func TestApplicationEmailIdentitiesRollbackRefusesUserData(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to a disposable database to exercise migration 031 rollback")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open disposable database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to disposable database: %v", err)
	}
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	owner := "migration_email_rollback_" + time.Now().UTC().Format("20060102150405.000000000")
	if _, err := db.ExecContext(ctx, `INSERT INTO public.application_email_identities
		(user_id, email_address, label, verified_at) VALUES ($1, $2, 'Test', now())`, owner, owner+"@example.test"); err != nil {
		t.Fatalf("seed email identity: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), `DELETE FROM public.application_email_identity_sends WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup send records: %v", err)
		}
		if _, err := db.ExecContext(context.Background(), `DELETE FROM public.application_email_identities WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup email identity: %v", err)
		}
	})
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(31)
	if err != nil {
		t.Fatalf("read migration 031 down: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "refusing to roll back") {
		t.Fatalf("rollback error = %v, want refusal while identity data exists", err)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('public.application_email_identities') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("identity table exists after refused rollback = %v, %v", exists, err)
	}
}

// TestAccountDeletionsRollbackRefusesHistoryAgainstDisposableDatabase proves
// the real down migration aborts while any tombstone remains. Opt-in and only
// for a freshly created disposable database.
func TestAccountDeletionsRollbackRefusesHistoryAgainstDisposableDatabase(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to a disposable database to exercise migration 017 rollback")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal("open disposable test database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal("connect to disposable test database")
	}
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(17)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	downBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	owner := "migration-017-rollback-" + time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO public.account_deletions (clerk_subject, state) VALUES ($1, 'pending')`, owner); err != nil {
		t.Fatalf("seed synthetic tombstone: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(downBytes)); err == nil {
		_ = tx.Rollback()
		t.Fatal("down migration must refuse to discard a non-empty deletion history")
	}
	// The failed statement aborted the transaction; nothing was dropped.
	_ = tx.Rollback()
	var state string
	if err := db.QueryRowContext(ctx,
		`SELECT state FROM public.account_deletions WHERE clerk_subject = $1`, owner).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("tombstone was modified by a refused rollback: state = %q, err = %v", state, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM public.account_deletions WHERE clerk_subject = $1`, owner); err != nil {
		t.Fatalf("cleanup synthetic tombstone: %v", err)
	}
}

func TestApplyIsIdempotentAgainstConfiguredDatabase(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to exercise migrations against the configured database")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal("open configured test database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal("connect to configured test database")
	}
	if err := Apply(db); err != nil {
		t.Fatalf("first migration application: %v", err)
	}
	if err := Apply(db); err != nil {
		t.Fatalf("repeat migration application: %v", err)
	}
}

func TestDeletedProviderEmailHashesMigrationStoresOnlyFingerprints(t *testing.T) {
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadUp(18)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.ToLower(string(body))
	for _, required := range []string{
		"create table public.account_deletion_provider_hashes",
		"provider_email_hash text primary key",
		"references public.account_deletions",
		"enable row level security",
	} {
		if !strings.Contains(sql, required) {
			t.Errorf("migration 018 is missing %q", required)
		}
	}
	if strings.Contains(sql, "provider_email_id text") {
		t.Error("migration 018 must not retain raw provider email ids")
	}
}

func TestProviderEmailFingerprintRollbackRefusesHistoryAgainstDisposableDatabase(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to a disposable database to exercise migration 018 rollback")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal("open disposable test database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal("connect to disposable test database")
	}
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(18)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	downSQL, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	owner := "migration-018-rollback-" + time.Now().UTC().Format("20060102150405.000000000")
	hash := strings.Repeat("b", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletions (clerk_subject, state) VALUES ($1, 'pending')`, owner); err != nil {
		t.Fatal("seed tombstone")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletion_provider_hashes (provider_email_hash, clerk_subject) VALUES ($1, $2)`, hash, owner); err != nil {
		t.Fatal("seed provider fingerprint")
	}
	defer func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM account_deletions WHERE clerk_subject = $1`, owner)
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(downSQL)); err == nil {
		_ = tx.Rollback()
		t.Fatal("down migration must refuse to discard provider suppression history")
	}
	_ = tx.Rollback()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM account_deletion_provider_hashes WHERE clerk_subject = $1 AND provider_email_hash = $2`, owner, hash).Scan(&count); err != nil || count != 1 {
		t.Fatalf("fingerprint after refused rollback = %d, %v; want 1", count, err)
	}
}

// TestApplicationEmailMigrationIsAdditive pins migration 020: one nullable,
// bounded column on applications, no rewrite of existing rows, and an explicit
// down migration. The column records an unverified address used to apply, not
// an inbox connection or a notification recipient.
func TestApplicationEmailMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 20)
	for _, fragment := range []string{
		"ALTER TABLE public.applications",
		"ADD COLUMN application_email text",
		"application_email IS NULL OR length(trim(application_email)) <= 200",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 020 is missing %q", fragment)
		}
	}
	if strings.Contains(applied, "NOT NULL") {
		t.Error("application_email must stay nullable so existing rows remain valid")
	}
	if strings.Contains(applied, "DROP COLUMN") || strings.Contains(applied, "DELETE FROM") || strings.Contains(applied, "UPDATE public.") {
		t.Error("migration 020 must not remove or rewrite existing data")
	}
	raw := rawMigration(t, 20)
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 020 must document how to reverse it")
	}
	if !strings.Contains(strings.ToLower(raw), "unverified") {
		t.Error("migration 020 must state that the address is unverified")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(20)
	if err != nil {
		t.Fatalf("migration 020 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "DROP COLUMN IF EXISTS application_email") {
		t.Error("migration 020 down must drop the column idempotently")
	}
	if strings.Contains(string(down), "RAISE EXCEPTION") {
		t.Error("an additive column has no history to protect on rollback")
	}
}

// TestIntakeEvidenceMigrationIsAdditive pins migration 022: one new owner-scoped
// table with bounded metadata, a 2 KB excerpt and a seven-day retention
// deadline, covered by the deletion guard and a retention cleanup function. It
// never rewrites an existing row and its only DELETE is inside the cleanup
// function body.
func TestIntakeEvidenceMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 22)
	for _, fragment := range []string{
		"CREATE TABLE public.intake_evidence",
		"user_id text NOT NULL",
		"source_type text NOT NULL CHECK (source_type IN ('paste', 'upload'))",
		"excerpt text NOT NULL CHECK (length(excerpt) BETWEEN 1 AND 2048)",
		"content_hash text NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$')",
		"retention_until timestamptz NOT NULL",
		"metadata jsonb NOT NULL",
		"ENABLE ROW LEVEL SECURITY",
		"CREATE TRIGGER account_deletion_guard",
		"CREATE OR REPLACE FUNCTION public.cleanup_intake_evidence_retention",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 022 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"ALTER TABLE public.applications",
		"UPDATE public.",
		"INSERT INTO public.intake_evidence",
	} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 022 must not change or rewrite existing data: %q", forbidden)
		}
	}
	raw := rawMigration(t, 22)
	if idx := strings.Index(raw, "DELETE FROM"); idx >= 0 && idx < strings.Index(raw, "$$") {
		t.Error("migration 022 must not contain a top-level DELETE FROM")
	}
	if !strings.Contains(raw, "Rollback:") {
		t.Error("migration 022 must document how to reverse it")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(22)
	if err != nil {
		t.Fatalf("migration 022 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	downBody := string(down)
	for _, fragment := range []string{
		"RAISE EXCEPTION",
		"DROP TRIGGER IF EXISTS account_deletion_guard ON public.intake_evidence",
		"DROP TABLE IF EXISTS public.intake_evidence",
	} {
		if !strings.Contains(downBody, fragment) {
			t.Errorf("migration 022 down is missing %q", fragment)
		}
	}
}

// TestIntakeReviewMigrationIsAdditive pins migration 023: review state and
// proposals are added without rewriting an existing row, a proposal cannot be
// duplicated for one evidence row, and the down migration refuses to discard
// decisions that a user already made.
func TestIntakeReviewMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 23)
	for _, fragment := range []string{
		"ALTER TABLE public.intake_evidence",
		"review_status text NOT NULL DEFAULT 'CAPTURED'",
		"evidence_confirmed",
		"CREATE TABLE public.intake_proposals",
		"CONSTRAINT intake_proposals_evidence_key UNIQUE (user_id, evidence_id)",
		"CREATE TRIGGER account_deletion_guard",
		"CREATE TABLE public.intake_proposal_matches",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 023 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"UPDATE public.",
		"DELETE FROM",
		"DROP TABLE public.applications",
	} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 023 must not rewrite or discard existing data: %q", forbidden)
		}
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(23)
	if err != nil {
		t.Fatalf("migration 023 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"Rollback:",
		"RAISE EXCEPTION",
		"DROP TABLE IF EXISTS public.intake_proposals",
		"DROP TABLE IF EXISTS public.intake_proposal_matches",
		"DROP COLUMN IF EXISTS review_status",
	} {
		if !strings.Contains(string(down), fragment) {
			t.Errorf("migration 023 down is missing %q", fragment)
		}
	}
}

// TestIntakeDedupeMigrationIsAdditive pins migration 025: one nullable,
// deterministically derived owner-scoped key and a unique index. Existing rows
// are backfilled but never deleted, the deletion guard and retention cleanup
// are untouched, and rollback refuses to discard recorded dedupe links.
func TestIntakeDedupeMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 25)
	for _, fragment := range []string{
		"ALTER TABLE public.intake_evidence",
		"ADD COLUMN dedupe_key text",
		"sha256(convert_to(",
		"CREATE UNIQUE INDEX intake_evidence_owner_dedupe_key",
		"ON public.intake_evidence (user_id, dedupe_key)",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 025 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"DELETE FROM public.intake_evidence",
		"DROP TRIGGER",
		"DROP FUNCTION",
		"ALTER TABLE public.applications",
	} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 025 must not rewrite existing data or weaken guards: %q", forbidden)
		}
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(25)
	if err != nil {
		t.Fatalf("migration 025 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"RAISE EXCEPTION",
		"dedupe_key IS NOT NULL",
		"DROP INDEX IF EXISTS public.intake_evidence_owner_dedupe_key",
		"DROP COLUMN IF EXISTS dedupe_key",
	} {
		if !strings.Contains(string(down), fragment) {
			t.Errorf("migration 025 down is missing %q", fragment)
		}
	}
}

// TestResumeMigrationIsAdditive pins migration 026: two new owner-scoped
// tables, structured and bounded sections, metadata-only attachments, RLS and
// the deletion guard. Nothing existing is rewritten.
func TestResumeMigrationIsAdditive(t *testing.T) {
	applied := migrationStatements(t, 26)
	for _, fragment := range []string{
		"CREATE TABLE public.resume_master",
		"user_id text PRIMARY KEY",
		"jsonb_array_length(experience)",
		"jsonb_array_length(other)",
		"CREATE TABLE public.resume_evidence_items",
		"item_type text NOT NULL CHECK (item_type IN",
		"attachment_size_bytes bigint",
		"CONSTRAINT resume_evidence_attachment_shape CHECK",
		"CREATE INDEX resume_evidence_owner_created_idx",
		"CREATE INDEX resume_evidence_owner_type_idx",
		"CREATE TRIGGER account_deletion_guard",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(applied, fragment) {
			t.Errorf("migration 026 is missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"ALTER TABLE public.applications",
		"UPDATE public.",
		"DELETE FROM public.",
	} {
		if strings.Contains(applied, forbidden) {
			t.Errorf("migration 026 must not rewrite or discard existing data: %q", forbidden)
		}
	}
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(26)
	if err != nil {
		t.Fatalf("migration 026 must have a down migration: %v", err)
	}
	defer reader.Close()
	down, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"RAISE EXCEPTION",
		"resume_master is not empty",
		"resume_evidence_items is not empty",
		"DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_master",
		"DROP TABLE IF EXISTS public.resume_evidence_items",
	} {
		if !strings.Contains(string(down), fragment) {
			t.Errorf("migration 026 down is missing %q", fragment)
		}
	}
}

// TestResumeRollbackRefusesUserDataAgainstDisposableDatabase executes the real
// down migration while user-authored rows exist. Opt-in, disposable DB only.
func TestResumeRollbackRefusesUserDataAgainstDisposableDatabase(t *testing.T) {
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to exercise migration 026 rollback")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal("open disposable test database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal("connect to disposable test database")
	}
	if err := Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(26)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	downBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	owner := "migration-026-rollback-" + time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO public.resume_master (user_id, summary) VALUES ($1, 'reviewed')`, owner); err != nil {
		t.Fatalf("seed synthetic master: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO public.resume_evidence_items (user_id, item_type, title)
		VALUES ($1, 'other', 'synthetic item')`, owner); err != nil {
		t.Fatalf("seed synthetic evidence: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(downBytes)); err == nil {
		_ = tx.Rollback()
		t.Fatal("down migration must refuse to discard user-authored résumé data")
	}
	_ = tx.Rollback()
	var masters, items int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.resume_master WHERE user_id = $1`, owner).Scan(&masters); err != nil || masters != 1 {
		t.Fatalf("master changed after refused rollback: %d, %v", masters, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.resume_evidence_items WHERE user_id = $1`, owner).Scan(&items); err != nil || items != 1 {
		t.Fatalf("evidence changed after refused rollback: %d, %v", items, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM public.resume_master WHERE user_id = $1`, owner); err != nil {
		t.Fatalf("remove synthetic master: %v", err)
	}
	// The second guard must refuse on evidence alone.
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(downBytes)); err == nil {
		_ = tx.Rollback()
		t.Fatal("down migration must refuse while evidence items remain")
	}
	_ = tx.Rollback()
	if _, err := db.ExecContext(ctx, `DELETE FROM public.resume_evidence_items WHERE user_id = $1`, owner); err != nil {
		t.Fatalf("cleanup synthetic evidence: %v", err)
	}
}
