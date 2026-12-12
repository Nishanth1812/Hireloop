package contacts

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

// Opt-in SQL-backed tests. Set HIRELOOP_TEST_DATABASE_URL to a disposable
// database only. Rows are written under fresh random owners and removed in
// cleanup.

func randomOwner(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func openStore(t *testing.T) (PostgresStore, *sql.DB, string, string) {
	t.Helper()
	url := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run SQL-backed contact tests")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.Apply(db); err != nil {
		t.Fatal(err)
	}
	owner, other := randomOwner(t), randomOwner(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, id := range []string{owner, other} {
			// Contacts cascade with their applications.
			if _, err := db.ExecContext(ctx, `DELETE FROM applications WHERE user_id = $1`, id); err != nil {
				t.Errorf("cleanup applications: %v", err)
			}
		}
	})
	return PostgresStore{DB: db}, db, owner, other
}

func newApplication(t *testing.T, db *sql.DB, owner string) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Acme', 'Engineer', 'applied') RETURNING id::text`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPostgresContactsLifecycleAndOwnerScope(t *testing.T) {
	store, db, owner, other := openStore(t)
	ctx := context.Background()
	app := newApplication(t, db, owner)

	created, err := store.Create(ctx, owner, app, Input{Name: " Sam ", Title: "Recruiter", Email: "sam@acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "Sam" || created.ApplicationID != app {
		t.Fatalf("unexpected contact %+v", created)
	}

	list, err := store.List(ctx, owner, app)
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %v, %v", list, err)
	}

	// Another owner can neither see, create on, change nor delete.
	if _, err := store.List(ctx, other, app); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign list: %v", err)
	}
	if _, err := store.Create(ctx, other, app, Input{Name: "Eve"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign create: %v", err)
	}
	notes := "x"
	if _, err := store.Update(ctx, other, created.ID, Patch{Notes: &notes}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign update: %v", err)
	}
	if err := store.Delete(ctx, other, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign delete: %v", err)
	}

	title := "Hiring manager"
	updated, err := store.Update(ctx, owner, created.ID, Patch{Title: &title})
	if err != nil || updated.Title != title || updated.Name != "Sam" || updated.Email != "sam@acme.test" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	bad := "not-an-email"
	if _, err := store.Update(ctx, owner, created.ID, Patch{Email: &bad}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad update: %v", err)
	}
	empty := ""
	cleared, err := store.Update(ctx, owner, created.ID, Patch{Email: &empty})
	if err != nil || cleared.Email != "" {
		t.Fatalf("clear email = %+v, %v", cleared, err)
	}

	if err := store.Delete(ctx, owner, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, owner, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestPostgresContactsAreCappedAndCascadeWithTheApplication(t *testing.T) {
	store, db, owner, _ := openStore(t)
	ctx := context.Background()
	app := newApplication(t, db, owner)
	for i := 0; i < MaxPerApplication; i++ {
		if _, err := store.Create(ctx, owner, app, Input{Name: fmt.Sprintf("Contact %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Create(ctx, owner, app, Input{Name: "One too many"}); !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
	if _, err := db.Exec(`DELETE FROM applications WHERE id = $1::uuid`, app); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM application_contacts WHERE user_id = $1`, owner).Scan(&left); err != nil || left != 0 {
		t.Fatalf("contacts left after application delete = %d, %v", left, err)
	}
}

func TestPostgresExportIncludesOnlyRequestedOwners(t *testing.T) {
	store, db, owner, other := openStore(t)
	ctx := context.Background()
	if _, err := store.Create(ctx, owner, newApplication(t, db, owner), Input{Name: "Mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, other, newApplication(t, db, other), Input{Name: "Theirs"}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	got, err := Export(ctx, tx, []string{owner})
	if err != nil || len(got) != 1 || got[0].Name != "Mine" {
		t.Fatalf("export = %+v, %v", got, err)
	}
}

func TestPostgresListAllReturnsOnlyTheOwnersContactsAcrossApplications(t *testing.T) {
	store, db, owner, other := openStore(t)
	ctx := context.Background()
	for _, name := range []string{"First", "Second"} {
		if _, err := store.Create(ctx, owner, newApplication(t, db, owner), Input{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Create(ctx, other, newApplication(t, db, other), Input{Name: "Theirs"}); err != nil {
		t.Fatal(err)
	}
	got, truncated, err := store.ListAll(ctx, owner)
	if err != nil || truncated || len(got) != 2 || got[0].Name != "First" || got[1].Name != "Second" {
		t.Fatalf("ListAll = %+v, %v, %v", got, truncated, err)
	}

	listAllLimit = 1
	t.Cleanup(func() { listAllLimit = MaxListAll })
	got, truncated, err = store.ListAll(ctx, owner)
	if err != nil || !truncated || len(got) != 1 || got[0].Name != "First" {
		t.Fatalf("capped ListAll = %+v, %v, %v", got, truncated, err)
	}
}
