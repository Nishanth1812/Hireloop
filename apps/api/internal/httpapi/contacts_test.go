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
	"hireloop/api/internal/contacts"
)

const contactAppID = "11111111-1111-4111-8111-111111111111"

type fakeContactStore struct {
	owners    []string
	err       error
	item      contacts.Contact
	in        contacts.Input
	patch     contacts.Patch
	truncated bool
}

func (f *fakeContactStore) Create(_ context.Context, owner, _ string, in contacts.Input) (contacts.Contact, error) {
	f.owners = append(f.owners, owner)
	f.in = in
	return f.item, f.err
}
func (f *fakeContactStore) List(_ context.Context, owner, _ string) ([]contacts.Contact, error) {
	f.owners = append(f.owners, owner)
	return []contacts.Contact{f.item}, f.err
}
func (f *fakeContactStore) ListAll(_ context.Context, owner string) ([]contacts.Contact, bool, error) {
	f.owners = append(f.owners, owner)
	return []contacts.Contact{f.item}, f.truncated, f.err
}
func (f *fakeContactStore) Update(_ context.Context, owner, _ string, p contacts.Patch) (contacts.Contact, error) {
	f.owners = append(f.owners, owner)
	f.patch = p
	return f.item, f.err
}
func (f *fakeContactStore) Delete(_ context.Context, owner, _ string) error {
	f.owners = append(f.owners, owner)
	return f.err
}

func contactHandler(t *testing.T, store contacts.Store) (http.Handler, string) {
	t.Helper()
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": "contact_user"}, "contact-key")
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"contact-key": &key.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	mapper := testMapper{bindings: map[string]string{"contact_user": "owner-contact"}}
	return newHandlerWithProvider(verifier, mapper, &isolationStore{owner: "owner-contact"}, nil, nil, nil, nil, nil, nil,
		defaultIntakePolicy(), nil, nil, nil, nil, nil, nil, store), token
}

func contactDo(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	return response
}

func TestContactRoutesRequireAuthenticationAndAStore(t *testing.T) {
	h, token := contactHandler(t, nil)
	if got := contactDo(h, http.MethodGet, "/api/applications/"+contactAppID+"/contacts", "", "").Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", got)
	}
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/applications/" + contactAppID + "/contacts", `{"name":"Sam"}`},
		{http.MethodGet, "/api/applications/" + contactAppID + "/contacts", ""},
		{http.MethodGet, "/api/contacts", ""},
		{http.MethodPatch, "/api/contacts/" + contactAppID, `{"name":"Sam"}`},
		{http.MethodDelete, "/api/contacts/" + contactAppID, ""},
	} {
		if got := contactDo(h, route.method, route.path, token, route.body).Code; got != http.StatusServiceUnavailable {
			t.Fatalf("%s %s without store = %d", route.method, route.path, got)
		}
	}
}

func TestContactRoutesUseTheVerifiedOwnerAndMapErrors(t *testing.T) {
	store := &fakeContactStore{item: contacts.Contact{ID: contactAppID, ApplicationID: contactAppID, Name: "Sam"}}
	h, token := contactHandler(t, store)

	created := contactDo(h, http.MethodPost, "/api/applications/"+contactAppID+"/contacts", token, `{"name":"Sam","email":"sam@acme.test"}`)
	if created.Code != http.StatusCreated || store.in.Email != "sam@acme.test" {
		t.Fatalf("create = %d %q", created.Code, created.Body.String())
	}
	if created.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("contacts must not be cached")
	}
	list := contactDo(h, http.MethodGet, "/api/applications/"+contactAppID+"/contacts", token, "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"count":1`) {
		t.Fatalf("list = %d %q", list.Code, list.Body.String())
	}
	all := contactDo(h, http.MethodGet, "/api/contacts", token, "")
	if all.Code != http.StatusOK || !strings.Contains(all.Body.String(), `"count":1`) || !strings.Contains(all.Body.String(), `"truncated":false`) {
		t.Fatalf("list all = %d %q", all.Code, all.Body.String())
	}
	if got := contactDo(h, http.MethodPatch, "/api/contacts/"+contactAppID, token, `{"title":"Recruiter"}`).Code; got != http.StatusOK || *store.patch.Title != "Recruiter" {
		t.Fatalf("patch = %d", got)
	}
	if got := contactDo(h, http.MethodDelete, "/api/contacts/"+contactAppID, token, "").Code; got != http.StatusNoContent {
		t.Fatalf("delete = %d", got)
	}
	for _, owner := range store.owners {
		if owner != "owner-contact" {
			t.Fatalf("store saw owner %q, want the verified owner", owner)
		}
	}

	for _, tc := range []struct {
		err  error
		want int
	}{
		{contacts.ErrInvalid, http.StatusBadRequest},
		{contacts.ErrNotFound, http.StatusNotFound},
		{contacts.ErrLimit, http.StatusConflict},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		store.err = tc.err
		if got := contactDo(h, http.MethodDelete, "/api/contacts/"+contactAppID, token, "").Code; got != tc.want {
			t.Fatalf("error %v mapped to %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestContactRoutesRejectBadRequestsBeforeTheStore(t *testing.T) {
	store := &fakeContactStore{}
	h, token := contactHandler(t, store)
	for name, route := range map[string]struct{ method, path, body string }{
		"bad application id": {http.MethodPost, "/api/applications/not-a-uuid/contacts", `{"name":"Sam"}`},
		"unknown field":      {http.MethodPost, "/api/applications/" + contactAppID + "/contacts", `{"name":"Sam","owner":"x"}`},
		"trailing data":      {http.MethodPost, "/api/applications/" + contactAppID + "/contacts", `{"name":"Sam"} {}`},
		"empty patch":        {http.MethodPatch, "/api/contacts/" + contactAppID, `{}`},
		"bad contact id":     {http.MethodDelete, "/api/contacts/nope", ""},
	} {
		if got := contactDo(h, route.method, route.path, token, route.body).Code; got != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, got)
		}
	}
	if len(store.owners) != 0 {
		t.Fatalf("store was called for rejected requests: %v", store.owners)
	}
}
