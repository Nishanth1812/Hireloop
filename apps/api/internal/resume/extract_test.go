package resume

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractRecognisesOnlyExplicitHeadings(t *testing.T) {
	input := ExtractInput{Text: `Unplaced intro line.

## Summary
Backend engineer who ships reliable services.

## Experience
Acme Corp — Engineer
2021 - 2024
- Built billing service
- Cut p95 latency

## Education
University of Mumbai
B.Tech, Computer Science

## Skills
Go, Rust; Python | C++

## Certifications
AWS Certified Developer
2023

## Hobbies
Chess and running.
`}
	sections, err := Extract(input)
	if err != nil {
		t.Fatal(err)
	}
	if sections.Summary != "Backend engineer who ships reliable services." {
		t.Fatalf("summary = %q", sections.Summary)
	}
	if len(sections.Experience) != 1 {
		t.Fatalf("experience = %+v", sections.Experience)
	}
	entry := sections.Experience[0]
	if entry.Title != "Acme Corp — Engineer" || len(entry.Details) != 3 ||
		entry.Details[0] != "2021 - 2024" || entry.Details[1] != "Built billing service" {
		t.Fatalf("experience entry = %+v", entry)
	}
	if entry.Dates != "" || entry.Subtitle != "" {
		t.Fatalf("extraction invented structure: %+v", entry)
	}
	if len(sections.Education) != 1 || sections.Education[0].Title != "University of Mumbai" {
		t.Fatalf("education = %+v", sections.Education)
	}
	if len(sections.Certifications) != 1 {
		t.Fatalf("certifications = %+v", sections.Certifications)
	}
	wantSkills := []string{"Go", "Rust", "Python", "C++"}
	if len(sections.Skills) != len(wantSkills) {
		t.Fatalf("skills = %+v", sections.Skills)
	}
	for i, skill := range wantSkills {
		if sections.Skills[i] != skill {
			t.Fatalf("skills = %+v, want %+v", sections.Skills, wantSkills)
		}
	}
	wantOther := []string{"Unplaced intro line.", "## Hobbies", "Chess and running."}
	if len(sections.Other) != len(wantOther) {
		t.Fatalf("other = %+v", sections.Other)
	}
	for i, line := range wantOther {
		if sections.Other[i] != line {
			t.Fatalf("other = %+v, want %+v", sections.Other, wantOther)
		}
	}
}

func TestExtractGroupsParagraphsWithoutInference(t *testing.T) {
	sections, err := Extract(ExtractInput{Text: "Experience\nJob A\n- did one\n\nJob B\n- did two\n"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sections.Experience) != 2 {
		t.Fatalf("experience = %+v", sections.Experience)
	}
	if sections.Experience[0].Title != "Job A" || sections.Experience[1].Title != "Job B" {
		t.Fatalf("titles = %q, %q", sections.Experience[0].Title, sections.Experience[1].Title)
	}
	for _, entry := range sections.Experience {
		if len(entry.Details) != 1 || strings.HasPrefix(entry.Details[0], "-") {
			t.Fatalf("bullet marker was not removed: %+v", entry)
		}
	}
}

func TestExtractRejectsBadInput(t *testing.T) {
	cases := []struct {
		name  string
		input ExtractInput
		want  error
	}{
		{"empty", ExtractInput{}, ErrInvalid},
		{"pdf extension", ExtractInput{Text: "hello", FileName: "resume.pdf"}, ErrInvalid},
		{"path in name", ExtractInput{Text: "hello", FileName: `dir\resume.txt`}, ErrInvalid},
		{"over size", ExtractInput{Text: strings.Repeat("a", MaxExtractBytes+1)}, ErrTooLarge},
		{"too many lines", ExtractInput{Text: strings.Repeat("a\n", MaxLines+1)}, ErrTooLarge},
		{"long line", ExtractInput{Text: strings.Repeat("a", MaxLineChars+1)}, ErrTooLarge},
		{"invalid utf8", ExtractInput{Text: "\xff\xfe"}, ErrInvalid},
		{"accepted md", ExtractInput{Text: "# Summary\nHello", FileName: "resume.MD"}, nil},
		{"accepted txt", ExtractInput{Text: "Hello", FileName: "resume.txt"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extract(tc.input)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestExtractIsDeterministic(t *testing.T) {
	input := ExtractInput{Text: "Summary\r\nOne\r\n\r\nSkills\r\nGo, Rust\r\n"}
	first, err := Extract(input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Extract(input)
	if err != nil {
		t.Fatal(err)
	}
	if first.Summary != second.Summary || len(first.Skills) != len(second.Skills) {
		t.Fatalf("extraction is not deterministic: %+v / %+v", first, second)
	}
	if first.Summary != "One" || len(first.Skills) != 2 {
		t.Fatalf("normalized input was not parsed: %+v", first)
	}
}
