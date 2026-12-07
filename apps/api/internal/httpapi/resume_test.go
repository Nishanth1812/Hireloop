package httpapi

import (
	"context"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/clerk"
	"hireloop/api/internal/resume"
)

// fakeResumeStore records the owner each route supplied and keeps the minimal
// state needed to assert the review and CRUD contracts without a database.
type fakeResumeStore struct {
	master   *resume.Master
	items    map[string]resume.EvidenceItem
	owners   []string
	sequence int
}

func newFakeResumeStore() *fakeResumeStore {
	return &fakeResumeStore{items: map[string]resume.EvidenceItem{}}
}

func (f *fakeResumeStore) record(owner string) { f.owners = append(f.owners, owner) }

func (f *fakeResumeStore) Master(_ context.Context, owner string) (resume.Master, error) {
	f.record(owner)
	if f.master == nil {
		return resume.Master{}, resume.ErrNotFound
	}
	return *f.master, nil
}

func (f *fakeResumeStore) SaveMaster(_ context.Context, owner string, sections resume.Sections, expected string, confirm bool) (resume.Master, error) {
	f.record(owner)
	if !confirm {
		return resume.Master{}, resume.ErrConfirmRequired
	}
	if f.master != nil && expected != f.master.UpdatedAt {
		return resume.Master{}, resume.ErrConflict
	}
	if f.master == nil && expected != "" {
		return resume.Master{}, resume.ErrConflict
	}
	if err := sections.Valid(); err != nil {
		return resume.Master{}, err
	}
	f.master = &resume.Master{Sections: sections.Normalize(), UpdatedAt: "stamp-1"}
	return *f.master, nil
}

func (f *fakeResumeStore) CreateEvidence(_ context.Context, owner string, in resume.EvidenceInput) (resume.EvidenceItem, error) {
	f.record(owner)
	in = in.Normalize()
	if err := in.Valid(); err != nil {
		return resume.EvidenceItem{}, err
	}
	f.sequence++
	id := "00000000-0000-0000-0000-" + strings.Repeat("0", 11) + string(rune('0'+f.sequence))
	item := resume.EvidenceItem{
		ID: id, Type: in.Type, Title: in.Title, Description: in.Description,
		Dates: in.Dates, Skills: in.Skills, Link: in.Link, Attachment: in.Attachment,
		CreatedAt: "now", UpdatedAt: "now",
	}
	f.items[id] = item
	return item, nil
}

