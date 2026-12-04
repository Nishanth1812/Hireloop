package resume

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"hireloop/api/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Opt-in SQL-backed tests. Set HIRELOOP_TEST_DATABASE_URL to a disposable
// database only. Every row is written under a fresh random owner and removed
// in cleanup; no other owner's data is read or changed.

func randomOwner(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func openResumeStore(t *testing.T) (*PostgresStore, *sql.DB, string, string) {
	t.Helper()
	url := os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run SQL-backed resume tests")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatal(err)
	}
	owner, other := randomOwner(t), randomOwner(t)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		for _, id := range []string{owner, other} {
			if _, err := db.ExecContext(cleanupCtx, `DELETE FROM resume_evidence_items WHERE user_id = $1`, id); err != nil {
				t.Errorf("cleanup evidence: %v", err)
			}
			if _, err := db.ExecContext(cleanupCtx, `DELETE FROM resume_master WHERE user_id = $1`, id); err != nil {
				t.Errorf("cleanup master: %v", err)
			}
		}
	})
	return &PostgresStore{DB: db}, db, owner, other
}

func sampleSections(summary string) Sections {
	return Sections{
		Summary:        summary,
		Experience:     []Entry{{Title: "Acme", Details: []string{"Built billing"}}},
		Education:      []Entry{},
		Projects:       []Entry{},
		Skills:         []string{"Go", "Rust"},
		Certifications: []Entry{},
		Other:          []string{"Unplaced line"},
	}
}

