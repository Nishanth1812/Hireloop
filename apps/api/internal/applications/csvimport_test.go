package applications

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCSVImportParseValidWithExplicitMapping(t *testing.T) {
	csv := `company,role,status,source,address,url,channel,job_id,applied_on,notes
Acme Corp,Software Engineer,applied,Referral,hr@acme.com,https://acme.com/jobs/1,campus,REQ-001,2026-01-15,Great opportunity
Globex Inc,Product Designer,saved,LinkedIn,,https://globex.com/careers/42,off-campus,,2026-01-10,`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company":    0,
			"role":       1,
			"status":     2,
			"source":     3,
			"address":    4,
			"url":        5,
			"channel":    6,
			"job_id":     7,
			"applied_on": 8,
			"notes":      9,
		},
	}

	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}

	// Row 1
	row1 := result.Rows[0]
	if row1.RawRowNumber != 2 {
		t.Errorf("row 1: expected raw row number 2, got %d", row1.RawRowNumber)
	}
	expected1 := Input{
		Company:   "Acme Corp",
		Role:      "Software Engineer",
		Status:    "applied",
		Source:    "Referral",
		Address:   "hr@acme.com",
		URL:       "https://acme.com/jobs/1",
		Channel:   "campus",
		JobID:     "REQ-001",
		AppliedOn: "2026-01-15",
		Notes:     "Great opportunity",
	}
	if !inputsEqual(row1.Application, expected1) {
		t.Errorf("row 1 mismatch: got %+v, want %+v", row1.Application, expected1)
	}

	// Row 2
	row2 := result.Rows[1]
	if row2.RawRowNumber != 3 {
		t.Errorf("row 2: expected raw row number 3, got %d", row2.RawRowNumber)
	}
	expected2 := Input{
		Company:   "Globex Inc",
		Role:      "Product Designer",
		Status:    "saved",
		Source:    "LinkedIn",
		Address:   "",
		URL:       "https://globex.com/careers/42",
		Channel:   "off-campus",
		JobID:     "",
		AppliedOn: "2026-01-10",
		Notes:     "",
	}
	if !inputsEqual(row2.Application, expected2) {
		t.Errorf("row 2 mismatch: got %+v, want %+v", row2.Application, expected2)
	}
}

