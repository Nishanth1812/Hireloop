package emailidentities

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"hireloop/api/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func openIntegrationStore(t *testing.T) (PostgresStore, *sql.DB, string) {
	t.Helper()
	databaseURL := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run SQL-backed email identity tests")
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
	if err := migrations.Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	var ownerBytes [16]byte
	if _, err := rand.Read(ownerBytes[:]); err != nil {
		t.Fatal(err)
	}
	owner := fmt.Sprintf("email_identity_test_%x", ownerBytes[:])
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM public.application_email_identity_sends WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup email identity sends: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM public.application_email_identities WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup email identities: %v", err)
		}
	})
	return PostgresStore{DB: db}, db, owner
}

func newTestService(store Store, sender *captureSender) *Service {
	return NewService(store, sender, "noreply@example.test")
}

func TestPostgresStoreVerificationLifecycleAndRateLimit(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	sender := &captureSender{}
	service := newTestService(store, sender)
	ctx := context.Background()

	identity, err := service.Add(ctx, owner, "Person@Example.test", "Personal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resend(ctx, owner, identity.ID); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("immediate resend = %v, want ErrRateLimited", err)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("messages sent = %d, want 1", len(sender.messages))
	}
	code := codeFromMessage(t, sender.messages[0])
	var storedHash []byte
	if err := db.QueryRowContext(ctx, `SELECT verification_code_hash FROM public.application_email_identities WHERE id = $1`, identity.ID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if len(storedHash) != 32 || string(storedHash) == code {
		t.Fatalf("stored verification value is not a SHA-256 digest: %x", storedHash)
	}
	if _, err := service.Verify(ctx, owner, identity.ID, "00000000000000000000000000000000"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("wrong code = %v, want ErrInvalidCode", err)
	}
	verified, err := service.Verify(ctx, owner, identity.ID, code)
	if err != nil || !verified.Verified || verified.VerifiedAt == nil {
		t.Fatalf("verify = %+v, %v", verified, err)
	}
	var hashIsCleared bool
	if err := db.QueryRowContext(ctx, `SELECT verification_code_hash IS NULL FROM public.application_email_identities WHERE id = $1`, identity.ID).Scan(&hashIsCleared); err != nil || !hashIsCleared {
		t.Fatalf("code hash cleared = %v, err = %v", hashIsCleared, err)
	}
	if _, err := service.Add(ctx, owner, "person@example.test", "Personal"); !errors.Is(err, ErrAlreadyVerified) {
		t.Fatalf("re-add verified email = %v, want ErrAlreadyVerified", err)
	}
	items, err := service.List(ctx, owner)
	if err != nil || len(items) != 1 || !items[0].Verified {
		t.Fatalf("list = %+v, %v", items, err)
	}
	otherOwnerItems, err := service.List(ctx, owner+"-other")
	if err != nil || len(otherOwnerItems) != 0 {
		t.Fatalf("other owner list = %+v, %v", otherOwnerItems, err)
	}
}

func TestPostgresStoreLimitsVerificationAttemptsAndExpiresCodes(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	sender := &captureSender{}
	service := newTestService(store, sender)
	ctx := context.Background()

	identity, err := service.Add(ctx, owner, "attempts@example.test", "Personal")
	if err != nil {
		t.Fatal(err)
	}
	code := codeFromMessage(t, sender.messages[0])
	for attempt := 0; attempt < MaxAttempts; attempt++ {
		if _, err := service.Verify(ctx, owner, identity.ID, "wrong-code"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("wrong attempt %d = %v, want ErrInvalidCode", attempt+1, err)
		}
	}
	if _, err := service.Verify(ctx, owner, identity.ID, code); !errors.Is(err, ErrExpiredCode) {
		t.Fatalf("code after attempt limit = %v, want ErrExpiredCode", err)
	}

	second, err := service.Add(ctx, owner, "expired@example.test", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.application_email_identities SET verification_expires_at = now() - interval '1 second' WHERE id = $1`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Verify(ctx, owner, second.ID, codeFromMessage(t, sender.messages[1])); !errors.Is(err, ErrExpiredCode) {
		t.Fatalf("expired code = %v, want ErrExpiredCode", err)
	}
}

func TestPostgresStoreLimitsVerificationSendsPerOwner(t *testing.T) {
	store, _, owner := openIntegrationStore(t)
	sender := &captureSender{}
	service := newTestService(store, sender)
	for i := 0; i < HourlySendLimit; i++ {
		if _, err := service.Add(context.Background(), owner, fmt.Sprintf("person%d@example.test", i), "Personal"); err != nil {
			t.Fatalf("Add %d: %v", i+1, err)
		}
	}
	if _, err := service.Add(context.Background(), owner, "last@example.test", "Personal"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Add over owner rate = %v, want ErrRateLimited", err)
	}
	if len(sender.messages) != HourlySendLimit {
		t.Fatalf("messages sent = %d, want %d", len(sender.messages), HourlySendLimit)
	}
}