func TestPostgresStoreOwnerIsolation(t *testing.T) {
	store, _, owner, other := openResumeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	saved, err := store.SaveMaster(ctx, owner, sampleSections("owner summary"), "", true)
	if err != nil {
		t.Fatal(err)
	}
	item, err := store.CreateEvidence(ctx, owner, EvidenceInput{
		Type: EvidenceTypeProject, Title: "Owner project", Skills: []string{"Go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if item.ID == "" || item.OwnerID != owner {
		t.Fatalf("created item = %+v", item)
	}

	got, err := store.Master(ctx, owner)
	if err != nil || got.Sections.Summary != "owner summary" || got.UpdatedAt != saved.UpdatedAt {
		t.Fatalf("owner master = %+v, err = %v", got, err)
	}
	if _, err := store.Master(ctx, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner master error = %v", err)
	}
	items, err := store.ListEvidence(ctx, other, 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("other owner list = %d items, err = %v", len(items), err)
	}
	if _, err := store.GetEvidence(ctx, other, item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-owner get error = %v", err)
	}
	if _, err := store.UpdateEvidence(ctx, other, item.ID, EvidencePatch{Title: ptr("stolen")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-owner update error = %v", err)
	}
	deleted, err := store.DeleteEvidence(ctx, other, item.ID)
	if err != nil || deleted {
		t.Fatalf("cross-owner delete = %v, %v", deleted, err)
	}
}

func TestPostgresStoreMasterReplaceRequiresReviewAndStamp(t *testing.T) {
	store, _, owner, _ := openResumeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := store.SaveMaster(ctx, owner, sampleSections("no review"), "", false); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("unconfirmed save error = %v", err)
	}
	first, err := store.SaveMaster(ctx, owner, sampleSections("first"), "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveMaster(ctx, owner, sampleSections("stale"), "", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing stamp error = %v", err)
	}
	if _, err := store.SaveMaster(ctx, owner, sampleSections("wrong"), "not-the-stamp", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale stamp error = %v", err)
	}
	second, err := store.SaveMaster(ctx, owner, sampleSections("second"), first.UpdatedAt, true)
	if err != nil {
		t.Fatal(err)
	}
	if second.UpdatedAt == first.UpdatedAt {
		t.Fatal("replacement did not advance the stamp")
	}
	got, err := store.Master(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sections.Summary != "second" || len(got.Sections.Experience) != 1 ||
		got.Sections.Experience[0].Title != "Acme" {
		t.Fatalf("stored master = %+v", got)
	}
	var count int
	if err := store.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM resume_master WHERE user_id = $1`, owner).Scan(&count); err != nil || count != 1 {
		t.Fatalf("master rows = %d, err = %v", count, err)
	}
}

func TestPostgresStoreEvidenceCRUD(t *testing.T) {
	store, _, owner, _ := openResumeStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := store.CreateEvidence(ctx, owner, EvidenceInput{Type: "invented", Title: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad enum error = %v", err)
	}
	created, err := store.CreateEvidence(ctx, owner, EvidenceInput{
		Type: EvidenceTypeCertification, Title: "AWS Developer",
		Description: "Certified", Dates: "2023", Skills: []string{"AWS", "Go"},
		Link:       "https://example.test/cert",
		Attachment: &Attachment{FileName: "proof.txt", SizeBytes: 42, ContentType: "text/plain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Attachment == nil || created.Attachment.SizeBytes != 42 || len(created.Skills) != 2 {
		t.Fatalf("created item = %+v", created)
	}

	fetched, err := store.GetEvidence(ctx, owner, created.ID)
	if err != nil || fetched.Title != created.Title || fetched.Attachment == nil {
		t.Fatalf("fetched item = %+v, err = %v", fetched, err)
	}
	title := "Corrected title"
	updated, err := store.UpdateEvidence(ctx, owner, created.ID, EvidencePatch{Title: &title})
	if err != nil || updated.Title != title {
		t.Fatalf("updated item = %+v, err = %v", updated, err)
	}
	if updated.Attachment == nil || updated.UpdatedAt == created.UpdatedAt {
		t.Fatalf("unrelated fields changed: %+v", updated)
	}
	raw := json.RawMessage("null")
	updated, err = store.UpdateEvidence(ctx, owner, created.ID, EvidencePatch{Attachment: &raw})
	if err != nil || updated.Attachment != nil {
		t.Fatalf("cleared attachment = %+v, err = %v", updated, err)
	}

	items, err := store.ListEvidence(ctx, owner, 10)
	if err != nil || len(items) != 1 || items[0].ID != created.ID {
		t.Fatalf("list = %+v, err = %v", items, err)
	}
	deleted, err := store.DeleteEvidence(ctx, owner, created.ID)
	if err != nil || !deleted {
		t.Fatalf("delete = %v, err = %v", deleted, err)
	}
	if _, err := store.GetEvidence(ctx, owner, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete error = %v", err)
	}
}

func ptr(value string) *string { return &value }

func TestPostgresJobSnapshotOwnership(t *testing.T) {
	store, db, owner, other := openResumeStore(t)
	ctx := context.Background()
	var app string
	if err := db.QueryRowContext(ctx, `INSERT INTO public.applications (user_id,company,role,status) VALUES ($1,'Example','Engineer','saved') RETURNING id::text`, owner).Scan(&app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), `DELETE FROM public.applications WHERE id=$1`, app); err != nil {
			t.Error(err)
		}
	})
	if _, err := store.CreateJobSnapshot(ctx, owner, app, "job", false); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("missing confirmation: %v", err)
	}
	if _, err := store.CreateJobSnapshot(ctx, other, app, "job", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner create: %v", err)
	}
	snapshot, err := store.CreateJobSnapshot(ctx, owner, app, "job", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.GetJobSnapshot(ctx, other, snapshot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner read: %v", err)
	}
	got, err := store.GetJobSnapshot(ctx, owner, snapshot.ID)
	if err != nil || got.Text != "job" {
		t.Fatalf("read: %#v %v", got, err)
	}
	fetched, err := store.CreateFetchedJobSnapshot(ctx, owner, app, "https://jobs.example/posting", "fetched job", true)
	if err != nil {
		t.Fatal(err)
	}
	if fetched.SourceKind != "application_url" || fetched.SourceURL != "https://jobs.example/posting" || fetched.Text != "fetched job" {
		t.Fatalf("fetched snapshot = %#v", fetched)
	}
}