func TestCSVImportRequiresCompanyAndRoleInMapping(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied`

	// Missing company
	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"role":   1,
			"status": 2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for missing company in mapping")
	}
	if !strings.Contains(err.Error(), "company") {
		t.Errorf("error should mention company: %v", err)
	}

	// Missing role
	opts = CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"status":  2,
		},
	}
	_, err = ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for missing role in mapping")
	}
	if !strings.Contains(err.Error(), "role") {
		t.Errorf("error should mention role: %v", err)
	}
}

func TestCSVImportRejectsUnknownTargetFields(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company":       0,
			"role":          1,
			"status":        2,
			"unknown_field": 3, // Invalid target
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for unknown target field")
	}
	if !strings.Contains(err.Error(), "unknown") && !strings.Contains(err.Error(), "invalid target") {
		t.Errorf("error should mention unknown/invalid target: %v", err)
	}
}

func TestCSVImportRejectsDuplicateColumnIndices(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  1, // Duplicate index
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for duplicate column index")
	}
	if !strings.Contains(err.Error(), "duplicate") && !strings.Contains(err.Error(), "reused") {
		t.Errorf("error should mention duplicate/reused index: %v", err)
	}
}

func TestCSVImportRejectsOutOfRangeColumnIndices(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  5, // Out of range (only 3 columns)
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for out of range column index")
	}
	if !strings.Contains(err.Error(), "out of range") && !strings.Contains(err.Error(), "column index") {
		t.Errorf("error should mention out of range/column index: %v", err)
	}
}

func TestCSVImportEnforcesMaxColumns(t *testing.T) {
	// 51 columns
	headers := make([]string, 51)
	for i := range headers {
		headers[i] = "col" + string(rune('a'+i%26))
	}
	csv := strings.Join(headers, ",") + "\n" + strings.Join(make([]string, 51), ",")

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for too many columns")
	}
	if !strings.Contains(err.Error(), "50") && !strings.Contains(err.Error(), "columns") {
		t.Errorf("error should mention column limit: %v", err)
	}
}

func TestCSVImportEnforcesMatchingRowWidths(t *testing.T) {
	// Header has 3 columns, data row has 4
	csv := `company,role,status
Acme,Engineer,applied,extra`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for mismatched row width")
	}
	if !strings.Contains(err.Error(), "column") && !strings.Contains(err.Error(), "width") && !strings.Contains(err.Error(), "field count") {
		t.Errorf("error should mention column/width mismatch: %v", err)
	}
}

func TestCSVImportEnforcesMaxRows(t *testing.T) {
	header := "company,role,status\n"
	row := "Acme,Engineer,applied\n"
	csv := header + strings.Repeat(row, 501) // 501 data rows, limit is 500

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for too many rows")
	}
	if !strings.Contains(err.Error(), "500") && !strings.Contains(err.Error(), "rows") {
		t.Errorf("error should mention row limit: %v", err)
	}
}

func TestCSVImportBoundedRead(t *testing.T) {
	// Create a CSV larger than 1 MiB
	header := "company,role,status\n"
	row := strings.Repeat("x", 1000) + ",Engineer,applied\n"
	csv := header + strings.Repeat(row, 1100)

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for oversized CSV")
	}
	if !strings.Contains(err.Error(), "size") && !strings.Contains(err.Error(), "1 MiB") && !strings.Contains(err.Error(), "limit") {
		t.Errorf("error should mention size limit: %v", err)
	}
}

func TestCSVImportHandlesBOM(t *testing.T) {
	bom := "\uFEFF"
	csv := bom + "company,role,status\nAcme Corp,Engineer,applied"

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(result.Rows))
	}
	if result.Rows[0].Application.Company != "Acme Corp" {
		t.Errorf("BOM not handled correctly: %q", result.Rows[0].Application.Company)
	}
}

func TestCSVImportHandlesRFC4180QuotedFields(t *testing.T) {
	csv := `company,role,status,notes
"Acme, Corp","Software Engineer","applied","Great opportunity, with comma"
"Globex ""Inc""","Product Designer","saved","Has ""quotes"""`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
			"notes":   3,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}

	if result.Rows[0].Application.Company != "Acme, Corp" {
		t.Errorf("row 1 company: %q", result.Rows[0].Application.Company)
	}
	if result.Rows[0].Application.Notes != "Great opportunity, with comma" {
		t.Errorf("row 1 notes: %q", result.Rows[0].Application.Notes)
	}
	if result.Rows[1].Application.Company != `Globex "Inc"` {
		t.Errorf("row 2 company: %q", result.Rows[1].Application.Company)
	}
	if result.Rows[1].Application.Notes != `Has "quotes"` {
		t.Errorf("row 2 notes: %q", result.Rows[1].Application.Notes)
	}
}

func TestCSVImportHandlesMultilineQuotedFieldsAndRowNumbers(t *testing.T) {
	csv := `company,role,status,notes
"Acme Corp","Engineer","applied","Line 1
Line 2
Line 3"
"Globex Inc","Designer","saved","Single line"`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
			"notes":   3,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}

	expectedNotes := "Line 1\nLine 2\nLine 3"
	if result.Rows[0].Application.Notes != expectedNotes {
		t.Errorf("multiline notes: got %q, want %q", result.Rows[0].Application.Notes, expectedNotes)
	}
	// First data row starts at line 2, spans 3 lines, so second row starts at line 5
	if result.Rows[0].RawRowNumber != 2 {
		t.Errorf("row 1 raw row number: got %d, want 2", result.Rows[0].RawRowNumber)
	}
	if result.Rows[1].RawRowNumber != 5 {
		t.Errorf("row 2 raw row number: got %d, want 5", result.Rows[1].RawRowNumber)
	}
}

func TestCSVImportRejectsInvalidUTF8(t *testing.T) {
	csv := "company,role,status\nAcme\xFF\xFE,Engineer,applied"

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for invalid UTF-8")
	}
	if !strings.Contains(err.Error(), "UTF-8") && !strings.Contains(err.Error(), "encoding") {
		t.Errorf("error should mention UTF-8: %v", err)
	}
}

func TestCSVImportRejectsMalformedCSV(t *testing.T) {
	// Unclosed quote
	csv := `company,role,status
"Acme Corp,Engineer,applied`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for malformed CSV")
	}
}

