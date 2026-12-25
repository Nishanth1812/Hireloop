package httpapi

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/clerk"
)

const (
	headersPath = "/api/applications/csv/headers"
	previewPath = "/api/applications/csv/preview"
	confirmPath = "/api/applications/csv/confirm"
)

func csvJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCSVHeadersRequiresAuth(t *testing.T) {
	handler, _, _ := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{"delimiter": ",", "content": "company,role\nAcme,Engineer"})
	res := requireAuth(t, handler, http.MethodPost, headersPath, "", body)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", res.Code)
	}
}

func TestCSVHeadersReturnsHeaders(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter": ",",
		"content":   "company,role,status\nAcme,Engineer,applied",
	})
	res := requireAuth(t, handler, http.MethodPost, headersPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed struct {
		Headers []string `json:"headers"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	want := []string{"company", "role", "status"}
	if len(parsed.Headers) != len(want) {
		t.Fatalf("headers = %q, want %q", parsed.Headers, want)
	}
	for i := range want {
		if parsed.Headers[i] != want[i] {
			t.Fatalf("headers = %q, want %q", parsed.Headers, want)
		}
	}
}

func TestCSVHeadersAllDelimiters(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delimiter string
		content   string
	}{
		{"comma", ",", "company,role\nAcme,Engineer"},
		{"semicolon", ";", "company;role\nAcme;Engineer"},
		{"tab", "\t", "company\trole\nAcme\tEngineer"},
		{"tab escape", `\t`, "company\trole\nAcme\tEngineer"},
		{"pipe", "|", "company|role\nAcme|Engineer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, token := clerkHandler(t, "subject-a", "owner-a")
			body := csvJSON(t, map[string]any{"delimiter": tc.delimiter, "content": tc.content})
			res := requireAuth(t, handler, http.MethodPost, headersPath, token, body)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
			}
			var parsed struct {
				Headers []string `json:"headers"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
				t.Fatal(err)
			}
			if len(parsed.Headers) != 2 || parsed.Headers[0] != "company" || parsed.Headers[1] != "role" {
				t.Fatalf("headers = %q, want [company role]", parsed.Headers)
			}
		})
	}
}

