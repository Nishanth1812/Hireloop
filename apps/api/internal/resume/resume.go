// Package resume owns the reviewed master résumé and the evidence library.
//
// This increment is deliberately offline: extraction uses only explicit section
// headings and the text the user supplied, makes no network call, invents no
// fact, and persists nothing. A master is saved only after the caller sends an
// explicit review confirmation. Later increments (AI suggestions, consent,
// cost estimates, tailored versions) are not implemented here.
//
// All input is untrusted. Every field is bounded, every enum is closed, and
// the owner is always supplied by the authenticated HTTP layer. Owner ids are
// storage-only and are never part of an exported payload.
package resume

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// Extract bounds. A caller supplying file bytes must decode them as UTF-8
	// text first; PDF/DOCX fidelity is deferred to a human format decision.
	MaxExtractBytes = 1 << 20 // about 1 MiB of pasted or .txt/.md text
	MaxLines        = 2000
	MaxLineChars    = 2000

	// Structured section bounds, mirrored by migration 026.
	MaxSummaryChars       = 4000
	MaxEntryTitleChars    = 300
	MaxEntrySubtitleChars = 300
	MaxEntryDatesChars    = 200
	MaxDetailChars        = 1000
	MaxDetailsPerEntry    = 40
	MaxEntriesPerSection  = 100
	MaxSkillChars         = 100
	MaxSkills             = 200
	MaxOtherLines         = 2000
	MaxSectionsBytes      = 1 << 20

	// Evidence library bounds, mirrored by migration 026.
	EvidenceTypeProject       = "project"
	EvidenceTypeInternship    = "internship"
	EvidenceTypeCoursework    = "coursework"
	EvidenceTypeCertification = "certification"
	EvidenceTypeOther         = "other"

	MaxTitleChars                = 300
	MaxDescriptionChars          = 4000
	MaxDatesChars                = 200
	MaxTags                      = 50
	MaxLinkChars                 = 2000
	MaxAttachmentNameChars       = 200
	MaxAttachmentTypeChars       = 100
	MaxAttachmentBytes     int64 = 20 << 20

	MaxEvidenceLimit     = 100
	DefaultEvidenceLimit = 50
	MaxFileNameChars     = 200
)

var (
	ErrInvalid          = errors.New("resume: invalid input")
	ErrTooLarge         = errors.New("resume: input exceeds the size limit")
	ErrNotFound         = errors.New("resume: not found")
	ErrConflict         = errors.New("resume: stale update")
	ErrConfirmRequired  = errors.New("resume: explicit review confirmation required")
	ErrStoreUnavailable = errors.New("resume: store unavailable")
)

// Entry is one paragraph of a structured section. Extraction never assigns a
// role, employer, institution or date: it keeps the first line as the title
// and the remaining lines as details for the user to review and correct.
type Entry struct {
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle,omitempty"`
	Dates    string   `json:"dates,omitempty"`
	Details  []string `json:"details,omitempty"`
}

// Sections is the bounded, structured master résumé. Other is explicit: text
// the extractor did not recognise stays there verbatim for the user to place.
// All slices are normalized to non-nil so JSON never contains null arrays.
type Sections struct {
	Summary        string   `json:"summary"`
	Experience     []Entry  `json:"experience"`
	Education      []Entry  `json:"education"`
	Projects       []Entry  `json:"projects"`
	Skills         []string `json:"skills"`
	Certifications []Entry  `json:"certifications"`
	Other          []string `json:"other"`
}

// Normalize trims fields and guarantees non-nil slices without discarding any
// non-empty content. Validity is checked separately so bad input is rejected,
// not silently repaired.
func (s Sections) Normalize() Sections {
	s.Summary = strings.TrimSpace(s.Summary)
	s.Experience = normalizeEntries(s.Experience)
	s.Education = normalizeEntries(s.Education)
	s.Projects = normalizeEntries(s.Projects)
	s.Certifications = normalizeEntries(s.Certifications)
	s.Skills = normalizeStrings(s.Skills)
	s.Other = normalizeStrings(s.Other)
	return s
}

func normalizeEntries(entries []Entry) []Entry {
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		entry.Title = cleanField(entry.Title)
		entry.Subtitle = cleanField(entry.Subtitle)
		entry.Dates = cleanField(entry.Dates)
		entry.Details = normalizeStrings(entry.Details)
		out = append(out, entry)
	}
	return out
}

func normalizeStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, cleanField(value))
	}
	return out
}