func TestCSVImportPreservesRawRowNumbersWithEmptyLines(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied

Globex,Designer,saved
Initech,Manager,offer`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(result.Rows))
	}

	// Row numbers should account for empty lines
	if result.Rows[0].RawRowNumber != 2 {
		t.Errorf("row 1: expected raw row 2, got %d", result.Rows[0].RawRowNumber)
	}
	if result.Rows[1].RawRowNumber != 4 { // Empty line is row 3
		t.Errorf("row 2: expected raw row 4, got %d", result.Rows[1].RawRowNumber)
	}
	if result.Rows[2].RawRowNumber != 5 {
		t.Errorf("row 3: expected raw row 5, got %d", result.Rows[2].RawRowNumber)
	}
}

func TestCSVImportMapsToApplicationInputPreservesInvalidForPreview(t *testing.T) {
	// Invalid status - should parse but not be valid
	csv := `company,role,status
Acme,Engineer,invalid-status`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}

	if len(result.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(result.Rows))
	}
	// Parse succeeds but validation fails - preserved for preview
	if result.Rows[0].Application.Valid() {
		t.Error("mapped input with invalid status should not be valid")
	}
	// But the data should still be there for preview
	if result.Rows[0].Application.Status != "invalid-status" {
		t.Errorf("status should be preserved for preview: %q", result.Rows[0].Application.Status)
	}
}

func TestCSVImportEmptyFile(t *testing.T) {
	csv := ""
	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for empty file")
	}
}

func TestCSVImportOnlyHeader(t *testing.T) {
	csv := "company,role,status\n"
	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Rows) != 0 {
		t.Errorf("expected 0 rows, got %d", len(result.Rows))
	}
}

func TestCSVImportUnknownColumnsIgnored(t *testing.T) {
	// Extra columns in CSV that aren't mapped should be ignored
	csv := `company,role,status,unknown_field,another_unknown
Acme,Engineer,applied,value1,value2`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(result.Rows))
	}
	if result.Rows[0].Application.Company != "Acme" {
		t.Errorf("company: %q", result.Rows[0].Application.Company)
	}
}

func TestCSVImportSemicolonDelimited(t *testing.T) {
	csv := `company;role;status
Acme Corp;Engineer;applied
Globex Inc;Designer;saved`

	opts := CSVImportOptions{
		Delimiter: ';',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}
}

func TestCSVImportTabDelimited(t *testing.T) {
	csv := "company\trole\tstatus\nAcme Corp\tEngineer\tapplied\nGlobex Inc\tDesigner\tsaved"

	opts := CSVImportOptions{
		Delimiter: '\t',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}
}

func TestCSVImportPipeDelimited(t *testing.T) {
	csv := "company|role|status\nAcme Corp|Engineer|applied\nGlobex Inc|Designer|saved"

	opts := CSVImportOptions{
		Delimiter: '|',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(result.Rows))
	}
}

func TestCSVImportRejectsInvalidDelimiter(t *testing.T) {
	csv := "company,role,status\nAcme,Engineer,applied"
	opts := CSVImportOptions{
		Delimiter: ':',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
		},
	}
	_, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err == nil {
		t.Fatal("expected error for invalid delimiter")
	}
	if !strings.Contains(err.Error(), "delimiter") {
		t.Errorf("error should mention delimiter: %v", err)
	}
}

func TestCSVImportResultJSONSerialization(t *testing.T) {
	csv := `company,role,status
Acme,Engineer,applied`

	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
			"status":  2,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Standard JSON marshaling should work without custom methods
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("JSON marshal failed: %v", err)
	}

	var parsed CSVImportResult
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON unmarshal failed: %v", err)
	}

	if len(parsed.Rows) != 1 {
		t.Fatalf("expected 1 row after round-trip, got %d", len(parsed.Rows))
	}
	if parsed.Rows[0].Application.Company != "Acme" {
		t.Errorf("company after round-trip: %q", parsed.Rows[0].Application.Company)
	}
}

func TestCSVImportAllSupportedDelimiters(t *testing.T) {
	for _, delim := range []rune{',', ';', '\t', '|'} {
		var csv string
		switch delim {
		case ',':
			csv = "company,role\nAcme,Engineer"
		case ';':
			csv = "company;role\nAcme;Engineer"
		case '\t':
			csv = "company\trole\nAcme\tEngineer"
		case '|':
			csv = "company|role\nAcme|Engineer"
		}
		opts := CSVImportOptions{
			Delimiter: delim,
			FieldMapping: map[string]int{
				"company": 0,
				"role":    1,
			},
		}
		result, err := ParseCSVImport(strings.NewReader(csv), opts)
		if err != nil {
			t.Errorf("delimiter %q: unexpected error: %v", delim, err)
			continue
		}
		if len(result.Rows) != 1 {
			t.Errorf("delimiter %q: expected 1 row, got %d", delim, len(result.Rows))
		}
	}
}

func TestCSVImportReaderErrorPropagation(t *testing.T) {
	// Test that reader errors are propagated
	errReader := &errorReader{err: errors.New("read error")}
	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company": 0,
			"role":    1,
		},
	}
	_, err := ParseCSVImport(errReader, opts)
	if err == nil {
		t.Fatal("expected error from reader")
	}
	if !strings.Contains(err.Error(), "read error") {
		t.Errorf("error should wrap reader error: %v", err)
	}
}

type errorReader struct {
	err error
}

func (e *errorReader) Read(p []byte) (n int, err error) {
	return 0, e.err
}

// TestCSVMatchKeyIsBoundedDeterministicAndUnambiguous pins the review
// fingerprint contract. The old NUL-joined key grew with the match count;
// 120 UUID-sized ids exceed the old 4096-byte client bound, so a bounded key
// must be a fixed-size digest.
func TestCSVMatchKeyIsBoundedDeterministicAndUnambiguous(t *testing.T) {
	if got := CSVMatchKey(nil); got != CSVMatchKeyEmpty {
		t.Fatalf("empty match key = %q, want %q", got, CSVMatchKeyEmpty)
	}

	many := make([]CSVPossibleMatch, 120)
	for i := range many {
		many[i] = CSVPossibleMatch{ID: fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)}
	}
	key := CSVMatchKey(many)
	if len(key) != 64 || strings.ToLower(key) != key {
		t.Fatalf("key is not lowercase hex SHA-256: %q", key)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Fatalf("key is not hex: %v", err)
	}
	// The previous representation would have been over 4096 bytes here.
	joinedLen := 0
	for _, match := range many {
		joinedLen += len(match.ID) + 1
	}
	if joinedLen <= 4096 {
		t.Fatalf("fixture does not exceed the old key bound: %d", joinedLen)
	}

	reversed := make([]CSVPossibleMatch, len(many))
	for i, match := range many {
		reversed[len(many)-1-i] = match
	}
	if got := CSVMatchKey(reversed); got != key {
		t.Fatalf("match order changed the key: %q vs %q", got, key)
	}

	changed := append([]CSVPossibleMatch(nil), many...)
	changed[0].ID = "ffffffff-0000-4000-8000-000000000000"
	if CSVMatchKey(changed) == key {
		t.Fatal("changing one match must change the key")
	}
	added := append(append([]CSVPossibleMatch(nil), many...), CSVPossibleMatch{ID: "new-match"})
	if CSVMatchKey(added) == key {
		t.Fatal("adding a match must change the key")
	}

	// Length-prefixed ids cannot collide across different id partitions.
	if CSVMatchKey([]CSVPossibleMatch{{ID: "ab"}, {ID: "c"}}) == CSVMatchKey([]CSVPossibleMatch{{ID: "a"}, {ID: "bc"}}) {
		t.Fatal("ambiguous id encoding produced the same key")
	}
}

// TestCSVVerifyReviewMatches pins the recompute-and-compare invariants without
// needing a database: a match that changes or appears after review is stale,
// while a flagged row without an acknowledgement can never be imported.
func TestCSVVerifyReviewMatches(t *testing.T) {
	rows := []CSVImportSelectedRow{
		{RowNumber: 2, Application: Input{Company: "Acme", Role: "Engineer"}},
		{RowNumber: 3, Application: Input{Company: "Globex", Role: "Designer"}},
	}
	flagged := []CSVPossibleMatch{{ID: "existing-1"}}
	key := CSVMatchKey(flagged)
	for _, tc := range []struct {
		name      string
		matches   [][]CSVPossibleMatch
		decisions []CSVImportDecision
		want      error
	}{
		{"no matches no decisions", [][]CSVPossibleMatch{{}, {}}, nil, nil},
		{"acknowledged keep", [][]CSVPossibleMatch{flagged, {}}, []CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: key}}, nil},
		{"changed match", [][]CSVPossibleMatch{{{ID: "existing-2"}}, {}}, []CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: key}}, ErrCSVImportStaleReview},
		{
			"new match without acknowledgement",
			[][]CSVPossibleMatch{{}, flagged},
			[]CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionKeep, MatchKey: CSVMatchKeyEmpty}},
			ErrCSVImportStaleReview,
		},
		{"skip on flagged selected row", [][]CSVPossibleMatch{flagged, {}}, []CSVImportDecision{{RowNumber: 2, Decision: CSVDecisionSkip, MatchKey: key}}, ErrCSVImportInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := csvVerifyReviewMatches(rows, tc.matches, []int{2, 3}, tc.decisions)
			if !errors.Is(err, tc.want) && !(tc.want == nil && err == nil) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestValidCSVMatchKey(t *testing.T) {
	key := CSVMatchKey([]CSVPossibleMatch{{ID: "match-1"}})
	for _, good := range []string{CSVMatchKeyEmpty, key} {
		if !ValidCSVMatchKey(good) {
			t.Fatalf("valid key %q was rejected", good)
		}
	}
	for _, bad := range []string{"short", strings.ToUpper(key), key + "x", strings.Repeat("a", CSVImportMaxMatchKeyLength+1)} {
		if ValidCSVMatchKey(bad) {
			t.Fatalf("invalid key %q was accepted", bad)
		}
	}
}

// TestCSVImportMapsApplicationEmail pins the optional unverified address column
// as a first-class mapping target, trimmed like every other mapped field.
func TestCSVImportMapsApplicationEmail(t *testing.T) {
	csv := "company,role,status,application_email\nAcme,Engineer,applied,  me@example.com  \n"
	opts := CSVImportOptions{
		Delimiter: ',',
		FieldMapping: map[string]int{
			"company":           0,
			"role":              1,
			"status":            2,
			"application_email": 3,
		},
	}
	result, err := ParseCSVImport(strings.NewReader(csv), opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(result.Rows))
	}
	if got := result.Rows[0].Application.ApplicationEmail; got != "me@example.com" {
		t.Fatalf("mapped application email = %q, want %q", got, "me@example.com")
	}
	if !result.Rows[0].Application.Valid() {
		t.Fatal("mapped application email made the row invalid")
	}
}

// Helper to compare Input structs
func inputsEqual(a, b Input) bool {
	return a.Company == b.Company &&
		a.Role == b.Role &&
		a.Status == b.Status &&
		a.Source == b.Source &&
		a.Address == b.Address &&
		a.URL == b.URL &&
		a.Channel == b.Channel &&
		a.JobID == b.JobID &&
		a.AppliedOn == b.AppliedOn &&
		a.ApplicationEmail == b.ApplicationEmail &&
		a.Notes == b.Notes
}
