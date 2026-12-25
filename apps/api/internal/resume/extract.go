package resume

import (
	"fmt"
	"strings"
	"unicode"
)

// Extract turns bounded pasted text (or decoded .txt/.md bytes) into the six
// structured sections plus an explicit "other" area. It is deterministic and
// offline: only an exact, known heading changes the current section, and no
// line is ever reworded, attributed or dated. Text the extractor cannot place
// is preserved verbatim for the user. Nothing is persisted here.
//
// Markdown headings and a few common headings with no section of their own go
// to "other". Any other line is content; nothing is guessed at.
func Extract(in ExtractInput) (Sections, error) {
	if err := validExtractFileName(in.FileName); err != nil {
		return Sections{}, err
	}
	text, err := validText(in.Text)
	if err != nil {
		return Sections{}, err
	}
	if strings.TrimSpace(text) == "" {
		return Sections{}, fmt.Errorf("%w: no text to extract", ErrInvalid)
	}

	lines := strings.Split(text, "\n")
	if len(lines) > MaxLines {
		return Sections{}, fmt.Errorf("%w: too many lines", ErrTooLarge)
	}

	raw := make(map[string][]string, len(sectionAliases)+1)
	current := ""
	for _, line := range lines {
		line = cleanField(line)
		if len(line) > MaxLineChars {
			return Sections{}, fmt.Errorf("%w: line exceeds %d characters", ErrTooLarge, MaxLineChars)
		}
		if key, ok := sectionHeading(line); ok {
			current = key
			continue
		}
		if unknownHeading(line) || otherHeading(line) {
			// An unrecognised heading is not content of the previous section.
			// Keep the line verbatim and place everything after it in other.
			current = ""
		}
		raw[current] = append(raw[current], line)
	}

	summaryLines := nonEmpty(raw["summary"])
	if length := len(strings.Join(summaryLines, "\n")); length > MaxSummaryChars {
		return Sections{}, fmt.Errorf("%w: summary exceeds %d characters", ErrInvalid, MaxSummaryChars)
	}
	experience, err := parseEntries(raw["experience"])
	if err != nil {
		return Sections{}, err
	}
	education, err := parseEntries(raw["education"])
	if err != nil {
		return Sections{}, err
	}
	projects, err := parseEntries(raw["projects"])
	if err != nil {
		return Sections{}, err
	}
	certifications, err := parseEntries(raw["certifications"])
	if err != nil {
		return Sections{}, err
	}
	skills, err := parseSkills(raw["skills"])
	if err != nil {
		return Sections{}, err
	}
	other := nonEmpty(raw[""])

	sections := Sections{
		Summary:        strings.Join(summaryLines, "\n"),
		Experience:     experience,
		Education:      education,
		Projects:       projects,
		Skills:         skills,
		Certifications: certifications,
		Other:          other,
	}.Normalize()
	if err := sections.Valid(); err != nil {
		return Sections{}, err
	}
	return sections, nil
}

// sectionAliases is closed on purpose: a heading not listed here is left in
// "other" rather than being matched approximately or inferred from content.
var sectionAliases = map[string]string{
	"summary":                 "summary",
	"professional summary":    "summary",
	"profile":                 "summary",
	"experience":              "experience",
	"work experience":         "experience",
	"professional experience": "experience",
	"employment":              "experience",
	"education":               "education",
	"academics":               "education",
	"projects":                "projects",
	"project":                 "projects",
	"skills":                  "skills",
	"technical skills":        "skills",
	"certifications":          "certifications",
	"certificates":            "certifications",
}

func sectionHeading(line string) (string, bool) {
	if line == "" || len(line) > 100 {
		return "", false
	}
	value := line
	if strings.HasPrefix(value, "#") {
		value = strings.TrimSpace(strings.TrimLeft(value, "#"))
		// A markdown line such as "### Notes ###" is still a heading.
		value = strings.TrimSpace(strings.TrimSuffix(value, "#"))
	}
	value = strings.TrimSpace(strings.TrimSuffix(value, ":"))
	key, ok := sectionAliases[strings.ToLower(value)]
	return key, ok
}

