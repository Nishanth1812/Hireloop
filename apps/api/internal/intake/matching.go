package intake

import (
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Deterministic matching. Every signal below is computed only from the bounded
// evidence already captured and applications already owned by the same person.
// There is no model, no network call and no inferred fact: a missing signal is
// simply absent, and an uncertain result is surfaced as ambiguous for a human.
//
// Nothing in this file writes a stage, deadline, event or task. The result is a
// draft a reviewer must confirm before any critical state changes.

const (
	ConfidenceHigh      = "high"
	ConfidenceAmbiguous = "ambiguous"
	ConfidenceNone      = "none"

	KindMatch = "match"
	KindNew   = "new"

	SignalRequisition      = "requisition_id"
	SignalJobURL           = "job_url"
	SignalCompanyDomain    = "company_domain"
	SignalCompanyName      = "company_name"
	SignalTitle            = "title"
	SignalApplicationEmail = "application_email"
	SignalTemporal         = "temporal_proximity"

	EventInterview     = "interview"
	EventOffer         = "offer"
	EventRejection     = "rejection"
	EventReschedule    = "reschedule"
	EventCancellation  = "cancellation"
	EventUpdate        = "update"
)

// Candidate is the only application data matching needs. It is supplied by an
// owner-scoped query; no value here can be chosen by the request body.
type Candidate struct {
	ID               string
	Company          string
	Role             string
	URL              string
	JobID            string
	ApplicationEmail string
	AppliedOn        string
}

// Signal is a labelled fact that connects evidence to one application. Detail
// holds only the matching value, never the surrounding message text.
type Signal struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// Match is one candidate and the evidence-derived reasons it was suggested.
type Match struct {
	ApplicationID string   `json:"application_id"`
	Signals       []Signal `json:"signals"`
}

// Deadline is the bounded deadline shape shared with the tasks module. It is
// never inferred: only an explicit date found in the evidence text becomes a
// date-only deadline, and an exact instant always requires an explicit edit.
type Deadline struct {
	Precision    string `json:"due_precision"`
	Date         string `json:"due_date"`
	Local        string `json:"due_local"`
	TimeZone     string `json:"time_zone"`
	ReminderZone string `json:"reminder_zone"`
}

// Draft is the pre-persistence proposal. Confidence is a label derived from
// the rules in BuildDraft, not a fabricated probability.
type Draft struct {
	Kind       string
	Confidence string
	EventType  string
	Title      string
	Reason     string
	Deadline   Deadline
	Matches    []Match
}

var (
	urlPattern = regexp.MustCompile(`(?i)https?://[^\s<>"'()]+`)
	isoDate    = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	monthDate  = regexp.MustCompile(`(?i)\b(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\s+\d{1,2},?\s+\d{4}\b`)
	dayMonth   = regexp.MustCompile(`(?i)\b\d{1,2}\s+(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\s+\d{4}\b`)
)

var dateLayouts = []string{
	"2006-01-02",
	"January 2, 2006", "Jan 2, 2006", "January 2 2006", "Jan 2 2006",
	"2 January 2006", "2 Jan 2006",
}

// BuildDraft derives one proposal from evidence and the owner's applications.
// It is pure: the same inputs always produce the same draft.
func BuildDraft(evidence Evidence, candidates []Candidate) Draft {
	text := strings.ToLower(strings.TrimSpace(evidence.Subject + "\n" + evidence.Excerpt))
	matches := make([]Match, 0, len(candidates))
	for _, candidate := range candidates {
		signals := signalsFor(evidence, text, candidate)
		if len(signals) == 0 {
			continue
		}
		matches = append(matches, Match{ApplicationID: candidate.ID, Signals: signals})
	}
	// Stable ordering: exact signals first, then more signals, then id. An
	// ambiguous proposal therefore presents candidates in a repeatable order.
	sort.Slice(matches, func(i, j int) bool {
		strongI, strongJ := strongCount(matches[i].Signals), strongCount(matches[j].Signals)
		if strongI != strongJ {
			return strongI > strongJ
		}
		if len(matches[i].Signals) != len(matches[j].Signals) {
			return len(matches[i].Signals) > len(matches[j].Signals)
		}
		return matches[i].ApplicationID < matches[j].ApplicationID
	})

	draft := Draft{
		EventType: detectEvent(text),
		Deadline:  detectDeadline(text),
		Matches:   matches,
	}
	draft.Title = defaultTitle(draft.EventType)
	byID := make(map[string]Candidate, len(candidates))
	for _, candidate := range candidates {
		byID[candidate.ID] = candidate
	}

	switch {
	case len(matches) == 0:
		draft.Kind, draft.Confidence = KindNew, ConfidenceNone
		draft.Reason = "No owner-scoped application shared a requisition ID, job URL, company, title, application email or a date near the capture. Supply a company and role before a saved application can be created."
	case len(matches) == 1 && strongCount(matches[0].Signals) > 0:
		draft.Kind, draft.Confidence = KindMatch, ConfidenceHigh
		draft.Reason = "One owner-scoped application matched an exact signal: " + describe(matches[0].Signals) + "."
	default:
		draft.Kind, draft.Confidence = KindMatch, ConfidenceAmbiguous
		draft.Reason = describeAmbiguity(matches, byID)
	}
	draft.Reason = truncateBytes(draft.Reason, 1000)
	return draft
}

func strongCount(signals []Signal) int {
	count := 0
	for _, signal := range signals {
		if signal.Name == SignalRequisition || signal.Name == SignalJobURL {
			count++
		}
	}
	return count
}

func signalsFor(evidence Evidence, text string, candidate Candidate) []Signal {
	signals := []Signal{}
	if id := strings.TrimSpace(candidate.JobID); len(id) >= 3 && containsFold(text, id) {
		signals = append(signals, Signal{Name: SignalRequisition, Detail: truncateBytes(id, 120)})
	}
	normalizedEvidenceURLs := map[string]bool{}
	for _, raw := range urlPattern.FindAllString(evidence.Subject+" "+evidence.Excerpt, -1) {
		if normalized := normalizeJobURL(raw); normalized != "" {
			normalizedEvidenceURLs[normalized] = true
		}
	}
	if normalized := normalizeJobURL(candidate.URL); normalized != "" && normalizedEvidenceURLs[normalized] {
		signals = append(signals, Signal{Name: SignalJobURL, Detail: truncateBytes(normalized, 120)})
	}

	domains := evidenceDomains(evidence)
	for domain := range domains {
		candidateHost := urlHost(candidate.URL)
		if candidateHost != "" && candidateHost == domain {
			signals = append(signals, Signal{Name: SignalCompanyDomain, Detail: truncateBytes(domain, 120)})
			break
		}
	}
	if company := strings.TrimSpace(candidate.Company); len(company) >= 4 && containsFold(text, company) {
		signals = append(signals, Signal{Name: SignalCompanyName, Detail: truncateBytes(company, 120)})
	}
	if role := strings.TrimSpace(candidate.Role); len(role) >= 4 && containsFold(text, role) {
		signals = append(signals, Signal{Name: SignalTitle, Detail: truncateBytes(role, 120)})
	}
	if email := strings.TrimSpace(candidate.ApplicationEmail); len(email) >= 5 && containsFold(text, email) {
		signals = append(signals, Signal{Name: SignalApplicationEmail, Detail: truncateBytes(email, 120)})
	}
	if evidenceDate, ok := evidenceDateOf(evidence); ok {
		if applied, err := time.Parse("2006-01-02", candidate.AppliedOn); err == nil {
			days := evidenceDate.Sub(applied).Hours() / 24
			if days < 0 {
				days = -days
			}
			if days <= 30 {
				signals = append(signals, Signal{
					Name:   SignalTemporal,
					Detail: fmt.Sprintf("within %d day(s) of the application date", int(days)),
				})
			}
		}
	}
	return signals
}

func containsFold(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func urlHost(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	return strings.TrimPrefix(host, "www.")
}

// normalizeJobURL is intentionally conservative: scheme and host case, a
// leading www., the trailing slash and common tracking parameters are dropped.
// Everything else is kept so two genuinely different postings never collapse.
func normalizeJobURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return ""
	}
	host := urlHost(raw)
	path := strings.Trim(strings.ToLower(parsed.EscapedPath()), "/")
	query := parsed.Query()
	for _, key := range []string{"utm_source", "utm_medium", "utm_campaign", "utm_term", "utm_content", "fbclid", "gclid"} {
		query.Del(key)
	}
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	builder.WriteString(host)
	if path != "" {
		builder.WriteString("/")
		builder.WriteString(path)
	}
	for _, key := range keys {
		builder.WriteString("?")
		builder.WriteString(strings.ToLower(key))
		builder.WriteString("=")
		builder.WriteString(strings.ToLower(query.Get(key)))
	}
	return builder.String()
}

