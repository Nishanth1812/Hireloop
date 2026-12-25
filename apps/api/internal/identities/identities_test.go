package identities

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"hireloop/api/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func openIdentitiesTestDB(t *testing.T) *sql.DB {
	t.Helper()
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run identities integration tests")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

func randomTestUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func TestResolveOwnerSubject(t *testing.T) {
	db := openIdentitiesTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mappedUUID := randomTestUUID(t)
	unknownUUID := randomTestUUID(t)
	boundSubject := "user_mapped_" + mappedUUID[:8]
	nativeSubject := "user_native_" + unknownUUID[:8]

	if _, err := db.ExecContext(ctx,
		`INSERT INTO auth.users (id, email) VALUES ($1, $2)`,
		mappedUUID, boundSubject+"@example.test"); err != nil {
		t.Fatalf("seed auth user: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO public.user_identities (clerk_subject, supabase_user_id) VALUES ($1, $2)`,
		boundSubject, mappedUUID); err != nil {
		t.Fatalf("seed identity mapping: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = db.ExecContext(cleanupCtx, `DELETE FROM public.user_identities WHERE clerk_subject = $1`, boundSubject)
		_, _ = db.ExecContext(cleanupCtx, `DELETE FROM auth.users WHERE id = $1`, mappedUUID)
	})

	t.Run("mapped uuid resolves to bound clerk subject", func(t *testing.T) {
		got, err := ResolveOwnerSubject(ctx, db, mappedUUID)
		if err != nil {
			t.Fatalf("ResolveOwnerSubject(mappedUUID) = %v", err)
		}
		if got != boundSubject {
			t.Fatalf("ResolveOwnerSubject(mappedUUID) = %q, want %q", got, boundSubject)
		}
	})

	t.Run("native clerk owner resolves to itself", func(t *testing.T) {
		got, err := ResolveOwnerSubject(ctx, db, nativeSubject)
		if err != nil {
			t.Fatalf("ResolveOwnerSubject(nativeSubject) = %v", err)
		}
		if got != nativeSubject {
			t.Fatalf("ResolveOwnerSubject(nativeSubject) = %q, want %q", got, nativeSubject)
		}
	})

	t.Run("unknown uuid resolves to itself", func(t *testing.T) {
		got, err := ResolveOwnerSubject(ctx, db, unknownUUID)
		if err != nil {
			t.Fatalf("ResolveOwnerSubject(unknownUUID) = %v", err)
		}
		if got != unknownUUID {
			t.Fatalf("ResolveOwnerSubject(unknownUUID) = %q, want %q", got, unknownUUID)
		}
	})

	t.Run("blank owner fails", func(t *testing.T) {
		if _, err := ResolveOwnerSubject(ctx, db, "   "); err == nil {
			t.Fatal("expected error for blank owner")
		}
	})
}