func TestCSVHeadersHandlesBOM(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter": ",",
		"content":   "\uFEFFcompany,role\nAcme,Engineer",
	})
	res := requireAuth(t, handler, http.MethodPost, headersPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"company"`) {
		t.Fatalf("BOM was not stripped from header: %s", res.Body.String())
	}
}

func TestCSVHeadersRejectsBadRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"invalid delimiter", csvJSON(t, map[string]any{"delimiter": ":", "content": "company:role\nAcme:Engineer"})},
		{"empty delimiter", csvJSON(t, map[string]any{"delimiter": "", "content": "company,role\nAcme,Engineer"})},
		{"empty content", csvJSON(t, map[string]any{"delimiter": ",", "content": ""})},
		{"oversized content", csvJSON(t, map[string]any{"delimiter": ",", "content": "company,role\n" + strings.Repeat("x", 1<<20)})},
		{"too many columns", csvJSON(t, map[string]any{"delimiter": ",", "content": strings.Join(make([]string, 51), ",") + "\nrow"})},
		{"missing content", csvJSON(t, map[string]any{"delimiter": ","})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, token := clerkHandler(t, "subject-a", "owner-a")
			res := requireAuth(t, handler, http.MethodPost, headersPath, token, tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestCSVHeadersRejectsUnknownFields(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter": ",",
		"content":   "company,role\nAcme,Engineer",
		"surprise":  true,
	})
	res := requireAuth(t, handler, http.MethodPost, headersPath, token, body)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
	}
}

// TestCSVHeadersAcceptsWorstCaseJSONEscaping proves the HTTP envelope admits
// a 1 MiB CSV whose content JSON-escapes to roughly 6 MiB. The parser still
// enforces the authoritative 1 MiB decoded limit.
func TestCSVHeadersAcceptsWorstCaseJSONEscaping(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	field := strings.Repeat("\x01", (1<<20)-15)
	content := "company,role\n\"" + field + "\""
	if len(content) > 1<<20 {
		t.Fatalf("fixture exceeds the parser limit: %d", len(content))
	}
	body := csvJSON(t, map[string]any{"delimiter": ",", "content": content})
	if len(body) <= 4<<20 {
		t.Fatalf("fixture does not exercise the old envelope bound: %d bytes", len(body))
	}
	res := requireAuth(t, handler, http.MethodPost, headersPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
}

func TestCSVPreviewRequiresAuth(t *testing.T) {
	handler, _, _ := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, "", body)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", res.Code)
	}
}

type previewRow struct {
	RawRowNumber  int               `json:"raw_row_number"`
	Application   map[string]string `json:"application"`
	Valid         bool              `json:"valid"`
	InvalidFields []string          `json:"invalid_fields"`
}

type previewResponse struct {
	Rows         []previewRow `json:"rows"`
	ValidCount   int          `json:"valid_count"`
	InvalidCount int          `json:"invalid_count"`
}

func TestCSVPreviewValidRows(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role,status\nAcme,Engineer,applied\nGlobex,Designer,saved",
		"field_mapping": map[string]int{"company": 0, "role": 1, "status": 2},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed previewResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(parsed.Rows))
	}
	if parsed.Rows[0].RawRowNumber != 2 || parsed.Rows[1].RawRowNumber != 3 {
		t.Fatalf("raw row numbers = %d,%d, want 2,3", parsed.Rows[0].RawRowNumber, parsed.Rows[1].RawRowNumber)
	}
	if !parsed.Rows[0].Valid || !parsed.Rows[1].Valid {
		t.Fatalf("all rows should be valid: %+v", parsed.Rows)
	}
	if parsed.ValidCount != 2 || parsed.InvalidCount != 0 {
		t.Fatalf("counts = %d valid / %d invalid, want 2/0", parsed.ValidCount, parsed.InvalidCount)
	}
	if parsed.Rows[0].Application["company"] != "Acme" || parsed.Rows[1].Application["company"] != "Globex" {
		t.Fatalf("unexpected mapped companies: %+v", parsed.Rows)
	}
}

func TestCSVPreviewIncludesInvalidRowsWithRawValues(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role,status\nAcme,Engineer,applied\n,NoRole,invalid-status\nGlobex,Designer,saved",
		"field_mapping": map[string]int{"company": 0, "role": 1, "status": 2},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed previewResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Rows) != 3 {
		t.Fatalf("rows = %d, want 3 (invalid rows must be included)", len(parsed.Rows))
	}
	invalid := parsed.Rows[1]
	if invalid.Valid {
		t.Fatalf("row with empty company and invalid status must be marked invalid")
	}
	if invalid.Application["status"] != "invalid-status" || invalid.Application["role"] != "NoRole" {
		t.Fatalf("invalid row values were not preserved: %+v", invalid.Application)
	}
	if got := strings.Join(invalid.InvalidFields, ","); got != "company,status" {
		t.Fatalf("invalid fields = %q, want company,status", got)
	}
	if len(parsed.Rows[0].InvalidFields) != 0 {
		t.Fatalf("valid row names fields: %v", parsed.Rows[0].InvalidFields)
	}
	if parsed.ValidCount != 2 || parsed.InvalidCount != 1 {
		t.Fatalf("counts = %d valid / %d invalid, want 2/1", parsed.ValidCount, parsed.InvalidCount)
	}
}

func TestCSVPreviewEmptyRowsAreEmptyArray(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\n",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"rows":[]`) {
		t.Fatalf("rows must be an empty array, not null: %s", res.Body.String())
	}
}

func TestCSVPreviewSkipsBlankLines(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer\n\nGlobex,Designer",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed previewResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Rows) != 2 || parsed.Rows[1].RawRowNumber != 4 {
		t.Fatalf("blank line not skipped correctly: %+v", parsed.Rows)
	}
}