func evidenceDomains(evidence Evidence) map[string]bool {
	domains := map[string]bool{}
	if address, err := mail.ParseAddress(evidence.FromAddress); err == nil {
		if at := strings.LastIndexByte(address.Address, '@'); at >= 0 && at < len(address.Address)-1 {
			domains[strings.ToLower(address.Address[at+1:])] = true
		}
	}
	for _, raw := range urlPattern.FindAllString(evidence.Subject+" "+evidence.Excerpt, -1) {
		if host := urlHost(raw); host != "" {
			domains[host] = true
		}
	}
	return domains
}

// evidenceDateOf prefers a parseable Date header and falls back to the capture
// time. An unparseable header is ignored, never guessed at.
func evidenceDateOf(evidence Evidence) (time.Time, bool) {
	if raw := strings.TrimSpace(evidence.DateHeader); raw != "" {
		if parsed, err := mail.ParseDate(raw); err == nil {
			return parsed.UTC().Truncate(24 * time.Hour), true
		}
	}
	if parsed, err := time.Parse(time.RFC3339, evidence.CreatedAt); err == nil {
		return parsed.UTC().Truncate(24 * time.Hour), true
	}
	return time.Time{}, false
}

var eventRules = []struct {
	event string
	words []string
}{
	{EventCancellation, []string{"cancel"}},
	{EventReschedule, []string{"reschedul", "move my interview", "move the interview"}},
	{EventOffer, []string{"offer"}},
	{EventRejection, []string{"reject", "not moving forward", "unfortunately"}},
	{EventInterview, []string{"interview", "slot", "meeting", "call"}},
}

