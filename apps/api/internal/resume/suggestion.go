package resume

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type SuggestionType string

const (
	SuggestRewriteBullet SuggestionType = "rewrite_bullet"
	SuggestAddBullet     SuggestionType = "add_bullet"
	SuggestAddProject    SuggestionType = "add_project"
	SuggestReorder       SuggestionType = "reorder"
	SuggestAddSkill      SuggestionType = "add_skill"
)

type Suggestion struct {
	Type            SuggestionType `json:"type"`
	Section         string         `json:"section"`
	Original        string         `json:"original"`
	Proposed        string         `json:"proposed"`
	EvidenceRefs    []string       `json:"evidence_refs"`
	MatchedKeywords []string       `json:"matched_keywords"`
	Confidence      string         `json:"confidence"`
	Reason          string         `json:"reason"`
}
type SuggestionBatch struct {
	Suggestions []Suggestion `json:"suggestions"`
}

// DecodeSuggestionBatch validates untrusted provider output against owner-scoped inputs.
func DecodeSuggestionBatch(raw []byte, master Sections, evidence map[string]EvidenceItem, job string) (SuggestionBatch, error) {
	var batch SuggestionBatch
	if len(raw) > 128<<10 || !utf8.Valid(raw) {
		return batch, ErrInvalid
	}
	tokens := json.NewDecoder(bytes.NewReader(raw))
	if err := uniqueJSON(tokens); err != nil {
		return batch, ErrInvalid
	}
	if _, err := tokens.Token(); err != io.EOF {
		return batch, ErrInvalid
	}
	var shape struct {
		Suggestions []map[string]json.RawMessage `json:"suggestions"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return batch, ErrInvalid
	}
	for _, suggestion := range shape.Suggestions {
		for _, key := range []string{"type", "section", "original", "proposed", "evidence_refs", "matched_keywords", "confidence", "reason"} {
			value, ok := suggestion[key]
			if !ok || bytes.Equal(value, []byte("null")) {
				return batch, ErrInvalid
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&batch); err != nil {
		return SuggestionBatch{}, ErrInvalid
	}
	if err := ValidateBatch(batch, master, evidence, job); err != nil {
		return SuggestionBatch{}, err
	}
	return batch, nil
}

func uniqueJSON(d *json.Decoder) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			if !ok || seen[s] {
				return ErrInvalid
			}
			seen[s] = true
			if err = uniqueJSON(d); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err = uniqueJSON(d); err != nil {
				return err
			}
		}
	default:
		return ErrInvalid
	}
	_, err = d.Token()
	return err
}

var locatorPattern = regexp.MustCompile(`^(experience|education|projects|certifications)\[([0-9]+)\]\.(title|subtitle|dates|details\[([0-9]+)\])$`)
var simpleLocatorPattern = regexp.MustCompile(`^(skills|other)\[([0-9]+)\]$`)
var factPattern = regexp.MustCompile(`[$€£₹]?[\pL\pN]+(?:[\p{Pd}.,%$:/+-][\pL\pN%]+)*%?`)

var groundingStopWords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "as": {}, "at": {}, "by": {}, "for": {},
	"from": {}, "in": {}, "into": {}, "of": {}, "on": {}, "or": {}, "the": {},
	"to": {}, "with": {},
}

func masterText(s Sections, ref string) (string, bool) {
	if ref == "summary" {
		return s.Summary, true
	}
	if m := simpleLocatorPattern.FindStringSubmatch(ref); m != nil {
		i, e := strconv.Atoi(m[2])
		if e != nil {
			return "", false
		}
		values := s.Skills
		if m[1] == "other" {
			values = s.Other
		}
		if i >= len(values) {
			return "", false
		}
		return values[i], true
	}
	m := locatorPattern.FindStringSubmatch(ref)
	if m == nil {
		return "", false
	}
	i, e := strconv.Atoi(m[2])
	if e != nil {
		return "", false
	}
	var entries []Entry
	switch m[1] {
	case "experience":
		entries = s.Experience
	case "education":
		entries = s.Education
	case "projects":
		entries = s.Projects
	case "certifications":
		entries = s.Certifications
	}
	if i >= len(entries) {
		return "", false
	}
	entry := entries[i]
	switch m[3] {
	case "title":
		return entry.Title, true
	case "subtitle":
		return entry.Subtitle, true
	case "dates":
		return entry.Dates, true
	}
	j, e := strconv.Atoi(m[4])
	if e != nil || j >= len(entry.Details) {
		return "", false
	}
	return entry.Details[j], true
}

// masterRecordText returns the single source record a master reference points
// into. A title/subtitle/dates reference resolves to that entry's header; a
// detail reference resolves to the header plus that one detail. Summary and
// skill/other lines are their own records. Facts from two details, two
// entries, or two sections therefore never share one record.
func masterRecordText(s Sections, ref string) (string, bool) {
	if ref == "summary" || simpleLocatorPattern.MatchString(ref) {
		return masterText(s, ref)
	}
	m := locatorPattern.FindStringSubmatch(ref)
	if m == nil {
		return "", false
	}
	entries := entrySection(&s, m[1])
	i, err := strconv.Atoi(m[2])
	if entries == nil || err != nil || i >= len(*entries) {
		return "", false
	}
	entry := (*entries)[i]
	header := strings.Join([]string{entry.Title, entry.Subtitle, entry.Dates}, " ")
	if m[4] == "" {
		return header, true
	}
	j, err := strconv.Atoi(m[4])
	if err != nil || j >= len(entry.Details) {
		return "", false
	}
	return header + " " + entry.Details[j], true
}
func safeSuggestionText(s string, max int, required bool) bool {
	return utf8.ValidString(s) && len(s) <= max && (!required || strings.TrimSpace(s) != "") && strings.IndexFunc(s, unicode.IsControl) < 0
}
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// joinedWords tokenizes a text once for repeated containsWords calls.
func joinedWords(s string) string { return " " + strings.Join(words(s), " ") + " " }

// containsWords reports whether phrase occurs as whole words in a joinedWords text.
func containsWords(joined, phrase string) bool {
	b := words(phrase)
	return len(b) > 0 && strings.Contains(joined, " "+strings.Join(b, " ")+" ")
}

// ValidateBatch rejects an entire batch on any invalid or ungrounded suggestion.
// evidence must contain only records fetched for the authenticated owner.
func ValidateBatch(batch SuggestionBatch, master Sections, evidence map[string]EvidenceItem, job string) error {
	invalid := func() error { return fmt.Errorf("%w: invalid suggestion batch", ErrInvalid) }
	if batch.Suggestions == nil || len(batch.Suggestions) > 50 {
		return invalid()
	}
	jobWords := joinedWords(job)
	for _, s := range batch.Suggestions {
		add := false
		switch s.Type {
		case SuggestAddBullet, SuggestAddProject, SuggestAddSkill:
			add = true
		case SuggestRewriteBullet, SuggestReorder:
		default:
			return invalid()
		}
		switch s.Section {
		case "summary", "experience", "education", "projects", "skills", "certifications", "other":
		default:
			return invalid()
		}
		switch s.Confidence {
		case "low", "medium", "high":
		default:
			return invalid()
		}
		if !safeSuggestionText(s.Original, 1000, !add) || (!add && s.Original == "") || !safeSuggestionText(s.Proposed, 1000, true) || !safeSuggestionText(s.Reason, 500, true) || s.EvidenceRefs == nil || len(s.EvidenceRefs) < 1 || len(s.EvidenceRefs) > 10 || s.MatchedKeywords == nil || len(s.MatchedKeywords) > 20 {
			return invalid()
		}
		var sources []string
		var records []string
		originalFound := s.Original == "" && add
		for _, ref := range s.EvidenceRefs {
			if !safeSuggestionText(ref, 200, true) {
				return invalid()
			}
			if item, ok := evidence[ref]; ok {
				text := strings.Join(append([]string{item.Title, item.Description, item.Dates}, item.Skills...), " ")
				sources = append(sources, text)
				records = append(records, text)
				continue
			}
			text, ok := masterText(master, ref)
			if !ok {
				return invalid()
			}
			record, ok := masterRecordText(master, ref)
			if !ok {
				return invalid()
			}
			sources = append(sources, text)
			records = append(records, record)
			if (ref == s.Section || strings.HasPrefix(ref, s.Section+"[")) && s.Original != "" && strings.Contains(text, s.Original) {
				originalFound = true
			}
		}
		if !originalFound {
			return invalid()
		}
		if s.Type == SuggestReorder {
			if s.Proposed != s.Original {
				return invalid()
			}
			targetFound := false
			for _, ref := range s.EvidenceRefs {
				if text, ok := masterText(master, ref); ok && text == s.Original && (ref == s.Section || strings.HasPrefix(ref, s.Section+"[")) {
					targetFound = true
					break
				}
			}
			if !targetFound {
				return invalid()
			}
		}
		source := strings.Join(sources, " ")
		// Every fact in the claim must be supported within a single
		// referenced record. Grounding against the pooled references would
		// let a claim splice, say, an employer from one role with a metric
		// or skill from another role or section.
		grounded := false
		for _, record := range records {
			if groundedInRecord(s.Proposed, record) {
				grounded = true
				break
			}
		}
		if !grounded {
			return invalid()
		}
		sourceWords := joinedWords(source)
		for _, keyword := range s.MatchedKeywords {
			if !safeSuggestionText(keyword, 100, true) || !containsWords(jobWords, keyword) || !containsWords(sourceWords, keyword) {
				return invalid()
			}
		}
	}
	return nil
}

// groundedInRecord applies the existing claim, number-binding and fact-token
// checks against one source record alone.
func groundedInRecord(proposed, record string) bool {
	if !claimWordsGrounded(proposed, record) || !numbersBound(proposed, record) {
		return false
	}
	for _, token := range factPattern.FindAllString(proposed, -1) {
		r, _ := utf8.DecodeRuneInString(token)
		if (unicode.IsUpper(r) || strings.IndexFunc(token, unicode.IsDigit) >= 0 || strings.ContainsAny(token, "%$")) && !hasFact(record, token) {
			return false
		}
	}
	return true
}

func hasFact(text, token string) bool {
	token = normalizeFact(token)
	for _, candidate := range factPattern.FindAllString(text, -1) {
		if normalizeFact(candidate) == token {
			return true
		}
	}
	return false
}

func normalizeFact(fact string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Pd, r) {
			return '-'
		}
		return unicode.ToLower(r)
	}, fact)
}

// numbersBound requires each number in the claim to keep a neighbour it had in
// the sources, so "10 users" cannot be moved onto a different noun.
func numbersBound(proposed, sources string) bool {
	src, claim := words(sources), words(proposed)
	pairs := make(map[string]struct{}, len(src))
	for i := 0; i+1 < len(src); i++ {
		pairs[src[i]+" "+src[i+1]] = struct{}{}
	}
	for i, word := range claim {
		if strings.IndexFunc(word, unicode.IsDigit) < 0 {
			continue
		}
		before, after := false, false
		if i > 0 {
			_, before = pairs[claim[i-1]+" "+word]
		}
		if i+1 < len(claim) {
			_, after = pairs[word+" "+claim[i+1]]
		}
		if !before && !after {
			return false
		}
	}
	return true
}

func claimWordsGrounded(proposed, sources string) bool {
	grounded := make(map[string]struct{})
	for _, word := range words(sources) {
		grounded[word] = struct{}{}
	}
	for _, word := range words(proposed) {
		if _, ok := grounded[word]; ok {
			continue
		}
		if _, ok := groundingStopWords[word]; !ok {
			return false
		}
	}
	return true
}
