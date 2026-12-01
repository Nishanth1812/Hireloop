package resume

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type DecidedSuggestion struct {
	Suggestion     Suggestion
	Decision       string
	EditedProposed string
}

func ApplyTailoringSuggestions(master Sections, suggestions []DecidedSuggestion) (Sections, error) {
	master = master.Normalize()
	if err := master.Valid(); err != nil {
		return Sections{}, err
	}
	raw, err := json.Marshal(master)
	if err != nil {
		return Sections{}, err
	}
	var result Sections
	if err := json.Unmarshal(raw, &result); err != nil {
		return Sections{}, err
	}
	for _, choice := range suggestions {
		if choice.Decision == "rejected" {
			continue
		}
		proposed := choice.Suggestion.Proposed
		switch choice.Decision {
		case "accepted":
			if choice.EditedProposed != "" {
				return Sections{}, ErrInvalid
			}
		case "edited":
			proposed = choice.EditedProposed
		default:
			return Sections{}, ErrInvalid
		}
		if !safeSuggestionText(proposed, 1000, true) {
			return Sections{}, ErrInvalid
		}
		suggestion := choice.Suggestion
		suggestion.Proposed = proposed
		if err := applyTailoringSuggestion(&result, suggestion); err != nil {
			return Sections{}, err
		}
	}
	result = result.Normalize()
	if err := result.Valid(); err != nil {
		return Sections{}, err
	}
	return result, nil
}

func applyTailoringSuggestion(sections *Sections, suggestion Suggestion) error {
	switch suggestion.Type {
	case SuggestRewriteBullet:
		for _, ref := range suggestion.EvidenceRefs {
			if ref == "summary" {
				if strings.Contains(sections.Summary, suggestion.Original) {
					sections.Summary = strings.Replace(sections.Summary, suggestion.Original, suggestion.Proposed, 1)
					return nil
				}
				continue
			}
			if replaceMasterLocator(sections, ref, suggestion.Original, suggestion.Proposed) {
				return nil
			}
		}
		return ErrConflict
	case SuggestReorder:
		if suggestion.Proposed != suggestion.Original {
			return ErrInvalid
		}
		for _, ref := range suggestion.EvidenceRefs {
			if moveMasterLocatorToFront(sections, ref, suggestion.Section, suggestion.Original) {
				return nil
			}
		}
		return ErrConflict
	case SuggestAddSkill:
		if suggestion.Section != "skills" {
			return ErrInvalid
		}
		if !containsString(sections.Skills, suggestion.Proposed) {
			sections.Skills = append(sections.Skills, suggestion.Proposed)
		}
	case SuggestAddProject:
		if suggestion.Section != "projects" {
			return ErrInvalid
		}
		sections.Projects = append(sections.Projects, Entry{Title: suggestion.Proposed, Details: []string{}})
	case SuggestAddBullet:
		return appendTailoredBullet(sections, suggestion)
	default:
		return ErrInvalid
	}
	return nil
}

func replaceMasterLocator(sections *Sections, ref, original, proposed string) bool {
	if simple := simpleLocatorPattern.FindStringSubmatch(ref); simple != nil {
		index, err := strconv.Atoi(simple[2])
		if err != nil {
			return false
		}
		values := &sections.Skills
		if simple[1] == "other" {
			values = &sections.Other
		}
		if index >= len(*values) || !strings.Contains((*values)[index], original) {
			return false
		}
		(*values)[index] = strings.Replace((*values)[index], original, proposed, 1)
		return true
	}
	match := locatorPattern.FindStringSubmatch(ref)
	if match == nil {
		return false
	}
	entries := entrySection(sections, match[1])
	index, err := strconv.Atoi(match[2])
	if err != nil || index >= len(*entries) {
		return false
	}
	entry := &(*entries)[index]
	var target *string
	switch match[3] {
	case "title":
		target = &entry.Title
	case "subtitle":
		target = &entry.Subtitle
	case "dates":
		target = &entry.Dates
	default:
		detail, err := strconv.Atoi(match[4])
		if err != nil || detail >= len(entry.Details) {
			return false
		}
		target = &entry.Details[detail]
	}
	if !strings.Contains(*target, original) {
		return false
	}
	*target = strings.Replace(*target, original, proposed, 1)
	return true
}

