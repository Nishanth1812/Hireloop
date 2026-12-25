package applications

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// CSVImportOptions configures CSV parsing behavior.
type CSVImportOptions struct {
	// Delimiter is the field separator: ',', ';', '\t', or '|'.
	Delimiter rune
	// FieldMapping maps an application target field name to a zero-based CSV
	// column index. It is provided by the caller; no header aliases are inferred.
	// "company" and "role" are required.
	FieldMapping map[string]int
}

// CSVImportResult contains the parsed rows with preserved raw row numbers.
type CSVImportResult struct {
	Rows []CSVImportRow `json:"rows"`
}

// CSVImportRow represents one parsed data row with its original CSV row number.
type CSVImportRow struct {
	// RawRowNumber is the 1-based physical line number in the original CSV
	// (including the header and any blank lines or multiline quoted fields).
	RawRowNumber int `json:"raw_row_number"`
	// Application is the mapped application input, with invalid values preserved
	// so the caller can preview the row before validating it.
	Application Input `json:"application"`
}

// allowedTargets are the application fields a caller may map a column onto.
var allowedTargets = map[string]bool{
	"company":           true,
	"role":              true,
	"status":            true,
	"source":            true,
	"address":           true,
	"url":               true,
	"channel":           true,
	"job_id":            true,
	"applied_on":        true,
	"application_email": true,
	"notes":             true,
}

// requiredTargets are the mappings that must be supplied by the caller.
var requiredTargets = []string{"company", "role"}

// validDelimiters are the allowed delimiter characters.
var validDelimiters = map[rune]bool{
	',':  true,
	';':  true,
	'\t': true,
	'|':  true,
}

// Limits for CSV imports.
const (
	maxCSVSize = 1 << 20 // 1 MiB
	// CSVImportMaxRows is the shared bound for parsed rows, selected rows and
	// reviewer decisions. The HTTP layer uses it to reject oversized requests
	// before they reach the parser or the store.
	CSVImportMaxRows = 500
	maxDataRows      = CSVImportMaxRows
	maxColumns       = 50
)

// ParseCSVHeaders reads a bounded CSV payload and returns only its header row.
// It shares the delimiter, size, encoding and column limits with
// ParseCSVImport, so a preview UI can read headers before choosing a field
// mapping and then preview that mapping under the same rules. Nothing is
// persisted and no row contents are logged.
func ParseCSVHeaders(r io.Reader, delimiter rune) ([]string, error) {
	if !validDelimiters[delimiter] {
		return nil, errors.New("invalid delimiter: must be comma, semicolon, tab, or pipe")
	}
	_, header, err := readCSVHeader(r, delimiter)
	if err != nil {
		return nil, err
	}
	return header, nil
}