func TestCSVPreviewAllDelimiters(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delimiter string
		content   string
	}{
		{"comma", ",", "company,role,status\nAcme,Engineer,saved"},
		{"semicolon", ";", "company;role;status\nAcme;Engineer;saved"},
		{"tab", "\t", "company\trole\tstatus\nAcme\tEngineer\tsaved"},
		{"pipe", "|", "company|role|status\nAcme|Engineer|saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, token := clerkHandler(t, "subject-a", "owner-a")
			body := csvJSON(t, map[string]any{
				"delimiter":     tc.delimiter,
				"content":       tc.content,
				"field_mapping": map[string]int{"company": 0, "role": 1, "status": 2},
			})
			res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
			}
			var parsed previewResponse
			if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
				t.Fatal(err)
			}
			if len(parsed.Rows) != 1 || !parsed.Rows[0].Valid {
				t.Fatalf("unexpected preview: %+v", parsed.Rows)
			}
		})
	}
}

func TestCSVParseErrorsNameTheLine(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer\nGlobex",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "line 3") {
		t.Fatalf("response = %d %q, want 400 naming line 3", res.Code, res.Body.String())
	}
}

func TestCSVPreviewRejectsBadRequests(t *testing.T) {
	content := "company,role,status\nAcme,Engineer,applied"
	for _, tc := range []struct {
		name      string
		delimiter string
		content   string
		mapping   map[string]int
	}{
		{"invalid delimiter", ":", content, map[string]int{"company": 0, "role": 1}},
		{"missing company mapping", ",", content, map[string]int{"role": 1, "status": 2}},
		{"missing role mapping", ",", content, map[string]int{"company": 0, "status": 2}},
		{"unknown target", ",", content, map[string]int{"company": 0, "role": 1, "bogus": 2}},
		{"duplicate index", ",", content, map[string]int{"company": 0, "role": 0}},
		{"negative index", ",", content, map[string]int{"company": -1, "role": 1}},
		{"out of range index", ",", content, map[string]int{"company": 0, "role": 99}},
		{"empty mapping", ",", content, map[string]int{}},
		{"empty content", ",", "", map[string]int{"company": 0, "role": 1}},
		{"malformed CSV", ",", "company,role\n\"Acme,Engineer", map[string]int{"company": 0, "role": 1}},
		{"oversized content", ",", "company,role\n" + strings.Repeat("x", 1<<20), map[string]int{"company": 0, "role": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, token := clerkHandler(t, "subject-a", "owner-a")
			body := csvJSON(t, map[string]any{
				"delimiter":     tc.delimiter,
				"content":       tc.content,
				"field_mapping": tc.mapping,
			})
			res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestCSVPreviewRejectsUnknownFields(t *testing.T) {
	handler, _, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer",
		"field_mapping": map[string]int{"company": 0, "role": 1},
		"surprise":      true,
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
	}
}

func TestCSVPreviewDoesNotPersist(t *testing.T) {
	handler, store, token := clerkHandler(t, "subject-a", "owner-a")
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	if store.create != "" || store.getUser != "" || store.eventsUser != "" {
		t.Fatalf("preview touched the store: %+v", store)
	}
}

// fakeCSVStore adds the CSV slice to the shared isolationStore fake so HTTP
// tests can observe the verified owner and the exact review snapshot sent to
// the store without a database.
type fakeCSVStore struct {
	*isolationStore
	matchOwner   string
	matchRows    []applications.CSVImportSelectedRow
	matches      [][]applications.CSVPossibleMatch
	matchErr     error
	confirmErr   error
	confirmCalls int
	confirmOwner string
	operationID  string
	review       applications.CSVImportReview
	outcome      applications.CSVImportOutcome
}

func (f *fakeCSVStore) CSVImportMatches(_ context.Context, userID string, rows []applications.CSVImportSelectedRow) ([][]applications.CSVPossibleMatch, error) {
	f.matchOwner = userID
	f.matchRows = rows
	return f.matches, f.matchErr
}

func (f *fakeCSVStore) ConfirmCSVImport(_ context.Context, userID, operationID string, review applications.CSVImportReview) (applications.CSVImportOutcome, error) {
	f.confirmCalls++
	f.confirmOwner = userID
	f.operationID = operationID
	f.review = review
	if f.confirmErr != nil {
		return applications.CSVImportOutcome{}, f.confirmErr
	}
	if f.outcome.IDs != nil {
		return f.outcome, nil
	}
	return applications.CSVImportOutcome{
		OperationID: operationID,
		IDs:         []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"},
	}, nil
}

func csvFakeHandler(t *testing.T, subject, owner string, csvStore *fakeCSVStore) (http.Handler, string, *fakeCSVStore) {
	t.Helper()
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": subject}, "kid-1")
	verifier := clerkVerifierForTest(t, now, key)
	if csvStore == nil {
		csvStore = &fakeCSVStore{isolationStore: &isolationStore{owner: owner}}
	}
	mapper := testMapper{bindings: map[string]string{subject: owner}}
	return New(Deps{Clerk: verifier, Identities: mapper, Applications: csvStore}), token, csvStore
}

func confirmBody(t *testing.T, opID, content, delimiter string, selected []int, acks []applications.CSVImportDecision, extra map[string]any) string {
	t.Helper()
	body := map[string]any{
		"operation_id":     opID,
		"content":          content,
		"delimiter":        delimiter,
		"field_mapping":    map[string]int{"company": 0, "role": 1, "status": 2},
		"selected_rows":    selected,
		"acknowledgements": acks,
	}
	for key, value := range extra {
		body[key] = value
	}
	return csvJSON(t, body)
}

type previewMatchRow struct {
	RawRowNumber    int                             `json:"raw_row_number"`
	PossibleMatches []applications.CSVPossibleMatch `json:"possible_matches"`
	MatchKey        string                          `json:"match_key"`
}

type previewMatchResponse struct {
	Rows []previewMatchRow `json:"rows"`
}

func TestCSVPreviewInvalidRowHasEmptyMatchArray(t *testing.T) {
	handler, token, _ := csvFakeHandler(t, "user_a", "owner-a", &fakeCSVStore{
		isolationStore: &isolationStore{owner: "owner-a"},
		matches:        [][]applications.CSVPossibleMatch{nil},
	})
	body := csvJSON(t, map[string]any{
		"delimiter": ",", "content": "company,role,status\n,Engineer,applied",
		"field_mapping": map[string]int{"company": 0, "role": 1, "status": 2},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	var parsed previewMatchResponse
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &parsed) != nil || len(parsed.Rows) != 1 || parsed.Rows[0].PossibleMatches == nil {
		t.Fatalf("invalid row must have an empty matches array: status %d body %s", res.Code, res.Body.String())
	}
}

// clerkVerifierForTest is a thin wrapper so the CSV tests share the same
// static RS256 verifier setup as the other HTTP tests.
func clerkVerifierForTest(t *testing.T, now time.Time, key *rsa.PrivateKey) *clerk.Verifier {
	t.Helper()
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"kid-1": &key.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	return verifier
}

func TestCSVPreviewIncludesOwnerScopedMatches(t *testing.T) {
	handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", &fakeCSVStore{
		isolationStore: &isolationStore{owner: "owner-a"},
		matches: [][]applications.CSVPossibleMatch{
			{{ID: "00000000-0000-0000-0000-000000000009", Label: "Acme — Engineer"}},
			{{ID: "row:2", Label: "Row 2 in this file: Acme — Engineer"}},
		},
	})
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role,status\nAcme,Engineer,applied\nAcme,Engineer,saved",
		"field_mapping": map[string]int{"company": 0, "role": 1, "status": 2},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed previewMatchResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Rows) != 2 || len(parsed.Rows[0].PossibleMatches) != 1 || len(parsed.Rows[1].PossibleMatches) != 1 {
		t.Fatalf("preview matches = %+v", parsed.Rows)
	}
	if parsed.Rows[0].PossibleMatches[0].ID != "00000000-0000-0000-0000-000000000009" {
		t.Fatalf("existing match id = %q", parsed.Rows[0].PossibleMatches[0].ID)
	}
	wantFirst := applications.CSVMatchKey(parsed.Rows[0].PossibleMatches)
	wantSecond := applications.CSVMatchKey(parsed.Rows[1].PossibleMatches)
	if parsed.Rows[0].MatchKey != wantFirst || parsed.Rows[1].MatchKey != wantSecond {
		t.Fatalf("match keys = %q, %q, want %q, %q", parsed.Rows[0].MatchKey, parsed.Rows[1].MatchKey, wantFirst, wantSecond)
	}
	if len(parsed.Rows[0].MatchKey) != 64 || len(parsed.Rows[1].MatchKey) != 64 {
		t.Fatalf("preview match keys must be bounded digests: %q, %q", parsed.Rows[0].MatchKey, parsed.Rows[1].MatchKey)
	}
	if fake.matchOwner != "owner-a" || len(fake.matchRows) != 2 {
		t.Fatalf("match lookup owner = %q rows = %d", fake.matchOwner, len(fake.matchRows))
	}
	if fake.matchRows[0].Application.Company != "Acme" {
		t.Fatalf("match lookup did not use normalized rows: %+v", fake.matchRows[0])
	}
}

func TestCSVPreviewMatchFailureReturns503(t *testing.T) {
	handler, token, _ := csvFakeHandler(t, "user_clerk_a", "owner-a", &fakeCSVStore{
		isolationStore: &isolationStore{owner: "owner-a"},
		matchErr:       errors.New("database down"),
	})
	body := csvJSON(t, map[string]any{
		"delimiter":     ",",
		"content":       "company,role\nAcme,Engineer",
		"field_mapping": map[string]int{"company": 0, "role": 1},
	})
	res := requireAuth(t, handler, http.MethodPost, previewPath, token, body)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", res.Code, res.Body.String())
	}
}