func (f *fakeResumeStore) ListEvidence(_ context.Context, owner string, limit int) ([]resume.EvidenceItem, error) {
	f.record(owner)
	items := make([]resume.EvidenceItem, 0, len(f.items))
	for _, item := range f.items {
		items = append(items, item)
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (f *fakeResumeStore) GetEvidence(_ context.Context, owner, id string) (resume.EvidenceItem, error) {
	f.record(owner)
	item, ok := f.items[id]
	if !ok {
		return resume.EvidenceItem{}, resume.ErrNotFound
	}
	return item, nil
}

func (f *fakeResumeStore) UpdateEvidence(ctx context.Context, owner, id string, patch resume.EvidencePatch) (resume.EvidenceItem, error) {
	item, err := f.GetEvidence(ctx, owner, id)
	if err != nil {
		return resume.EvidenceItem{}, err
	}
	in := resume.EvidenceInput{
		Type: item.Type, Title: item.Title, Description: item.Description,
		Dates: item.Dates, Skills: item.Skills, Link: item.Link, Attachment: item.Attachment,
	}
	next, err := patch.Apply(in)
	if err != nil {
		return resume.EvidenceItem{}, err
	}
	item.Type, item.Title, item.Description = next.Type, next.Title, next.Description
	item.Dates, item.Skills, item.Link = next.Dates, next.Skills, next.Link
	item.Attachment = next.Attachment
	f.items[id] = item
	return item, nil
}

func (f *fakeResumeStore) DeleteEvidence(_ context.Context, owner, id string) (bool, error) {
	f.record(owner)
	if _, ok := f.items[id]; !ok {
		return false, nil
	}
	delete(f.items, id)
	return true, nil
}

func resumeHandler(t *testing.T, store resumeStore) (http.Handler, string) {
	t.Helper()
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": "user_clerk_resume"}, "kid-resume")
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"kid-resume": &key.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	owner := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	mapper := testMapper{bindings: map[string]string{"user_clerk_resume": owner}}
	handler := NewHandlerWithResume(verifier, mapper, nil, nil, nil, nil, nil, nil, nil, defaultIntakePolicy(), store)
	return handler, token
}

func TestResumeExtractIsOfflineAndNeverPersists(t *testing.T) {
	store := newFakeResumeStore()
	handler, token := resumeHandler(t, store)
	body := `{"text":"Summary\nBuilt reliable APIs.\n\nSkills\nGo, Rust\n\n# Hobbies\nChess","file_name":"resume.txt"}`
	res := requireAuth(t, handler, http.MethodPost, "/api/resume/extract", token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"summary":"Built reliable APIs."`) ||
		!strings.Contains(res.Body.String(), `"other":["# Hobbies","Chess"]`) {
		t.Fatalf("sections = %s", res.Body.String())
	}
	if len(store.owners) != 0 {
		t.Fatalf("extraction touched the store: %v", store.owners)
	}
	res = requireAuth(t, handler, http.MethodPost, "/api/resume/extract", token, `{"text":"hello","owner":"other"}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodPost, "/api/resume/extract", token, `{"text":"hello","file_name":"resume.pdf"}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("pdf status = %d", res.Code)
	}
}

func TestResumeMasterRequiresReviewAndUsesBoundOwner(t *testing.T) {
	store := newFakeResumeStore()
	handler, token := resumeHandler(t, store)
	res := requireAuth(t, handler, http.MethodGet, "/api/resume/master", token, "")
	if res.Code != http.StatusNotFound {
		t.Fatalf("missing master status = %d", res.Code)
	}

	body := `{"sections":{"summary":"Reviewed summary","experience":[],"education":[],"projects":[],"skills":[],"certifications":[],"other":[]},"expected_updated_at":""}`
	res = requireAuth(t, handler, http.MethodPut, "/api/resume/master", token, body)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed save status = %d", res.Code)
	}
	if store.master != nil {
		t.Fatal("master was saved without confirmation")
	}
	body = strings.Replace(body, `"expected_updated_at":""`, `"confirm":true,"expected_updated_at":""`, 1)
	res = requireAuth(t, handler, http.MethodPut, "/api/resume/master", token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("confirmed save status = %d, body = %s", res.Code, res.Body.String())
	}
	if store.master == nil || store.master.Sections.Summary != "Reviewed summary" {
		t.Fatalf("stored master = %+v", store.master)
	}
	for _, owner := range store.owners {
		if owner != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" {
			t.Fatalf("owner = %q, want bound owner", owner)
		}
	}

	res = requireAuth(t, handler, http.MethodPut, "/api/resume/master", token, body)
	if res.Code != http.StatusConflict {
		t.Fatalf("stale replace status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodPut, "/api/resume/master", token,
		strings.Replace(body, `"confirm":true`, `"confirm":true,"user_id":"attacker"`, 1))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("owner field status = %d", res.Code)
	}
}

func TestResumeEvidenceCRUD(t *testing.T) {
	store := newFakeResumeStore()
	handler, token := resumeHandler(t, store)
	create := `{"type":"internship","title":"Intern at Acme","description":"Shipped a feature","dates":"Jun 2025","skills":["Go"],"link":"https://example.test"}`
	res := requireAuth(t, handler, http.MethodPost, "/api/resume/evidence", token, create)
	if res.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", res.Code, res.Body.String())
	}
	const id = "00000000-0000-0000-0000-000000000001"
	if store.items[id].Title != "Intern at Acme" {
		t.Fatalf("created item = %+v", store.items)
	}
	for _, owner := range store.owners {
		if owner != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" {
			t.Fatalf("owner = %q, want bound owner", owner)
		}
	}

	res = requireAuth(t, handler, http.MethodGet, "/api/resume/evidence/"+id, token, "")
	if res.Code != http.StatusOK {
		t.Fatalf("get status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodGet, "/api/resume/evidence/not-a-uuid", token, "")
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodPatch, "/api/resume/evidence/"+id, token, `{"type":"hackathon"}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("bad enum status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodPatch, "/api/resume/evidence/"+id, token, `{"title":"Corrected","attachment":null}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"title":"Corrected"`) {
		t.Fatalf("patch status = %d, body = %s", res.Code, res.Body.String())
	}
	res = requireAuth(t, handler, http.MethodPatch, "/api/resume/evidence/"+id, token, `{}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("empty patch status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodGet, "/api/resume/evidence?limit=0", token, "")
	if res.Code != http.StatusBadRequest {
		t.Fatalf("bad limit status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodGet, "/api/resume/evidence", token, "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"count":1`) {
		t.Fatalf("list status = %d, body = %s", res.Code, res.Body.String())
	}
	res = requireAuth(t, handler, http.MethodDelete, "/api/resume/evidence/"+id, token, "")
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d", res.Code)
	}
	res = requireAuth(t, handler, http.MethodGet, "/api/resume/evidence/"+id, token, "")
	if res.Code != http.StatusNotFound {
		t.Fatalf("get after delete status = %d", res.Code)
	}
}

func TestResumePersistenceRoutesFailClosedWithoutStore(t *testing.T) {
	handler, token := resumeHandler(t, nil)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/resume/master", ""},
		{http.MethodPut, "/api/resume/master", `{"sections":{},"confirm":true}`},
		{http.MethodPost, "/api/resume/evidence", `{"type":"other","title":"x"}`},
		{http.MethodGet, "/api/resume/evidence", ""},
		{http.MethodDelete, "/api/resume/evidence/00000000-0000-0000-0000-000000000001", ""},
	} {
		res := requireAuth(t, handler, tc.method, tc.path, token, tc.body)
		if res.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d, want 503", tc.method, tc.path, res.Code)
		}
	}
	res := requireAuth(t, handler, http.MethodPost, "/api/resume/extract", token, `{"text":"Summary\nHello"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("offline extract status = %d", res.Code)
	}
}

func TestResumeRoutesRequireAuthentication(t *testing.T) {
	handler, _ := resumeHandler(t, newFakeResumeStore())
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/resume/extract"},
		{http.MethodGet, "/api/resume/master"},
		{http.MethodGet, "/api/resume/evidence"},
	} {
		res := requireAuth(t, handler, tc.method, tc.path, "", "")
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated status = %d", tc.method, tc.path, res.Code)
		}
	}
}

func TestResumeConflictMessageCoversStaleAndAlreadyAppliedChanges(t *testing.T) {
	w := httptest.NewRecorder()
	resumeFailure(w, resume.ErrConflict)
	if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != "résumé state changed; reload the latest version" {
		t.Fatalf("conflict response = %d %q", w.Code, w.Body.String())
	}
}