// Valid enforces every stored bound. It is authoritative in Go; migration 026
// repeats the array-length and column-length checks at the database boundary.
func (s Sections) Valid() error {
	if len(s.Summary) > MaxSummaryChars {
		return fmt.Errorf("%w: summary exceeds %d characters", ErrInvalid, MaxSummaryChars)
	}
	for name, entries := range map[string][]Entry{
		"experience": s.Experience, "education": s.Education,
		"projects": s.Projects, "certifications": s.Certifications,
	} {
		if len(entries) > MaxEntriesPerSection {
			return fmt.Errorf("%w: too many %s entries", ErrInvalid, name)
		}
		for _, entry := range entries {
			if entry.Title == "" || len(entry.Title) > MaxEntryTitleChars {
				return fmt.Errorf("%w: invalid %s title", ErrInvalid, name)
			}
			if len(entry.Subtitle) > MaxEntrySubtitleChars || len(entry.Dates) > MaxEntryDatesChars {
				return fmt.Errorf("%w: invalid %s subtitle or dates", ErrInvalid, name)
			}
			if len(entry.Details) > MaxDetailsPerEntry {
				return fmt.Errorf("%w: too many %s details", ErrInvalid, name)
			}
			for _, detail := range entry.Details {
				if detail == "" || len(detail) > MaxDetailChars {
					return fmt.Errorf("%w: invalid %s detail", ErrInvalid, name)
				}
			}
		}
	}
	if len(s.Skills) > MaxSkills {
		return fmt.Errorf("%w: too many skills", ErrInvalid)
	}
	for _, skill := range s.Skills {
		if skill == "" || len(skill) > MaxSkillChars {
			return fmt.Errorf("%w: invalid skill", ErrInvalid)
		}
	}
	if len(s.Other) > MaxOtherLines {
		return fmt.Errorf("%w: too many unparsed lines", ErrInvalid)
	}
	for _, line := range s.Other {
		if line == "" || len(line) > MaxLineChars {
			return fmt.Errorf("%w: invalid unparsed line", ErrInvalid)
		}
	}
	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(encoded) > MaxSectionsBytes {
		return ErrTooLarge
	}
	return nil
}

// ExtractInput is the wire shape for POST /api/resume/extract. Text is the
// pasted content or the decoded bytes of a .txt/.md file; file_name is
// optional metadata used only to check the extension. No file is read here.
type ExtractInput struct {
	Text     string `json:"text"`
	FileName string `json:"file_name,omitempty"`
}

// Master is the single reviewed résumé of one owner. It deliberately has no
// internal id: the owner key is storage-only and the API address is the owner
// scope itself.
type Master struct {
	Sections  Sections `json:"sections"`
	UpdatedAt string   `json:"updated_at"`
}

// Attachment is metadata the caller already has. No bytes are stored, opened
// or parsed in this increment.
type Attachment struct {
	FileName    string `json:"file_name"`
	SizeBytes   int64  `json:"size_bytes"`
	ContentType string `json:"content_type"`
}

// EvidenceInput is the full, validated shape of one library item.
type EvidenceInput struct {
	Type        string      `json:"type"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Dates       string      `json:"dates"`
	Skills      []string    `json:"skills"`
	Link        string      `json:"link"`
	Attachment  *Attachment `json:"attachment,omitempty"`
}

// EvidenceItem is a stored library item. OwnerID is storage-only and is never
// serialized; ID is a stable item reference for later review/linking.
type EvidenceItem struct {
	ID          string      `json:"id"`
	Type        string      `json:"type"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Dates       string      `json:"dates"`
	Skills      []string    `json:"skills"`
	Link        string      `json:"link"`
	Attachment  *Attachment `json:"attachment,omitempty"`
	CreatedAt   string      `json:"created_at"`
	UpdatedAt   string      `json:"updated_at"`
	OwnerID     string      `json:"-"`
}

// EvidencePatch uses pointers so an absent key means unchanged. Attachment is
// raw JSON: absent means unchanged, the literal null clears it.
type EvidencePatch struct {
	Type        *string          `json:"type,omitempty"`
	Title       *string          `json:"title,omitempty"`
	Description *string          `json:"description,omitempty"`
	Dates       *string          `json:"dates,omitempty"`
	Skills      *[]string        `json:"skills,omitempty"`
	Link        *string          `json:"link,omitempty"`
	Attachment  *json.RawMessage `json:"attachment,omitempty"`
}

