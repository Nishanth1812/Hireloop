package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"hireloop/api/internal/applications"
)

// The decoded CSV is bounded to 1 MiB by the applications parser. JSON
// escaping can expand that payload, so the HTTP envelope gets a little headroom
// before the parser applies the authoritative limit.
const csvPreviewBodyLimit = 4 << 20

// csvHeadersRequest is step one of the preview flow: the UI supplies the raw
// file and an explicit delimiter to learn the column headers before choosing a
// mapping. Header names are never guessed or aliased.
type csvHeadersRequest struct {
	Delimiter string `json:"delimiter"`
	Content   string `json:"content"`
}

type csvHeadersResponse struct {
	Headers []string `json:"headers"`
}

// csvPreviewRequest is step two: the UI supplies the same file plus the
// explicit zero-based column indexes it chose in step one.
type csvPreviewRequest struct {
	Delimiter    string         `json:"delimiter"`
	Content      string         `json:"content"`
	FieldMapping map[string]int `json:"field_mapping"`
}

// csvPreviewRow keeps the physical row number and the parsed application
// values even when they are invalid, so the UI can show them for review.
type csvPreviewRow struct {
	RawRowNumber int                `json:"raw_row_number"`
	Application  applications.Input `json:"application"`
	Valid        bool               `json:"valid"`
}

type csvPreviewResponse struct {
	Rows         []csvPreviewRow `json:"rows"`
	ValidCount   int             `json:"valid_count"`
	InvalidCount int             `json:"invalid_count"`
}

func decodeCSVPreviewRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, csvPreviewBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid CSV preview request", http.StatusBadRequest)
		return false
	}
	return true
}

// csvDelimiter accepts only the four delimiters the parser supports. The
// two-character `\t` spelling is also accepted because JavaScript callers
// often send a literal backslash-t instead of a tab character.
func csvDelimiter(value string) (rune, bool) {
	switch value {
	case ",":
		return ',', true
	case ";":
		return ';', true
	case "\t", `\t`:
		return '\t', true
	case "|":
		return '|', true
	default:
		return 0, false
	}
}

func writeCSVHeaders(w http.ResponseWriter, r *http.Request) {
	var req csvHeadersRequest
	if !decodeCSVPreviewRequest(w, r, &req) {
		return
	}
	delimiter, ok := csvDelimiter(req.Delimiter)
	if !ok {
		http.Error(w, "invalid delimiter", http.StatusBadRequest)
		return
	}
	headers, err := applications.ParseCSVHeaders(strings.NewReader(req.Content), delimiter)
	if err != nil {
		// Parser errors describe the submitted data; never log the data itself.
		http.Error(w, "invalid CSV", http.StatusBadRequest)
		return
	}
	if headers == nil {
		headers = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(csvHeadersResponse{Headers: headers})
}

func writeCSVPreview(w http.ResponseWriter, r *http.Request) {
	var req csvPreviewRequest
	if !decodeCSVPreviewRequest(w, r, &req) {
		return
	}
	delimiter, ok := csvDelimiter(req.Delimiter)
	if !ok {
		http.Error(w, "invalid delimiter", http.StatusBadRequest)
		return
	}
	result, err := applications.ParseCSVImport(strings.NewReader(req.Content), applications.CSVImportOptions{
		Delimiter:    delimiter,
		FieldMapping: req.FieldMapping,
	})
	if err != nil {
		http.Error(w, "invalid CSV", http.StatusBadRequest)
		return
	}

	rows := make([]csvPreviewRow, 0, len(result.Rows))
	validCount := 0
	for _, parsed := range result.Rows {
		// Validate a copy so the preview keeps the exact parsed values while
		// still using the authoritative application validation rules.
		candidate := parsed.Application
		valid := candidate.Valid()
		if valid {
			validCount++
		}
		rows = append(rows, csvPreviewRow{
			RawRowNumber: parsed.RawRowNumber,
			Application:  parsed.Application,
			Valid:        valid,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(csvPreviewResponse{
		Rows:         rows,
		ValidCount:   validCount,
		InvalidCount: len(rows) - validCount,
	})
}