func TestCSVConfirmRequiresAuth(t *testing.T) {
	handler, _, _ := csvFakeHandler(t, "user_clerk_a", "owner-a", nil)
	res := requireAuth(t, handler, http.MethodPost, confirmPath, "", confirmBody(
		t, "00000000-0000-0000-0000-000000000001", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
	))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", res.Code)
	}
}

func TestCSVConfirmPassesExactReviewAndVerifiedOwner(t *testing.T) {
	handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", nil)
	const opID = "00000000-0000-0000-0000-000000000001"
	ackKey := applications.CSVMatchKey([]applications.CSVPossibleMatch{{ID: "match-1"}})
	acks := []applications.CSVImportDecision{{RowNumber: 2, Decision: applications.CSVDecisionKeep, MatchKey: ackKey}}
	body := confirmBody(t, opID, "company,role,status\nAcme,Engineer,applied\nGlobex,Designer,saved", ",", []int{2}, acks, nil)
	res := requireAuth(t, handler, http.MethodPost, confirmPath, token, body)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed csvConfirmResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.OperationID != opID || parsed.CreatedRows != 2 || parsed.SkippedRows != 0 || parsed.Replayed {
		t.Fatalf("confirm response = %+v", parsed)
	}
	if parsed.RetryWindowSeconds != int(applications.CSVImportRetentionWindow/time.Second) {
		t.Fatalf("retry window = %d", parsed.RetryWindowSeconds)
	}
	if fake.confirmCalls != 1 || fake.confirmOwner != "owner-a" || fake.operationID != opID {
		t.Fatalf("store call = %d, owner = %q, op = %q", fake.confirmCalls, fake.confirmOwner, fake.operationID)
	}
	if len(fake.review.Rows) != 2 || len(fake.review.Selected) != 1 || fake.review.Selected[0] != 2 || len(fake.review.Decisions) != 1 {
		t.Fatalf("review forwarded = %+v", fake.review)
	}
	if fake.review.Decisions[0].MatchKey != ackKey {
		t.Fatalf("decision forwarded = %+v", fake.review.Decisions[0])
	}
}