// Apply merges a patch into the current value and validates the result. The
// store re-validates as well, so a direct caller cannot bypass the bounds.
func (p EvidencePatch) Apply(current EvidenceInput) (EvidenceInput, error) {
	next := current
	if p.Type != nil {
		next.Type = *p.Type
	}
	if p.Title != nil {
		next.Title = *p.Title
	}
	if p.Description != nil {
		next.Description = *p.Description
	}
	if p.Dates != nil {
		next.Dates = *p.Dates
	}
	if p.Skills != nil {
		next.Skills = append([]string(nil), (*p.Skills)...)
	}
	if p.Link != nil {
		next.Link = *p.Link
	}
	if p.Attachment != nil {
		if string(*p.Attachment) == "null" {
			next.Attachment = nil
		} else {
			var attachment Attachment
			decoder := json.NewDecoder(strings.NewReader(string(*p.Attachment)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&attachment); err != nil {
				return EvidenceInput{}, fmt.Errorf("%w: invalid attachment", ErrInvalid)
			}
			next.Attachment = &attachment
		}
	}
	next = next.Normalize()
	if err := next.Valid(); err != nil {
		return EvidenceInput{}, err
	}
	return next, nil
}

func (in EvidenceInput) Normalize() EvidenceInput {
	in.Type = cleanField(in.Type)
	in.Title = cleanField(in.Title)
	in.Description = cleanField(in.Description)
	in.Dates = cleanField(in.Dates)
	in.Link = cleanField(in.Link)
	in.Skills = normalizeStrings(in.Skills)
	seen := make(map[string]bool, len(in.Skills))
	unique := make([]string, 0, len(in.Skills))
	for _, skill := range in.Skills {
		if !seen[skill] {
			seen[skill] = true
			unique = append(unique, skill)
		}
	}
	in.Skills = unique
	if in.Attachment != nil {
		attachment := *in.Attachment
		attachment.FileName = cleanField(attachment.FileName)
		attachment.ContentType = cleanField(attachment.ContentType)
		in.Attachment = &attachment
	}
	return in
}

func (in EvidenceInput) Valid() error {
	switch in.Type {
	case EvidenceTypeProject, EvidenceTypeInternship, EvidenceTypeCoursework,
		EvidenceTypeCertification, EvidenceTypeOther:
	default:
		return fmt.Errorf("%w: invalid evidence type", ErrInvalid)
	}
	if in.Title == "" || len(in.Title) > MaxTitleChars {
		return fmt.Errorf("%w: invalid evidence title", ErrInvalid)
	}
	if len(in.Description) > MaxDescriptionChars || len(in.Dates) > MaxDatesChars {
		return fmt.Errorf("%w: evidence description or dates too long", ErrInvalid)
	}
	if len(in.Skills) > MaxTags {
		return fmt.Errorf("%w: too many evidence tags", ErrInvalid)
	}
	for _, skill := range in.Skills {
		if skill == "" || len(skill) > MaxSkillChars {
			return fmt.Errorf("%w: invalid evidence tag", ErrInvalid)
		}
	}
	if err := validLink(in.Link); err != nil {
		return err
	}
	if in.Attachment != nil {
		attachment := *in.Attachment
		if attachment.FileName == "" || len(attachment.FileName) > MaxAttachmentNameChars ||
			strings.ContainsAny(attachment.FileName, `/\`) {
			return fmt.Errorf("%w: invalid attachment filename", ErrInvalid)
		}
		if attachment.SizeBytes < 1 || attachment.SizeBytes > MaxAttachmentBytes {
			return fmt.Errorf("%w: invalid attachment size", ErrInvalid)
		}
		if len(attachment.ContentType) < 3 || len(attachment.ContentType) > MaxAttachmentTypeChars ||
			!validContentType(attachment.ContentType) {
			return fmt.Errorf("%w: invalid attachment content type", ErrInvalid)
		}
	}
	return nil
}

func validLink(link string) error {
	if link == "" {
		return nil
	}
	if len(link) > MaxLinkChars || strings.IndexFunc(link, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: invalid link", ErrInvalid)
	}
	parsed, err := url.Parse(link)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") {
		return fmt.Errorf("%w: link must be an absolute http(s) URL", ErrInvalid)
	}
	return nil
}

// validContentType accepts only a bare type/subtype token. Parameters and
// whitespace are metadata, not needed to describe an attachment here.
func validContentType(value string) bool {
	parts := strings.Split(value, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	for _, part := range parts {
		for _, r := range part {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("!#$&^_.+-", r) {
				continue
			}
			return false
		}
	}
	return true
}

// cleanField trims and removes control characters, including NUL and escape
// sequences. It never rewrites the meaning of visible text.
func cleanField(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value))
}

func validText(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("%w: text must be valid UTF-8", ErrInvalid)
	}
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	if len(value) > MaxExtractBytes {
		return "", ErrTooLarge
	}
	return value, nil
}
