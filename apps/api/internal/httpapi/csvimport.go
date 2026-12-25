package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"hireloop/api/internal/applications"
)

// The decoded CSV is bounded to 1 MiB by the applications parser. Worst-case
// JSON escaping expands each byte to a six-byte \u00XX escape, so the envelope
// must admit roughly 6 MiB of content plus the bounded review arrays before
// the parser applies its authoritative 1 MiB limit. 8 MiB leaves reasonable
// headroom without allowing unbounded allocation.
const csvJSONBodyLimit = 8 << 20

// csvJSONError is the machine-readable error envelope returned for CSV
// conflicts. The status alone cannot distinguish a stale review from an
// operation-ID conflict: both are 409 but need different client behavior.
type csvJSONError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	csvErrorCodeStaleReview       = "stale_review"
	csvErrorCodeOperationConflict = "operation_conflict"
)

func writeCSVJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(csvJSONError{Code: code, Message: message})
}

// csvImportStore is the CSV-specific slice of applications.PostgresStore. It
// is resolved from the handler's Store by type assertion: read-only previews
// remain available with the older in-memory test stores, while confirmation
// requires a real store.
type csvImportStore interface {
	CSVImportMatches(context.Context, string, []applications.CSVImportSelectedRow) ([][]applications.CSVPossibleMatch, error)
	ConfirmCSVImport(context.Context, string, string, applications.CSVImportReview) (applications.CSVImportOutcome, error)
}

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
	RawRowNumber    int                             `json:"raw_row_number"`
	Application     applications.Input              `json:"application"`
	Valid           bool                            `json:"valid"`
	InvalidFields   []string                        `json:"invalid_fields,omitempty"`
	PossibleMatches []applications.CSVPossibleMatch `json:"possible_matches"`
	MatchKey        string                          `json:"match_key"`
}

type csvPreviewResponse struct {
	Rows         []csvPreviewRow `json:"rows"`
	ValidCount   int             `json:"valid_count"`
	InvalidCount int             `json:"invalid_count"`
}

// csvConfirmRequest carries the complete review snapshot back to the server.
// The content is re-parsed under the same bounds and mapping as preview, so
// in-file matches are recomputed from the file rather than trusted from the
// client. The owner is always the verified session subject.
type csvConfirmRequest struct {
	OperationID      string                           `json:"operation_id"`
	Delimiter        string                           `json:"delimiter"`
	Content          string                           `json:"content"`
	FieldMapping     map[string]int                   `json:"field_mapping"`
	SelectedRows     []int                            `json:"selected_rows"`
	Acknowledgements []applications.CSVImportDecision `json:"acknowledgements"`
}

type csvConfirmResponse struct {
	OperationID        string   `json:"operation_id"`
	CreatedRows        int      `json:"created_rows"`
	SkippedRows        int      `json:"skipped_rows"`
	Replayed           bool     `json:"replayed"`
	IDs                []string `json:"ids"`
	RetryWindowSeconds int      `json:"retry_window_seconds"`
}

func decodeCSVRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, csvJSONBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid CSV request", http.StatusBadRequest)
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
	if !decodeCSVRequest(w, r, &req) {
		return
	}
	delimiter, ok := csvDelimiter(req.Delimiter)
	if !ok {
		http.Error(w, "invalid delimiter", http.StatusBadRequest)
		return
	}
	headers, err := applications.ParseCSVHeaders(strings.NewReader(req.Content), delimiter)
	if err != nil {
		// Parser errors name a line of the caller's own file. They go back to the
		// caller and are never logged.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if headers == nil {
		headers = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(csvHeadersResponse{Headers: headers})
}