// readCSVHeader applies the shared bounds to the payload and returns a reader
// positioned just after its header row. Callers validate the delimiter first.
func readCSVHeader(r io.Reader, delimiter rune) (*csv.Reader, []string, error) {
	// Bound the read so an oversized payload cannot allocate without limit.
	data, err := io.ReadAll(io.LimitReader(r, maxCSVSize+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read CSV: %w", err)
	}
	if len(data) > maxCSVSize {
		return nil, nil, errors.New("CSV size exceeds 1 MiB limit")
	}
	if !utf8.Valid(data) {
		return nil, nil, errors.New("invalid UTF-8 encoding")
	}
	data = trimBOM(data)

	reader := csv.NewReader(strings.NewReader(string(data)))
	reader.Comma = delimiter
	reader.FieldsPerRecord = -1 // widths are checked explicitly for a clear error
	reader.LazyQuotes = false
	reader.TrimLeadingSpace = false

	header, err := reader.Read()
	if err == io.EOF {
		return nil, nil, errors.New("empty CSV: no header row")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("malformed CSV header: %w", err)
	}
	if len(header) > maxColumns {
		return nil, nil, errors.New("too many columns: maximum 50")
	}
	return reader, header, nil
}

// ParseCSVImport parses a CSV import according to the configured options.
// Column-to-field mapping is supplied explicitly by the caller in
// opts.FieldMapping; header names are never guessed or aliased. The returned
// rows keep their physical line number and their raw (unvalidated) values.
func ParseCSVImport(r io.Reader, opts CSVImportOptions) (CSVImportResult, error) {
	if !validDelimiters[opts.Delimiter] {
		return CSVImportResult{}, errors.New("invalid delimiter: must be comma, semicolon, tab, or pipe")
	}
	if err := validateFieldMapping(opts.FieldMapping); err != nil {
		return CSVImportResult{}, err
	}

	reader, header, err := readCSVHeader(r, opts.Delimiter)
	if err != nil {
		return CSVImportResult{}, err
	}
	for target, idx := range opts.FieldMapping {
		if idx >= len(header) {
			return CSVImportResult{}, fmt.Errorf("column index %d for %s is out of range (header has %d columns)", idx, target, len(header))
		}
	}

	var rows []CSVImportRow
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return CSVImportResult{}, fmt.Errorf("malformed CSV: %w", err)
		}
		if len(record) != len(header) {
			line, _ := reader.FieldPos(0)
			return CSVImportResult{}, fmt.Errorf("inconsistent column count on line %d: %d columns, header has %d", line, len(record), len(header))
		}
		if isEmptyRecord(record) {
			continue
		}
		if len(rows) >= maxDataRows {
			return CSVImportResult{}, errors.New("too many data rows: maximum 500")
		}

		line, _ := reader.FieldPos(0)
		rows = append(rows, CSVImportRow{
			RawRowNumber: line,
			Application:  mapRecordToInput(record, opts.FieldMapping),
		})
	}

	return CSVImportResult{Rows: rows}, nil
}

// validateFieldMapping checks the caller-supplied mapping without reading any
// input: targets must be known, indices non-negative and not reused, and the
// required targets must be present.
func validateFieldMapping(mapping map[string]int) error {
	if len(mapping) == 0 {
		return errors.New("field mapping is required")
	}
	used := make(map[int]string, len(mapping))
	for target, idx := range mapping {
		if !allowedTargets[target] {
			return fmt.Errorf("unknown field mapping target: %s", target)
		}
		if idx < 0 {
			return fmt.Errorf("column index out of range for %s: %d", target, idx)
		}
		if previous, ok := used[idx]; ok {
			return fmt.Errorf("duplicate column index %d used for %s and %s", idx, previous, target)
		}
		used[idx] = target
	}
	for _, target := range requiredTargets {
		if _, ok := mapping[target]; !ok {
			return fmt.Errorf("missing required field mapping: %s", target)
		}
	}
	return nil
}

// trimBOM removes a UTF-8 byte order mark if present.
func trimBOM(data []byte) []byte {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return data[3:]
	}
	return data
}

// mapRecordToInput maps a CSV record to an Input using the supplied column
// indices. Values are trimmed but otherwise preserved verbatim so invalid
// values remain available for preview.
func mapRecordToInput(record []string, mapping map[string]int) Input {
	var input Input
	getField := func(field string) string {
		if idx, ok := mapping[field]; ok && idx < len(record) {
			return strings.TrimSpace(record[idx])
		}
		return ""
	}

	input.Company = getField("company")
	input.Role = getField("role")
	input.Status = getField("status")
	input.Source = getField("source")
	input.Address = getField("address")
	input.URL = getField("url")
	input.Channel = getField("channel")
	input.JobID = getField("job_id")
	input.AppliedOn = getField("applied_on")
	input.ApplicationEmail = getField("application_email")
	input.Notes = getField("notes")
	return input
}

// isEmptyRecord reports whether every field in the record is empty or whitespace.
func isEmptyRecord(record []string) bool {
	for _, field := range record {
		if strings.TrimSpace(field) != "" {
			return false
		}
	}
	return true
}
