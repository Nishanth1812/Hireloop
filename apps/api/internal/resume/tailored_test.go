package resume

import (
	"bytes"
	"reflect"
	"testing"
)

func TestApplyTailoringSuggestionsCopiesMasterAndAppliesExplicitChoices(t *testing.T) {
	master := Sections{
		Summary:    "Experienced engineer",
		Experience: []Entry{{Title: "Engineer", Details: []string{"Built Go services", "Led reviews"}}},
		Education:  []Entry{}, Projects: []Entry{}, Skills: []string{"Go"}, Certifications: []Entry{}, Other: []string{},
	}.Normalize()
	got, err := ApplyTailoringSuggestions(master, []DecidedSuggestion{
		{Suggestion: Suggestion{Type: SuggestRewriteBullet, Section: "experience", Original: "Built Go services", Proposed: "Built reliable Go services", EvidenceRefs: []string{"experience[0].details[0]"}}, Decision: "accepted"},
		{Suggestion: Suggestion{Type: SuggestAddSkill, Section: "skills", Proposed: "Rust"}, Decision: "edited", EditedProposed: "Rust"},
		{Suggestion: Suggestion{Type: SuggestAddSkill, Section: "skills", Proposed: "Python"}, Decision: "rejected"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Sections{
		Summary:    "Experienced engineer",
		Experience: []Entry{{Title: "Engineer", Details: []string{"Built reliable Go services", "Led reviews"}}},
		Education:  []Entry{}, Projects: []Entry{}, Skills: []string{"Go", "Rust"}, Certifications: []Entry{}, Other: []string{},
	}.Normalize()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tailored sections = %#v, want %#v", got, want)
	}
	if master.Experience[0].Details[0] != "Built Go services" || !reflect.DeepEqual(master.Skills, []string{"Go"}) {
		t.Fatalf("master was mutated: %#v", master)
	}
}

func TestApplyTailoringSuggestionsReordersOnlyTheReferencedItem(t *testing.T) {
	master := Sections{Experience: []Entry{
		{Title: "First", Details: []string{"older work"}},
		{Title: "Second", Details: []string{"Go services"}},
	}}.Normalize()
	got, err := ApplyTailoringSuggestions(master, []DecidedSuggestion{{
		Suggestion: Suggestion{Type: SuggestReorder, Section: "experience", Original: "Second", Proposed: "Second", EvidenceRefs: []string{"experience[1].title"}},
		Decision:   "accepted",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Experience[0].Title != "Second" || got.Experience[1].Title != "First" {
		t.Fatalf("reordered experience = %#v", got.Experience)
	}
}

func TestApplyTailoringSuggestionsAddsProjectAndRejectsUnconfirmedChoice(t *testing.T) {
	master := Sections{}.Normalize()
	got, err := ApplyTailoringSuggestions(master, []DecidedSuggestion{{
		Suggestion: Suggestion{Type: SuggestAddProject, Section: "projects", Proposed: "Go migration"}, Decision: "accepted",
	}})
	if err != nil || len(got.Projects) != 1 || got.Projects[0].Title != "Go migration" {
		t.Fatalf("added project = %#v, err=%v", got.Projects, err)
	}
	if _, err := ApplyTailoringSuggestions(master, []DecidedSuggestion{{Suggestion: Suggestion{Type: SuggestAddSkill, Section: "skills", Proposed: "Rust"}}}); err == nil {
		t.Fatal("applied a suggestion with no explicit decision")
	}
}

func TestRenderTailoredMarkdownIsDeterministic(t *testing.T) {
	sections := Sections{
		Summary:    "Engineer focused on Go",
		Experience: []Entry{{Title: "Acme", Subtitle: "Backend", Dates: "2020–2024", Details: []string{"Built Go services"}}},
		Education:  []Entry{}, Projects: []Entry{}, Skills: []string{"Go", "SQL"}, Certifications: []Entry{}, Other: []string{},
	}.Normalize()
	got, err := RenderTailoredMarkdown(sections)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Résumé\n\n## Summary\nEngineer focused on Go\n\n## Experience\n### Acme\nBackend — 2020–2024\n- Built Go services\n\n## Skills\n- Go\n- SQL\n"
	if got != want {
		t.Fatalf("markdown = %q, want %q", got, want)
	}
}

func TestRenderTailoredPDFContainsEscapedSelectableText(t *testing.T) {
	sections := Sections{Summary: `Engineer (Go) \\ résumé`}.Normalize()
	pdf, err := RenderTailoredPDF(sections)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.4")) || !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
		t.Fatalf("invalid PDF envelope: %q", pdf[:min(len(pdf), 20)])
	}
	if !bytes.Contains(pdf, []byte(`Engineer \(Go\) \\\\ r`)) {
		t.Fatal("PDF text did not escape parentheses and backslashes")
	}
	if !bytes.Contains(pdf, []byte("/ToUnicode")) || !bytes.Contains(pdf, []byte("<A0> <FF> <00A0>")) || !bytes.Contains(pdf, []byte{0xE9}) {
		t.Fatal("PDF text is missing a Unicode map for accessible extraction")
	}
}
