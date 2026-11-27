package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	headersPath = "/api/applications/csv/headers"
	previewPath = "/api/applications/csv/preview"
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
	RawRowNumber int               `json:"raw_row_number"`
	Application  map[string]string `json:"application"`
	Valid        bool              `json:"valid"`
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
