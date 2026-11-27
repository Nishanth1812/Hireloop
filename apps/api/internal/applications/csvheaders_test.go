package applications

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseCSVHeadersComma(t *testing.T) {
	headers, err := ParseCSVHeaders(strings.NewReader("company,role,status\nAcme,Engineer,applied"), ',')
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"company", "role", "status"}
	if !reflect.DeepEqual(headers, want) {
		t.Fatalf("headers = %q, want %q", headers, want)
	}
}

func TestParseCSVHeadersAllDelimiters(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delimiter rune
		content   string
		want      []string
	}{
		{"comma", ',', "company,role\nAcme,Engineer", []string{"company", "role"}},
		{"semicolon", ';', "company;role\nAcme;Engineer", []string{"company", "role"}},
		{"tab", '\t', "company\trole\nAcme\tEngineer", []string{"company", "role"}},
		{"pipe", '|', "company|role\nAcme|Engineer", []string{"company", "role"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers, err := ParseCSVHeaders(strings.NewReader(tc.content), tc.delimiter)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(headers, tc.want) {
				t.Fatalf("headers = %q, want %q", headers, tc.want)
			}
		})
	}
}

func TestParseCSVHeadersTrimsBOM(t *testing.T) {
	headers, err := ParseCSVHeaders(strings.NewReader("\uFEFFcompany,role\nAcme,Engineer"), ',')
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if headers[0] != "company" {
		t.Fatalf("first header = %q, want company (BOM removed)", headers[0])
	}
}

func TestParseCSVHeadersRejectsInvalidDelimiter(t *testing.T) {
	if _, err := ParseCSVHeaders(strings.NewReader("company:role\nAcme:Engineer"), ':'); err == nil {
		t.Fatal("expected error for unsupported delimiter")
	}
}

func TestParseCSVHeadersRejectsEmptyInput(t *testing.T) {
	if _, err := ParseCSVHeaders(strings.NewReader(""), ','); err == nil {
		t.Fatal("expected error for empty CSV")
	}
}

func TestParseCSVHeadersRejectsTooManyColumns(t *testing.T) {
	header := strings.Join(make([]string, 51), ",")
	if _, err := ParseCSVHeaders(strings.NewReader(header+"\nrow"), ','); err == nil {
		t.Fatal("expected error for more than 50 columns")
	}
}

func TestParseCSVHeadersRejectsOversizedInput(t *testing.T) {
	oversized := "company,role\n" + strings.Repeat("x,", 600000)
	if _, err := ParseCSVHeaders(strings.NewReader(oversized), ','); err == nil {
		t.Fatal("expected error for oversized CSV")
	}
}

func TestParseCSVHeadersPropagatesReaderError(t *testing.T) {
	want := errors.New("read failure")
	_, err := ParseCSVHeaders(&errorReader{err: want}, ',')
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want wrapped %v", err, want)
	}
}