// otherHeadings start a part of a résumé that has no section here, so what
// follows must not be filed under the section above it. Words that also appear
// as sub-headings inside a job, such as "achievements", are left out.
var otherHeadings = map[string]bool{
	"hobbies": true, "interests": true, "hobbies and interests": true, "hobbies & interests": true,
	"references": true, "awards": true, "publications": true, "volunteering": true,
	"volunteer experience": true, "extracurricular activities": true,
	"extra-curricular activities": true, "positions of responsibility": true,
	"personal details": true, "declaration": true,
}

func otherHeading(line string) bool {
	return otherHeadings[strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, ":")))]
}

// unknownHeading identifies a markdown heading that is not in the closed
// section set. Plain text that happens to contain "#" is not a heading.
func unknownHeading(line string) bool {
	if !strings.HasPrefix(line, "#") || len(line) > 100 {
		return false
	}
	return strings.TrimSpace(strings.TrimLeft(line, "#")) != ""
}

func nonEmpty(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// parseEntries groups lines by blank lines. Within one group the first line
// becomes the title and the rest become details; no role, employer or date is
// invented. Bullet markers are stripped because they are formatting, not fact.
func parseEntries(lines []string) ([]Entry, error) {
	groups := make([][]string, 0)
	current := make([]string, 0)
	flush := func() {
		if len(current) > 0 {
			groups = append(groups, current)
			current = make([]string, 0)
		}
	}
	for _, line := range lines {
		if line == "" {
			flush()
			continue
		}
		current = append(current, stripBullet(line))
	}
	flush()

	entries := make([]Entry, 0, len(groups))
	for _, group := range groups {
		entries = append(entries, Entry{Title: group[0], Details: append([]string(nil), group[1:]...)})
	}
	result := normalizeEntries(entries)
	if err := validateEntries(result); err != nil {
		return nil, err
	}
	return result, nil
}

func validateEntries(entries []Entry) error {
	if len(entries) > MaxEntriesPerSection {
		return fmt.Errorf("%w: too many section entries", ErrTooLarge)
	}
	for _, entry := range entries {
		if len(entry.Title) > MaxEntryTitleChars || len(entry.Details) > MaxDetailsPerEntry {
			return fmt.Errorf("%w: section entry exceeds its bound", ErrTooLarge)
		}
		for _, detail := range entry.Details {
			if len(detail) > MaxDetailChars {
				return fmt.Errorf("%w: section detail exceeds its bound", ErrTooLarge)
			}
		}
	}
	return nil
}

// parseSkills splits only on explicit separators. A compound skill such as
// "C++" is never broken apart by character heuristics.
func parseSkills(lines []string) ([]string, error) {
	skills := make([]string, 0)
	seen := make(map[string]bool)
	for _, line := range lines {
		if line == "" {
			continue
		}
		line = stripBullet(line)
		for _, token := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ';' || r == '|' || r == '·'
		}) {
			token = cleanField(token)
			if token == "" || seen[token] {
				continue
			}
			if len(token) > MaxSkillChars {
				return nil, fmt.Errorf("%w: skill exceeds %d characters", ErrTooLarge, MaxSkillChars)
			}
			seen[token] = true
			skills = append(skills, token)
		}
	}
	if len(skills) > MaxSkills {
		return nil, fmt.Errorf("%w: too many skills", ErrTooLarge)
	}
	return skills, nil
}

func stripBullet(line string) string {
	for _, marker := range []string{"- ", "* ", "• ", "– ", "— "} {
		if strings.HasPrefix(line, marker) {
			return strings.TrimSpace(strings.TrimPrefix(line, marker))
		}
	}
	return line
}

func validExtractFileName(name string) error {
	if name == "" {
		return nil
	}
	name = cleanField(name)
	if len(name) > MaxFileNameChars || strings.ContainsAny(name, `/\`) ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: invalid file name", ErrInvalid)
	}
	dot := strings.LastIndex(name, ".")
	if dot < 0 {
		return fmt.Errorf("%w: only .txt and .md files are supported", ErrInvalid)
	}
	switch strings.ToLower(name[dot:]) {
	case ".txt", ".md":
		return nil
	default:
		return fmt.Errorf("%w: only .txt and .md files are supported", ErrInvalid)
	}
}
