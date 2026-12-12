package httpapi

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/clerk"
	"hireloop/api/internal/discovery"
)

const discoveryListingID = "00000000-0000-4000-8000-000000000001"

type fakeDiscoveryStore struct {
	page        discovery.ListResult
	prefs       discovery.Preferences
	save        discovery.SaveResult
	err         error
	owners      []string
	savedPrefs  discovery.Preferences
	saveCalls   int
	writeCalls  int
	listingIDs  []string
	savedStamps []string
}

func (f *fakeDiscoveryStore) List(_ context.Context, owner string, _ time.Time) (discovery.ListResult, error) {
	f.owners = append(f.owners, owner)
	return f.page, f.err
}

func (f *fakeDiscoveryStore) GetPreferences(_ context.Context, owner string) (discovery.Preferences, error) {
	f.owners = append(f.owners, owner)
	return f.prefs, f.err
}

func (f *fakeDiscoveryStore) SavePreferences(_ context.Context, owner, stamp string, prefs discovery.Preferences) (discovery.Preferences, error) {
	f.owners = append(f.owners, owner)
	f.writeCalls++
	f.savedPrefs = prefs
	f.savedStamps = append(f.savedStamps, stamp)
	return f.prefs, f.err
}

func (f *fakeDiscoveryStore) SaveToTracker(_ context.Context, owner, listingID string) (discovery.SaveResult, error) {
	f.owners = append(f.owners, owner)
	f.saveCalls++
	f.listingIDs = append(f.listingIDs, listingID)
	return f.save, f.err
}

func discoveryHTTPHandler(t *testing.T, store discovery.Store) (http.Handler, string) {
	t.Helper()
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": "discovery_user"}, "discovery-key")
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"discovery-key": &key.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	mapper := testMapper{bindings: map[string]string{"discovery_user": "owner-discovery"}}
	handler := newHandlerWithProvider(verifier, mapper, &isolationStore{owner: "owner-discovery"}, nil, nil, nil, nil, nil, nil,
		defaultIntakePolicy(), nil, nil, nil, nil, nil, store, nil)
	return handler, token
}

func discoveryRequest(method, path, token, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}

func TestDiscoveryRoutesRequireAuthenticationAndStore(t *testing.T) {
	handler, token := discoveryHTTPHandler(t, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodGet, "/api/discovery", "", ""))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.Code)
	}
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/discovery", ""},
		{http.MethodGet, "/api/discovery/preferences", ""},
		{http.MethodPut, "/api/discovery/preferences", `{"stamp":""}`},
		{http.MethodPost, "/api/discovery/listings/" + discoveryListingID + "/save", `{"confirm":true}`},
	} {
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, discoveryRequest(route.method, route.path, token, route.body))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s without store status = %d", route.method, route.path, response.Code)
		}
	}
}

func TestDiscoveryListReturnsHonestEmptyRegistryState(t *testing.T) {
	store := &fakeDiscoveryStore{page: discovery.ListResult{Items: []discovery.Listing{}, Sources: []discovery.SourceSummary{}, DegradedSources: []discovery.SourceSummary{}, NoSourcesConfigured: true}}
	handler, token := discoveryHTTPHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodGet, "/api/discovery", token, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	var page discovery.ListResult
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if !page.NoSourcesConfigured || len(page.Sources) != 0 || page.Items == nil {
		t.Fatalf("empty registry response = %+v", page)
	}
	if len(store.owners) != 1 || store.owners[0] != "owner-discovery" {
		t.Fatalf("list used owner %v, want the bound owner only", store.owners)
	}
}

func TestDiscoveryListHidesStoreFailureDetails(t *testing.T) {
	handler, token := discoveryHTTPHandler(t, &fakeDiscoveryStore{err: errors.New("database offline")})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodGet, "/api/discovery", token, ""))
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "offline") {
		t.Fatalf("status = %d body = %q", response.Code, response.Body.String())
	}
}