func moveMasterLocatorToFront(sections *Sections, ref, section, original string) bool {
	if simple := simpleLocatorPattern.FindStringSubmatch(ref); simple != nil {
		if simple[1] != section {
			return false
		}
		index, err := strconv.Atoi(simple[2])
		if err != nil {
			return false
		}
		values := &sections.Skills
		if simple[1] == "other" {
			values = &sections.Other
		}
		if index >= len(*values) || (*values)[index] != original {
			return false
		}
		value := (*values)[index]
		copy((*values)[1:index+1], (*values)[:index])
		(*values)[0] = value
		return true
	}
	match := locatorPattern.FindStringSubmatch(ref)
	if match == nil || match[1] != section {
		return false
	}
	entries := entrySection(sections, match[1])
	index, err := strconv.Atoi(match[2])
	if err != nil || index >= len(*entries) {
		return false
	}
	entry := &(*entries)[index]
	if match[3] == "details["+match[4]+"]" {
		detail, err := strconv.Atoi(match[4])
		if err != nil || detail >= len(entry.Details) || entry.Details[detail] != original {
			return false
		}
		value := entry.Details[detail]
		copy(entry.Details[1:detail+1], entry.Details[:detail])
		entry.Details[0] = value
		return true
	}
	if !strings.Contains(masterEntryField(entry, match[3]), original) {
		return false
	}
	value := (*entries)[index]
	copy((*entries)[1:index+1], (*entries)[:index])
	(*entries)[0] = value
	return true
}

func masterEntryField(entry *Entry, field string) string {
	switch field {
	case "title":
		return entry.Title
	case "subtitle":
		return entry.Subtitle
	case "dates":
		return entry.Dates
	default:
		return ""
	}
}

func entrySection(sections *Sections, name string) *[]Entry {
	switch name {
	case "experience":
		return &sections.Experience
	case "education":
		return &sections.Education
	case "projects":
		return &sections.Projects
	case "certifications":
		return &sections.Certifications
	default:
		return nil
	}
}

func appendTailoredBullet(sections *Sections, suggestion Suggestion) error {
	switch suggestion.Section {
	case "summary":
		if sections.Summary == "" {
			sections.Summary = suggestion.Proposed
		} else {
			sections.Summary += "\n" + suggestion.Proposed
		}
	case "skills":
		if !containsString(sections.Skills, suggestion.Proposed) {
			sections.Skills = append(sections.Skills, suggestion.Proposed)
		}
	case "other":
		sections.Other = append(sections.Other, suggestion.Proposed)
	case "experience", "education", "projects", "certifications":
		entries := entrySection(sections, suggestion.Section)
		for _, ref := range suggestion.EvidenceRefs {
			match := locatorPattern.FindStringSubmatch(ref)
			if match == nil || match[1] != suggestion.Section {
				continue
			}
			index, err := strconv.Atoi(match[2])
			if err == nil && index < len(*entries) {
				(*entries)[index].Details = append((*entries)[index].Details, suggestion.Proposed)
				return nil
			}
		}
		*entries = append(*entries, Entry{Title: suggestion.Proposed, Details: []string{}})
	default:
		return ErrInvalid
	}
	return nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func RenderTailoredMarkdown(sections Sections) (string, error) {
	sections = sections.Normalize()
	if err := sections.Valid(); err != nil {
		return "", err
	}
	parts := []string{"# Résumé"}
	if sections.Summary != "" {
		parts = append(parts, "## Summary\n"+sections.Summary)
	}
	for _, item := range []struct {
		title string
		items []Entry
	}{{"Experience", sections.Experience}, {"Education", sections.Education}, {"Projects", sections.Projects}, {"Certifications", sections.Certifications}} {
		if len(item.items) == 0 {
			continue
		}
		var body strings.Builder
		body.WriteString("## " + item.title)
		for _, entry := range item.items {
			body.WriteString("\n### " + entry.Title)
			if entry.Subtitle != "" || entry.Dates != "" {
				body.WriteByte('\n')
				body.WriteString(entry.Subtitle)
				if entry.Subtitle != "" && entry.Dates != "" {
					body.WriteString(" — ")
				}
				body.WriteString(entry.Dates)
			}
			for _, detail := range entry.Details {
				body.WriteString("\n- " + detail)
			}
		}
		parts = append(parts, body.String())
	}
	for _, item := range []struct {
		title  string
		values []string
	}{{"Skills", sections.Skills}, {"Other", sections.Other}} {
		if len(item.values) == 0 {
			continue
		}
		var body bytes.Buffer
		body.WriteString("## " + item.title)
		for _, value := range item.values {
			fmt.Fprintf(&body, "\n- %s", value)
		}
		parts = append(parts, body.String())
	}
	return strings.Join(parts, "\n\n") + "\n", nil
}
