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

func TestUserIdentitiesRLSMigration(t *testing.T) {
	applied := migrationStatements(t, 38)
	if !strings.Contains(applied, "ALTER TABLE public.user_identities ENABLE ROW LEVEL SECURITY") {
		t.Fatalf("migration 038 missing RLS statement: %s", applied)
	}
	if !strings.Contains(rawMigration(t, 38), "Rollback:") {
		t.Error("migration 038 must document rollback")
	}

	source, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	reader, _, err := source.ReadDown(38)
	if err != nil {
		t.Fatalf("migration 038 down missing: %v", err)
	}
	defer reader.Close()
	downBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	downSQL := string(downBytes)
	if !strings.Contains(downSQL, "ALTER TABLE public.user_identities DISABLE ROW LEVEL SECURITY") {
		t.Fatalf("migration 038 down missing DISABLE ROW LEVEL SECURITY: %s", downSQL)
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

	// Verify every public application table (excluding golang-migrate's schema_migrations)
	// has RLS enabled and not forced.
	rows, err := db.QueryContext(ctx, `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'r' AND c.relname <> 'schema_migrations'
		ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sawUserIdentities := false
	for rows.Next() {
		var name string
		var enabled, forced bool
		if err := rows.Scan(&name, &enabled, &forced); err != nil {
			t.Fatal(err)
		}
		if name == "user_identities" {
			sawUserIdentities = true
		}
		if !enabled {
			t.Errorf("public.%s has RLS disabled", name)
		}
		if forced {
			t.Errorf("public.%s has FORCE ROW LEVEL SECURITY unexpectedly enabled", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawUserIdentities {
		t.Fatal("user_identities table not found")
	}

	// Confirm the backend/table-owner role is unaffected and can read/write,
	// while a non-owner role without BYPASSRLS sees zero rows.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	var uid string
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO auth.users (id, email) VALUES (gen_random_uuid(), 'rls-038@example.test') RETURNING id::text`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO public.user_identities (clerk_subject, supabase_user_id) VALUES ('user_rls_038', $1)`, uid); err != nil {
		t.Fatalf("owner insert into user_identities failed: %v", err)
	}
	var ownerCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.user_identities WHERE clerk_subject = 'user_rls_038'`).Scan(&ownerCount); err != nil || ownerCount != 1 {
		t.Fatalf("owner read = %d, err = %v", ownerCount, err)
	}

	if _, err := tx.ExecContext(ctx, `CREATE ROLE rls_probe_038 NOLOGIN NOBYPASSRLS`); err != nil {
		t.Fatalf("create probe role: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `GRANT USAGE ON SCHEMA public TO rls_probe_038; GRANT SELECT ON public.user_identities TO rls_probe_038`); err != nil {
		t.Fatalf("grant probe role: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE rls_probe_038`); err != nil {
		t.Fatalf("set local role: %v", err)
	}
	var probeCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.user_identities`).Scan(&probeCount); err != nil {
		t.Fatalf("probe select: %v", err)
	}
	if probeCount != 0 {
		t.Fatalf("non-owner role saw %d rows on user_identities, want 0 under RLS", probeCount)
	}
	if _, err := tx.ExecContext(ctx, `RESET ROLE`); err != nil {
		t.Fatal(err)
	}

	// Verify down migration disables RLS cleanly.
	if _, err := tx.ExecContext(ctx, downSQL); err != nil {
		t.Fatalf("apply 038 down: %v", err)
	}
	var rlsAfterDown bool
	if err := tx.QueryRowContext(ctx, `SELECT relrowsecurity FROM pg_class WHERE oid = 'public.user_identities'::regclass`).Scan(&rlsAfterDown); err != nil {
		t.Fatal(err)
	}
	if rlsAfterDown {
		t.Fatal("user_identities still has RLS enabled after down migration")
	}
}