func TestCSVConfirmAcceptsBoundedMatchKey(t *testing.T) {
	handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", nil)
	key := applications.CSVMatchKey([]applications.CSVPossibleMatch{{ID: "first"}, {ID: "second"}})
	if len(key) != 64 {
		t.Fatalf("match key is not a bounded digest: %q", key)
	}
	res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
		t, "00000000-0000-0000-0000-000000000007", "company,role,status\nAcme,Engineer,applied", ",", []int{2},
		[]applications.CSVImportDecision{{RowNumber: 2, Decision: applications.CSVDecisionKeep, MatchKey: key}}, nil,
	))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	if fake.review.Decisions[0].MatchKey != key {
		t.Fatalf("bounded key was altered: %q", fake.review.Decisions[0].MatchKey)
	}
}

func TestCSVConfirmRejectsMalformedMatchKey(t *testing.T) {
	valid := applications.CSVMatchKey([]applications.CSVPossibleMatch{{ID: "match-1"}})
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"legacy NUL joined", "first\u0000second"},
		{"short", "match-key"},
		{"uppercase hex", strings.ToUpper(valid)},
		{"oversized", valid + "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", nil)
			res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
				t, "00000000-0000-0000-0000-000000000008", "company,role,status\nAcme,Engineer,applied", ",", []int{2},
				[]applications.CSVImportDecision{{RowNumber: 2, Decision: applications.CSVDecisionKeep, MatchKey: tc.key}}, nil,
			))
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
			}
			if fake.confirmCalls != 0 {
				t.Fatal("malformed match key reached the store")
			}
		})
	}
}