func detectEvent(text string) string {
	for _, rule := range eventRules {
		for _, word := range rule.words {
			if strings.Contains(text, word) {
				return rule.event
			}
		}
	}
	return EventUpdate
}

var defaultTitles = map[string]string{
	EventInterview:    "Review interview update",
	EventOffer:        "Review offer update",
	EventRejection:    "Review rejection update",
	EventReschedule:   "Review reschedule update",
	EventCancellation: "Review cancellation update",
	EventUpdate:       "Review captured update",
}

func defaultTitle(eventType string) string {
	if title := defaultTitles[eventType]; title != "" {
		return title
	}
	return defaultTitles[EventUpdate]
}

// detectDeadline accepts only an explicit calendar date in the subject or the
// sanitized body. Relative words ("tomorrow", "Tuesday") and header dates do
// not become deadlines. Two or more explicit dates are left for the reviewer
// rather than picking one at random. No time or zone is ever inferred.
func detectDeadline(text string) Deadline {
	found := map[string]bool{}
	matches := append(isoDate.FindAllString(text, -1), monthDate.FindAllString(text, -1)...)
	matches = append(matches, dayMonth.FindAllString(text, -1)...)
	for _, candidate := range matches {
		clean := strings.Trim(strings.TrimSpace(candidate), ".,;:")
		for _, layout := range dateLayouts {
			if parsed, err := time.Parse(layout, clean); err == nil {
				found[parsed.Format("2006-01-02")] = true
				break
			}
		}
	}
	if len(found) != 1 {
		return Deadline{Precision: "none"}
	}
	date := ""
	for value := range found {
		date = value
	}
	return Deadline{Precision: "date", Date: date}
}

func describe(signals []Signal) string {
	parts := make([]string, 0, len(signals))
	for _, signal := range signals {
		parts = append(parts, signal.Name+"="+signal.Detail)
	}
	return strings.Join(parts, ", ")
}

func describeAmbiguity(matches []Match, candidates map[string]Candidate) string {
	var builder strings.Builder
	strong := 0
	for _, match := range matches {
		strong += strongCount(match.Signals)
		candidate := candidates[match.ApplicationID]
		label := candidate.Role + " at " + candidate.Company
		if strings.TrimSpace(label) == " at " {
			label = match.ApplicationID
		}
		builder.WriteString(label)
		builder.WriteString(" (")
		builder.WriteString(describe(match.Signals))
		builder.WriteString("); ")
	}
	prefix := "Several owner-scoped applications matched weak signals; choose explicitly. "
	if strong > 0 {
		prefix = "Several owner-scoped applications matched, so no single application can be assumed. "
	}
	return truncateBytes(prefix+builder.String(), 1000)
}