func TestDiscoveryPreferencesRejectOwnerFieldsAndInvalidValues(t *testing.T) {
	store := &fakeDiscoveryStore{}
	handler, token := discoveryHTTPHandler(t, store)
	for name, body := range map[string]string{
		"owner field":     `{"user_id":"victim","stamp":""}`,
		"unknown policy":  `{"remote_policy":"anywhere","stamp":""}`,
		"negative salary": `{"salary_min":-1,"stamp":""}`,
		"trailing data":   `{"stamp":""} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, discoveryRequest(http.MethodPut, "/api/discovery/preferences", token, body))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
			}
		})
	}
	if store.writeCalls != 0 {
		t.Fatalf("invalid preferences reached the store %d times", store.writeCalls)
	}
}

func TestDiscoveryPreferencesReturnConflictForStaleStamp(t *testing.T) {
	store := &fakeDiscoveryStore{err: discovery.ErrStalePreferences}
	handler, token := discoveryHTTPHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPut, "/api/discovery/preferences", token,
		`{"role_keywords":["Go"],"locations":[],"remote_policy":"","visa_required":false,"hidden_sources":[],"stamp":"stale"}`))
	if response.Code != http.StatusConflict || store.writeCalls != 1 || store.savedStamps[0] != "stale" {
		t.Fatalf("stale preference status=%d writes=%d stamps=%v", response.Code, store.writeCalls, store.savedStamps)
	}
}

func TestDiscoveryPreferencesGetReturnsOwnersStamp(t *testing.T) {
	store := &fakeDiscoveryStore{prefs: discovery.Preferences{RoleKeywords: []string{"Go"}, Stamp: "0b1c"}}
	handler, token := discoveryHTTPHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodGet, "/api/discovery/preferences", token, ""))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"stamp":"0b1c"`) {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
}

func TestDiscoverySaveRequiresConfirmationAndCreatesOnlySavedStage(t *testing.T) {
	store := &fakeDiscoveryStore{save: discovery.SaveResult{Application: applications.Application{ID: "app-1", Status: applications.StatusSaved}}}
	handler, token := discoveryHTTPHandler(t, store)
	path := "/api/discovery/listings/" + discoveryListingID + "/save"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, path, token, `{}`))
	if response.Code != http.StatusBadRequest || store.saveCalls != 0 {
		t.Fatalf("unconfirmed save status=%d calls=%d", response.Code, store.saveCalls)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, path, token, `{"confirm":true}`))
	body := response.Body.String()
	if response.Code != http.StatusCreated || store.saveCalls != 1 || !strings.Contains(body, `"status":"saved"`) || strings.Contains(strings.ToLower(body), "apply") {
		t.Fatalf("save response status=%d calls=%d body=%s", response.Code, store.saveCalls, body)
	}
	if store.listingIDs[0] != discoveryListingID || store.owners[len(store.owners)-1] != "owner-discovery" {
		t.Fatalf("save used listing %q owner %v", store.listingIDs[0], store.owners)
	}
}

func TestDiscoverySaveRejectsMalformedAndUnknownListings(t *testing.T) {
	store := &fakeDiscoveryStore{}
	handler, token := discoveryHTTPHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, "/api/discovery/listings/not-a-uuid/save", token, `{"confirm":true}`))
	if response.Code != http.StatusNotFound || store.saveCalls != 0 {
		t.Fatalf("malformed listing status=%d calls=%d", response.Code, store.saveCalls)
	}
	store.err = discovery.ErrListingNotFound
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, "/api/discovery/listings/"+discoveryListingID+"/save", token, `{"confirm":true,"application_id":"x"}`))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, "/api/discovery/listings/"+discoveryListingID+"/save", token, `{"confirm":true}`))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown listing status = %d", response.Code)
	}
}

func TestDiscoverySaveReturnsOKForReplay(t *testing.T) {
	store := &fakeDiscoveryStore{save: discovery.SaveResult{Application: applications.Application{ID: "app-1", Status: applications.StatusSaved}, AlreadySaved: true}}
	handler, token := discoveryHTTPHandler(t, store)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, discoveryRequest(http.MethodPost, "/api/discovery/listings/"+discoveryListingID+"/save", token, `{"confirm":true}`))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"already_saved":true`) {
		t.Fatalf("replay status=%d body=%s", response.Code, response.Body.String())
	}
}