func TestCSVConfirmReturnsDistinctJSONConflictErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"stale review", applications.ErrCSVImportStaleReview, "stale_review"},
		{"operation conflict", applications.ErrCSVImportConflict, "operation_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", &fakeCSVStore{
				isolationStore: &isolationStore{owner: "owner-a"},
				confirmErr:     tc.err,
			})
			res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
				t, "00000000-0000-0000-0000-000000000009", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
			))
			if res.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", res.Code, res.Body.String())
			}
			if got := res.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("content type = %q, want application/json", got)
			}
			var body struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v (%s)", err, res.Body.String())
			}
			if body.Code != tc.code {
				t.Fatalf("error code = %q, want %q", body.Code, tc.code)
			}
			if body.Message == "" {
				t.Fatal("error message is empty")
			}
			if fake.confirmCalls != 1 {
				t.Fatalf("confirm calls = %d, want 1", fake.confirmCalls)
			}
		})
	}
}

func TestCSVConfirmLostResponseReplays(t *testing.T) {
	handler, token, _ := csvFakeHandler(t, "user_clerk_a", "owner-a", &fakeCSVStore{
		isolationStore: &isolationStore{owner: "owner-a"},
		outcome: applications.CSVImportOutcome{
			OperationID: "00000000-0000-0000-0000-000000000002",
			IDs:         []string{"00000000-0000-0000-0000-000000000003"},
			Replayed:    true,
		},
	})
	res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
		t, "00000000-0000-0000-0000-000000000002", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
	))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body.String())
	}
	var parsed csvConfirmResponse
	if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.Replayed || parsed.CreatedRows != 1 || parsed.IDs[0] != "00000000-0000-0000-0000-000000000003" {
		t.Fatalf("replay response = %+v", parsed)
	}
}

func TestCSVConfirmMapsStoreErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"stale review", applications.ErrCSVImportStaleReview, http.StatusConflict},
		{"conflicting operation", applications.ErrCSVImportConflict, http.StatusConflict},
		{"missing decision", applications.ErrCSVImportInvalid, http.StatusBadRequest},
		{"invalid operation id", applications.ErrCSVImportInvalidOperation, http.StatusBadRequest},
		{"store failure", errors.New("database down"), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, token, _ := csvFakeHandler(t, "user_clerk_a", "owner-a", &fakeCSVStore{
				isolationStore: &isolationStore{owner: "owner-a"},
				confirmErr:     tc.err,
			})
			res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
				t, "00000000-0000-0000-0000-000000000004", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
			))
			if res.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.want, res.Body.String())
			}
		})
	}
}

