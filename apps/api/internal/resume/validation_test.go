package resume

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func validInput() EvidenceInput {
	return EvidenceInput{
		Type:        EvidenceTypeProject,
		Title:       "Campus placement portal",
		Description: "Built a scheduling tool used by 200 students.",
		Dates:       "Jan 2024 - Apr 2024",
		Skills:      []string{"Go", "React"},
		Link:        "https://example.test/project",
	}
}

func TestEvidenceInputValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*EvidenceInput)
		want   error
	}{
		{"valid", func(*EvidenceInput) {}, nil},
		{"unknown type", func(in *EvidenceInput) { in.Type = "hackathon" }, ErrInvalid},
		{"empty title", func(in *EvidenceInput) { in.Title = "  " }, ErrInvalid},
		{"long title", func(in *EvidenceInput) { in.Title = strings.Repeat("a", MaxTitleChars+1) }, ErrInvalid},
		{"long description", func(in *EvidenceInput) { in.Description = strings.Repeat("a", MaxDescriptionChars+1) }, ErrInvalid},
		{"relative link", func(in *EvidenceInput) { in.Link = "example.test/project" }, ErrInvalid},
		{"non http link", func(in *EvidenceInput) { in.Link = "javascript:alert(1)" }, ErrInvalid},
		{"too many tags", func(in *EvidenceInput) {
			in.Skills = make([]string, MaxTags+1)
			for i := range in.Skills {
				in.Skills[i] = fmt.Sprintf("skill%d", i)
			}
		}, ErrInvalid},
		{"empty tag", func(in *EvidenceInput) { in.Skills = []string{"Go", ""} }, ErrInvalid},
		{"attachment without size", func(in *EvidenceInput) {
			in.Attachment = &Attachment{FileName: "resume.txt", ContentType: "text/plain"}
		}, ErrInvalid},
		{"attachment with path", func(in *EvidenceInput) {
			in.Attachment = &Attachment{FileName: "../secret.txt", SizeBytes: 12, ContentType: "text/plain"}
		}, ErrInvalid},
		{"attachment with parameters", func(in *EvidenceInput) {
			in.Attachment = &Attachment{FileName: "resume.txt", SizeBytes: 12, ContentType: "text/plain; charset=utf-8"}
		}, ErrInvalid},
		{"oversized attachment", func(in *EvidenceInput) {
			in.Attachment = &Attachment{FileName: "a.bin", SizeBytes: MaxAttachmentBytes + 1, ContentType: "application/octet-stream"}
		}, ErrInvalid},
		{"valid attachment", func(in *EvidenceInput) {
			in.Attachment = &Attachment{FileName: "proof.txt", SizeBytes: 42, ContentType: "text/plain"}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.mutate(&in)
			err := in.Normalize().Valid()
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

func TestEvidencePatchApply(t *testing.T) {
	current := validInput()
	title := "Corrected title"
	link := ""
	clear := json.RawMessage("null")
	patch := EvidencePatch{Title: &title, Link: &link, Attachment: &clear}
	next, err := patch.Apply(current)
	if err != nil {
		t.Fatal(err)
	}
	if next.Title != title || next.Link != "" || next.Attachment != nil {
		t.Fatalf("patch result = %+v", next)
	}
	if current.Title != "Campus placement portal" {
		t.Fatalf("patch mutated its input: %+v", current)
	}
	badType := "invented"
	if _, err := (EvidencePatch{Type: &badType}).Apply(current); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid patch error = %v", err)
	}
	badAttachment := json.RawMessage(`{"file_name":"x.txt","size":1,"content_type":"text/plain"}`)
	if _, err := (EvidencePatch{Attachment: &badAttachment}).Apply(current); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown attachment field was accepted: %v", err)
	}
}

func TestSectionsBounds(t *testing.T) {
	sections := Sections{
		Summary:    strings.Repeat("a", MaxSummaryChars+1),
		Experience: []Entry{}, Education: []Entry{}, Projects: []Entry{},
		Skills: []string{}, Certifications: []Entry{}, Other: []string{},
	}
	if err := sections.Valid(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long summary error = %v", err)
	}
	sections.Summary = "ok"
	sections.Experience = make([]Entry, MaxEntriesPerSection+1)
	for i := range sections.Experience {
		sections.Experience[i] = Entry{Title: "role"}
	}
	if err := sections.Valid(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many entries error = %v", err)
	}
	sections.Experience = []Entry{{Title: "role", Details: []string{strings.Repeat("a", MaxDetailChars+1)}}}
	if err := sections.Valid(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long detail error = %v", err)
	}
	sections.Experience = []Entry{}
	sections.Other = []string{"unplaced text"}
	if err := sections.Valid(); err != nil {
		t.Fatalf("valid sections rejected: %v", err)
	}
	if sections.Summary != "ok" || len(sections.Experience) != 0 {
		t.Fatalf("sections changed unexpectedly: %+v", sections)
	}
}

func TestNormalizeNeverDropsContent(t *testing.T) {
	sections := Sections{
		Summary: "  hello  ",
		Skills:  []string{" Go ", "Go"},
		Other:   []string{" keep "},
	}
	got := sections.Normalize()
	if got.Summary != "hello" || len(got.Skills) != 2 || got.Skills[0] != "Go" ||
		len(got.Other) != 1 || got.Other[0] != "keep" {
		t.Fatalf("normalized = %+v", got)
	}
	if got.Experience == nil || got.Education == nil || got.Projects == nil || got.Certifications == nil {
		t.Fatal("slices must not be null in JSON")
	}
}
