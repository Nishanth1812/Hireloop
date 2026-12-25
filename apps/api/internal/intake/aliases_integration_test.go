package intake

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestAliasLifecycle(t *testing.T) {
	_, db, owner := openIntakeStore(t)
	ctx := context.Background()
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, `DELETE FROM intake_aliases WHERE user_id = $1`, owner) })
	store := &PostgresAliasStore{DB: db, Domain: "in.example.test"}
	a, recipient, err := store.Create(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(recipient, "@")[0]
	if !strings.HasPrefix(token, "f1-") || len(token) != 55 || !strings.HasSuffix(recipient, "@in.example.test") {
		t.Fatalf("recipient %q", recipient)
	}
	var hash string
	if err := db.QueryRowContext(ctx, `SELECT token_hash FROM intake_aliases WHERE id = $1`, a.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash == token {
		t.Fatal("stored raw token")
	}
	if got, err := store.Resolve(ctx, hash); err != nil || got != owner {
		t.Fatalf("resolve %q: %v", got, err)
	}
	if _, _, err := store.Create(ctx, owner); !errors.Is(err, ErrAliasExists) {
		t.Fatal("duplicate active alias accepted")
	}
	if got, err := store.Active(ctx, owner); err != nil || got.ID != a.ID {
		t.Fatalf("active %+v: %v", got, err)
	}
	b, _, err := store.Rotate(ctx, owner)
	if err != nil || b.ID == a.ID {
		t.Fatalf("rotate %+v: %v", b, err)
	}
	if _, err := store.Resolve(ctx, hash); !errors.Is(err, ErrAliasNotFound) {
		t.Fatalf("old token resolves: %v", err)
	}
	if err := store.Revoke(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Active(ctx, owner); !errors.Is(err, ErrAliasNotFound) {
		t.Fatalf("revoked active: %v", err)
	}
	if _, err := store.Resolve(ctx, "bad"); err == nil {
		t.Fatal("invalid hash accepted")
	}
}

func TestAliasMigrationRollbackRefusesUserData(t *testing.T) {
	_, db, owner := openIntakeStore(t)
	ctx := context.Background()
	down, err := os.ReadFile("../../db/migrations/027_forwarding_aliases.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"alias", "forwarded"} {
		t.Run(kind, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if kind == "alias" {
				_, err = tx.ExecContext(ctx, `INSERT INTO intake_aliases (user_id, token_hash, status) VALUES ($1, $2, 'active')`, owner, strings.Repeat("b", 64))
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO intake_evidence (user_id, source_type, excerpt, content_hash, retention_until) VALUES ($1, 'forwarded', 'test', $2, now() + interval '1 day')`, owner, strings.Repeat("c", 64))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "cannot remove "+map[string]string{"alias": "forwarding aliases", "forwarded": "forwarded evidence"}[kind]) {
				t.Fatalf("rollback with %s: %v", kind, err)
			}
		})
	}
}
