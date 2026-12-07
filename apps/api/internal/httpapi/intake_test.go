package httpapi

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/clerk"
	"hireloop/api/internal/intake"
	"hireloop/api/internal/monitoring"
)

type fakeIntakeStore struct {
	owner   string
	limit   int
	input   intake.Input
	items   []intake.Evidence
	result  intake.Evidence
	err     error
	creates int
}

func (f *fakeIntakeStore) Create(_ context.Context, owner string, in intake.Input) (intake.Evidence, error) {
	f.owner = owner
	f.input = in
	f.creates++
	if f.err != nil {
		return intake.Evidence{}, f.err
	}
	return f.result, nil
}

func (f *fakeIntakeStore) List(_ context.Context, owner string, limit int) ([]intake.Evidence, error) {
	f.owner = owner
	f.limit = limit
	if f.err != nil {
		return nil, f.err
	}
	return f.items, nil
}

func intakeTestHandler(t *testing.T, store intakeStore) (http.Handler, string, string) {
	t.Helper()
	return intakeTestHandlerWithPolicy(t, store, defaultIntakePolicy())
}

func intakeTestHandlerWithPolicy(t *testing.T, store intakeStore, policy IntakePolicy) (http.Handler, string, string) {
	t.Helper()
	now := time.Now()
	tokenA, keyA := signTestRS256(t, now, map[string]any{"sub": "intake-clerk-a"}, "kid-1")
	tokenB := signTestRS256WithKey(t, keyA, now, map[string]any{"sub": "intake-clerk-b"}, "kid-1")
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"kid-1": &keyA.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	mapper := testMapper{bindings: map[string]string{
		"intake-clerk-a": "owner-a", "intake-clerk-b": "owner-b",
	}}
	handler := NewHandlerWithIntakePolicy(verifier, mapper, nil, nil, nil, nil, nil, nil, store, policy)
	return handler, tokenA, tokenB
}

func intakeRequest(method, path, token, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}

func TestIntakeCaptureRequiresAuthentication(t *testing.T) {
	handler, _, _ := intakeTestHandler(t, &fakeIntakeStore{})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", "", `{"content":"hi","source_type":"paste"}`))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestIntakeRoutesUnavailableWithoutStore(t *testing.T) {
	handler, token, _ := intakeTestHandler(t, nil)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/intake/evidence", `{"content":"hi","source_type":"paste"}`},
		{http.MethodGet, "/api/intake/evidence", ""},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(tc.method, tc.path, token, tc.body))
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status = %d, want 503", tc.method, tc.path, response.Code)
		}
	}
}

func TestIntakeCaptureUsesSessionOwnerNeverBodyOwner(t *testing.T) {
	store := &fakeIntakeStore{result: intake.Evidence{
		ID: "ev-1", SourceType: "paste", Excerpt: "captured excerpt",
		ContentHash: strings.Repeat("a", 64), RetentionUntil: "2026-12-05T09:30:00Z",
		CreatedAt: "2026-11-28T09:30:00Z",
	}}
	handler, tokenA, tokenB := intakeTestHandler(t, store)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", tokenA,
		`{"content":"hello","source_type":"paste"}`))
	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if store.owner != "owner-a" {
		t.Fatalf("owner = %q, want owner-a", store.owner)
	}
	if store.input.Content != "hello" || store.input.SourceType != "paste" {
		t.Fatalf("input = %+v", store.input)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["excerpt"] != "captured excerpt" {
		t.Fatalf("excerpt = %v", body["excerpt"])
	}
	for _, forbidden := range []string{"owner", "owner_id", "user_id", "content"} {
		if _, present := body[forbidden]; present {
			t.Errorf("response exposed %q", forbidden)
		}
	}

	// A different session gets a different owner; no request field can choose it.
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", tokenB,
		`{"content":"hello","source_type":"paste"}`))
	if response.Code != http.StatusCreated || store.owner != "owner-b" {
		t.Fatalf("second capture: status = %d, owner = %q", response.Code, store.owner)
	}
}