func writeCSVPreview(w http.ResponseWriter, r *http.Request, csvStore csvImportStore, owner string) {
	var req csvPreviewRequest
	if !decodeCSVRequest(w, r, &req) {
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
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Possible matches are computed from normalized values, while the preview
	// still returns the exact parsed values so invalid rows stay reviewable.
	matchRows := make([]applications.CSVImportSelectedRow, 0, len(result.Rows))
	for _, parsed := range result.Rows {
		normalized := parsed.Application
		_ = normalized.Valid()
		matchRows = append(matchRows, applications.CSVImportSelectedRow{
			RowNumber:   parsed.RawRowNumber,
			Application: normalized,
		})
	}
	var matches [][]applications.CSVPossibleMatch
	if csvStore != nil {
		matches, err = csvStore.CSVImportMatches(r.Context(), owner, matchRows)
		if err != nil {
			http.Error(w, "CSV matches unavailable", http.StatusServiceUnavailable)
			return
		}
	}

	rows := make([]csvPreviewRow, 0, len(result.Rows))
	validCount := 0
	for i, parsed := range result.Rows {
		// Validate a copy so the preview keeps the exact parsed values while
		// still using the authoritative application validation rules.
		candidate := parsed.Application
		invalid := candidate.InvalidFields()
		valid := len(invalid) == 0
		if valid {
			validCount++
		}
		row := csvPreviewRow{
			RawRowNumber:    parsed.RawRowNumber,
			Application:     parsed.Application,
			Valid:           valid,
			InvalidFields:   invalid,
			PossibleMatches: []applications.CSVPossibleMatch{},
		}
		if i < len(matches) && matches[i] != nil {
			row.PossibleMatches = matches[i]
			row.MatchKey = applications.CSVMatchKey(matches[i])
		}
		rows = append(rows, row)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(csvPreviewResponse{
		Rows:         rows,
		ValidCount:   validCount,
		InvalidCount: len(rows) - validCount,
	})
}

func writeCSVConfirm(w http.ResponseWriter, r *http.Request, csvStore csvImportStore, owner string) {
	if csvStore == nil {
		http.Error(w, "CSV confirmation unavailable", http.StatusServiceUnavailable)
		return
	}
	var req csvConfirmRequest
	if !decodeCSVRequest(w, r, &req) {
		return
	}
	if !applications.ValidID(strings.TrimSpace(req.OperationID)) {
		http.Error(w, "invalid operation ID", http.StatusBadRequest)
		return
	}
	delimiter, ok := csvDelimiter(req.Delimiter)
	if !ok {
		http.Error(w, "invalid delimiter", http.StatusBadRequest)
		return
	}
	if len(req.SelectedRows) == 0 || len(req.SelectedRows) > applications.CSVImportMaxRows ||
		len(req.Acknowledgements) > applications.CSVImportMaxRows {
		http.Error(w, "invalid CSV selection", http.StatusBadRequest)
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

	rows := make([]applications.CSVImportSelectedRow, 0, len(result.Rows))
	byNumber := make(map[int]applications.Input, len(result.Rows))
	for _, parsed := range result.Rows {
		candidate := parsed.Application
		_ = candidate.Valid()
		rows = append(rows, applications.CSVImportSelectedRow{RowNumber: parsed.RawRowNumber, Application: candidate})
		byNumber[parsed.RawRowNumber] = candidate
	}

	review := applications.CSVImportReview{
		Rows:      rows,
		Selected:  req.SelectedRows,
		Decisions: req.Acknowledgements,
	}
	selectedNumbers := make(map[int]bool, len(review.Selected))
	for _, rowNumber := range review.Selected {
		if selectedNumbers[rowNumber] {
			http.Error(w, "duplicate selected row", http.StatusBadRequest)
			return
		}
		selectedNumbers[rowNumber] = true
		in, exists := byNumber[rowNumber]
		if !exists || !in.Valid() {
			http.Error(w, "invalid selected row", http.StatusBadRequest)
			return
		}
	}
	seenDecisions := make(map[int]bool, len(review.Decisions))
	for _, decision := range review.Decisions {
		if _, exists := byNumber[decision.RowNumber]; !exists || seenDecisions[decision.RowNumber] {
			http.Error(w, "invalid acknowledgement", http.StatusBadRequest)
			return
		}
		if decision.Decision != applications.CSVDecisionKeep && decision.Decision != applications.CSVDecisionSkip {
			http.Error(w, "invalid acknowledgement", http.StatusBadRequest)
			return
		}
		if !applications.ValidCSVMatchKey(decision.MatchKey) {
			http.Error(w, "invalid acknowledgement", http.StatusBadRequest)
			return
		}
		seenDecisions[decision.RowNumber] = true
	}

	outcome, err := csvStore.ConfirmCSVImport(r.Context(), owner, strings.TrimSpace(req.OperationID), review)
	if err != nil {
		switch {
		case errors.Is(err, applications.ErrCSVImportStaleReview):
			writeCSVJSONError(w, http.StatusConflict, csvErrorCodeStaleReview,
				"Possible matches changed since review. Preview the file again before importing.")
		case errors.Is(err, applications.ErrCSVImportConflict):
			writeCSVJSONError(w, http.StatusConflict, csvErrorCodeOperationConflict,
				"The operation ID was already used with different data. Retry only with the original payload, or preview again with a new operation ID.")
		case errors.Is(err, applications.ErrCSVImportInvalid), errors.Is(err, applications.ErrCSVImportInvalidOperation):
			http.Error(w, "invalid CSV confirmation", http.StatusBadRequest)
		default:
			http.Error(w, "CSV confirmation unavailable", http.StatusServiceUnavailable)
		}
		return
	}

	ids := outcome.IDs
	if ids == nil {
		ids = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(csvConfirmResponse{
		OperationID:        outcome.OperationID,
		CreatedRows:        len(outcome.IDs),
		SkippedRows:        len(rows) - len(outcome.IDs),
		Replayed:           outcome.Replayed,
		IDs:                ids,
		RetryWindowSeconds: int(applications.CSVImportRetentionWindow / time.Second),
	})
}