func TestCSVConfirmRejectsBadRequests(t *testing.T) {
	content := "company,role,status\nAcme,Engineer,applied"
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"invalid operation id", confirmBody(t, "not-a-uuid", content, ",", []int{2}, nil, nil), http.StatusBadRequest},
		{"empty selection", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", nil, nil, nil), http.StatusBadRequest},
		{"unknown selected row", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", []int{9}, nil, nil), http.StatusBadRequest},
		{"invalid selected row", confirmBody(t, "00000000-0000-0000-0000-000000000001", "company,role,status\n,Engineer,applied", ",", []int{2}, nil, nil), http.StatusBadRequest},
		{"duplicate selection", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", []int{2, 2}, nil, nil), http.StatusBadRequest},
		{"bad decision", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", []int{2}, []applications.CSVImportDecision{{RowNumber: 2, Decision: "merge", MatchKey: ""}}, nil), http.StatusBadRequest},
		{"decision for unknown row", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", []int{2}, []applications.CSVImportDecision{{RowNumber: 9, Decision: "keep", MatchKey: ""}}, nil), http.StatusBadRequest},
		{"unknown owner field", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ",", []int{2}, nil, map[string]any{"user_id": "other-owner"}), http.StatusBadRequest},
		{"bad delimiter", confirmBody(t, "00000000-0000-0000-0000-000000000001", content, ":", []int{2}, nil, nil), http.StatusBadRequest},
		{"bad mapping", csvJSON(t, map[string]any{
			"operation_id": "00000000-0000-0000-0000-000000000001", "delimiter": ",", "content": content,
			"field_mapping": map[string]int{"company": 0, "role": 0}, "selected_rows": []int{2},
		}), http.StatusBadRequest},
		{"malformed CSV", confirmBody(t, "00000000-0000-0000-0000-000000000001", "company,role\n\"Acme,Engineer", ",", []int{2}, nil, nil), http.StatusBadRequest},
		{"oversized CSV", confirmBody(t, "00000000-0000-0000-0000-000000000001", "company,role,status\nAcme,Engineer,applied\n"+strings.Repeat("x", 1<<20), ",", []int{2}, nil, nil), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, token, fake := csvFakeHandler(t, "user_clerk_a", "owner-a", nil)
			res := requireAuth(t, handler, http.MethodPost, confirmPath, token, tc.body)
			if res.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.want, res.Body.String())
			}
			if fake.confirmCalls != 0 {
				t.Fatal("invalid confirmation reached the store")
			}
		})
	}
}

func TestCSVConfirmUsesVerifiedOwnerNotRequestBody(t *testing.T) {
	now := time.Now()
	token, key := signTestRS256(t, now, map[string]any{"sub": "user_clerk_b"}, "kid-1")
	verifier := clerk.NewStaticVerifier("https://clerk.example.com", map[string]*rsa.PublicKey{"kid-1": &key.PublicKey})
	verifier.SetNow(func() time.Time { return now })
	fake := &fakeCSVStore{isolationStore: &isolationStore{owner: "owner-b"}}
	mapper := testMapper{bindings: map[string]string{"user_clerk_b": "owner-b"}}
	handler := New(Deps{Clerk: verifier, Identities: mapper, Applications: fake})
	res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
		t, "00000000-0000-0000-0000-000000000005", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
	))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", res.Code, res.Body.String())
	}
	if fake.confirmOwner != "owner-b" {
		t.Fatalf("confirm owner = %q, want verified owner owner-b", fake.confirmOwner)
	}
}

func TestCSVConfirmRequiresCSVStore(t *testing.T) {
	handler, _, token := clerkHandler(t, "user_clerk_a", "owner-a")
	res := requireAuth(t, handler, http.MethodPost, confirmPath, token, confirmBody(
		t, "00000000-0000-0000-0000-000000000006", "company,role,status\nAcme,Engineer,applied", ",", []int{2}, nil, nil,
	))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", res.Code, res.Body.String())
	}
}