func TestIntakeCaptureRejectsUnknownFieldsAndInvalidInput(t *testing.T) {
	store := &fakeIntakeStore{err: intake.ErrInvalid}
	handler, token, _ := intakeTestHandler(t, store)
	for _, body := range []string{
		`{"content":"hi","source_type":"paste","owner_id":"owner-b"}`,
		`{"content":"hi","source_type":"paste","user_id":"owner-b"}`,
		`{"content":"hi","source_type":"paste","extra":1}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", token, body))
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400", body, response.Code)
		}
	}

	store.err = intake.ErrTooLarge
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", token,
		`{"content":"hi","source_type":"paste"}`))
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "100 KB") {
		t.Fatalf("oversize status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestIntakeListIsOwnerScopedAndBounded(t *testing.T) {
	store := &fakeIntakeStore{}
	handler, tokenA, tokenB := intakeTestHandler(t, store)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/evidence?limit=5", tokenA, ""))
	if response.Code != http.StatusOK || store.owner != "owner-a" || store.limit != 5 {
		t.Fatalf("status = %d, owner = %q, limit = %d", response.Code, store.owner, store.limit)
	}
	if body := response.Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Fatalf("empty list must be an array: %s", body)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/evidence", tokenB, ""))
	if response.Code != http.StatusOK || store.owner != "owner-b" || store.limit != intake.DefaultListLimit {
		t.Fatalf("status = %d, owner = %q, limit = %d", response.Code, store.owner, store.limit)
	}

	for _, query := range []string{"?limit=0", "?limit=51", "?limit=abc"} {
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/evidence"+query, tokenA, ""))
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", query, response.Code)
		}
	}

	store.err = errors.New("database down")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/evidence", tokenA, ""))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("store failure status = %d, want 503", response.Code)
	}
}

func TestIntakeKillSwitchDisablesCapture(t *testing.T) {
	store := &fakeIntakeStore{}
	handler, token, _ := intakeTestHandlerWithPolicy(t, store, IntakePolicy{Enabled: false})

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", token,
		`{"content":"hello","source_type":"paste"}`))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if store.creates != 0 {
		t.Fatalf("disabled intake reached the store %d times", store.creates)
	}
	// Reads stay available: a disabled capture path must not hide old evidence.
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodGet, "/api/intake/evidence", token, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200", response.Code)
	}
}

func TestIntakeRateLimitIsPerOwnerAndTimeBounded(t *testing.T) {
	now := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	clock := &now
	policy := IntakePolicy{Enabled: true, Limit: 2, Window: time.Minute, Now: func() time.Time { return *clock }}
	store := &fakeIntakeStore{}
	handler, tokenA, tokenB := intakeTestHandlerWithPolicy(t, store, policy)
	body := `{"content":"hello","source_type":"paste"}`

	post := func(token string) int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", token, body))
		return response.Code
	}
	if code := post(tokenA); code != http.StatusCreated {
		t.Fatalf("first capture = %d", code)
	}
	if code := post(tokenA); code != http.StatusCreated {
		t.Fatalf("second capture = %d", code)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, intakeRequest(http.MethodPost, "/api/intake/evidence", tokenA, body))
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("third capture = %d, Retry-After = %q", response.Code, response.Header().Get("Retry-After"))
	}
	if store.creates != 2 {
		t.Fatalf("store calls = %d, want 2", store.creates)
	}
	// A different verified owner has its own budget.
	if code := post(tokenB); code != http.StatusCreated {
		t.Fatalf("other owner capture = %d", code)
	}
	// After the window passes the original owner can capture again.
	*clock = now.Add(time.Minute + time.Second)
	if code := post(tokenA); code != http.StatusCreated {
		t.Fatalf("capture after window = %d", code)
	}
}

func TestManualIntakeRateLimitEventDoesNotLogRequestData(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, _ := monitoring.Snapshot()
	policy := IntakePolicy{Enabled: true, Limit: 1, Window: time.Minute}
	handler, token, _ := intakeTestHandlerWithPolicy(t, &fakeIntakeStore{}, policy)
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, intakeRequest(http.MethodPost, "/api/intake/evidence", token,
		`{"content":"ordinary text","source_type":"paste"}`))
	if first.Code != http.StatusCreated {
		t.Fatalf("first capture = %d", first.Code)
	}
	second := httptest.NewRecorder()
	body := `{"content":"PRIVATE_REQUEST_BODY resume text","source_type":"paste","code":"PRIVATE_CODE","alias":"PRIVATE_ALIAS"}`
	handler.ServeHTTP(second, intakeRequest(http.MethodPost, "/api/intake/evidence", token, body))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("limited capture = %d", second.Code)
	}
	got := output.String()
	if !strings.Contains(got, "event=intake_rejected reason=rate_limited") {
		t.Fatalf("redacted rejection event missing: %q", got)
	}
	for _, sensitive := range []string{"PRIVATE_REQUEST_BODY", "PRIVATE_CODE", "PRIVATE_ALIAS", "resume text", token} {
		if strings.Contains(got, sensitive) {
			t.Fatalf("intake rejection log leaked %q: %q", sensitive, got)
		}
	}
	after, _ := monitoring.Snapshot()
	if after["intake_rejected_rate_limited"] != before["intake_rejected_rate_limited"]+1 {
		t.Fatalf("rate-limit rejection counter = %d", after["intake_rejected_rate_limited"])
	}
}
