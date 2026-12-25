package intake

import (
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

	EventInterview    = "interview"
	EventOffer        = "offer"
	EventRejection    = "rejection"
	EventReschedule   = "reschedule"
	EventCancellation = "cancellation"
	EventUpdate       = "update"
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
	// UpdateOldDate is the earlier explicit date in a "from A to B" reschedule
	// text. It is evidence already present in the message, never an inference.
	// It is carried into the reason only; no new deadline is invented from it.
	UpdateOldDate string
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
	body := newestMessageText(evidence.Excerpt)
	if note, from, forwarded := forwardedMessage(evidence.Subject, evidence.Excerpt); forwarded != "" {
		body = note
		if detectEvent(strings.ToLower(note)) == EventUpdate && len(explicitDates(note)) == 0 {
			// The user forwarded someone else's message and added nothing that
			// describes an update, so the forwarded message is the evidence.
			body = strings.TrimSpace(note + "\n" + forwarded)
			if from != "" {
				evidence.FromAddress = from
			}
		}
	}
	text := strings.ToLower(strings.TrimSpace(evidence.Subject + "\n" + body))
	// Bulk-mail footers are trust markers, so they are checked on the full
	// message; the wording of the newest message alone is not enough for them.
	// A host that embeds a candidate's own domain, or carries a candidate's
	// brand label on a different registrable domain, is a lookalike-domain
	// marker: the claimed company and the sender/link domain disagree.
	untrusted := isUntrustedMail(evidence, text) || hasBulkFooter(strings.ToLower(evidence.Subject+"\n"+evidence.Excerpt)) ||
		isApplicationSolicitation(text) || hasLookalikeDomain(evidence, text, candidates)
	facts := factsOf(evidence, text)
	matches := make([]Match, 0, len(candidates))
	byID := make(map[string]Candidate, len(candidates))
	for _, candidate := range candidates {
		byID[candidate.ID] = candidate
	}
	for _, candidate := range candidates {
		signals := signalsFor(facts, candidate, untrusted)
		if len(signals) == 0 {
			continue
		}
		matches = append(matches, Match{ApplicationID: candidate.ID, Signals: signals})
	}
	matches = preferSpecificMatches(matches, byID)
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

	eventType := detectEvent(text)
	deadline := detectDeadline(text)
	if untrusted {
		eventType = EventUpdate
	}
	oldDate := ""
	switch eventType {
	case EventReschedule:
		// A reschedule may name both the old and the new date. Only the date
		// following an explicit "to" becomes the new deadline; everything else
		// is left for the reviewer to choose.
		deadline, oldDate = detectReschedule(text)
	case EventCancellation:
		// Cancellation closes an existing task. A date in the message is not a
		// new deadline and must never create one.
		deadline = Deadline{Precision: "none"}
	}
	draft := Draft{
		EventType:     eventType,
		Deadline:      deadline,
		Matches:       matches,
		UpdateOldDate: oldDate,
	}
	draft.Title = defaultTitle(draft.EventType)
	switch {
	case len(matches) == 0:
		draft.Kind, draft.Confidence = KindNew, ConfidenceNone
		draft.Reason = "No owner-scoped application shared a requisition ID, job URL, company, title or application email. Supply a company and role before a saved application can be created."
	case len(matches) == 1 && !untrusted && (strongCount(matches[0].Signals) > 0 || roleDisambiguates(matches[0], candidates, byID)):
		draft.Kind, draft.Confidence = KindMatch, ConfidenceHigh
		draft.Reason = "One owner-scoped application matched an exact signal: " + describe(matches[0].Signals) + "."
	default:
		draft.Kind, draft.Confidence = KindMatch, ConfidenceAmbiguous
		draft.Reason = describeAmbiguity(matches, byID)
	}
	draft.Reason = appendUpdateReason(draft)
	draft.Reason = truncateBytes(draft.Reason, 1000)
	return draft
}

// appendUpdateReason states the proposed action and its source in plain words.
// It names only dates that were written explicitly in the evidence or read from
// an existing task; it never supplies a time, zone or stage change.
func appendUpdateReason(draft Draft) string {
	switch draft.EventType {
	case EventReschedule:
		if draft.Deadline.Precision != "date" {
			return draft.Reason + " No single unambiguous new date was found in this update; choose the new deadline explicitly before approving."
		}
		if draft.UpdateOldDate != "" {
			return draft.Reason + " This update says move from " + draft.UpdateOldDate + " to " + draft.Deadline.Date +
				"; the date after \"to\" is proposed as the new deadline."
		}
		return draft.Reason + " This update explicitly states " + draft.Deadline.Date + " as the new deadline."
	case EventCancellation:
		return draft.Reason + " Cancellation would close the linked task and suppress its unsent reminders; it creates no new deadline."
	default:
		return draft.Reason
	}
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

// evidenceFacts holds what the matcher reads from the message, parsed once and
// compared with every candidate.
type evidenceFacts struct {
	text    string
	urls    map[string]bool
	domains map[string]bool
	date    time.Time
	hasDate bool
}

func factsOf(evidence Evidence, text string) evidenceFacts {
	facts := evidenceFacts{text: text, urls: map[string]bool{}, domains: evidenceDomains(evidence, text)}
	for _, raw := range urlPattern.FindAllString(text, -1) {
		// Sentence punctuation after a link in free text is not part of it; a
		// stored application URL is compared exactly as saved.
		if normalized := normalizeJobURL(strings.TrimRight(raw, ".,;:!?")); normalized != "" {
			facts.urls[normalized] = true
		}
	}
	facts.date, facts.hasDate = evidenceDateOf(evidence)
	return facts
}

func signalsFor(facts evidenceFacts, candidate Candidate, untrusted bool) []Signal {
	signals := []Signal{}
	if id := strings.TrimSpace(candidate.JobID); !untrusted && len(id) >= 3 && containsIdentifier(facts.text, id) {
		signals = append(signals, Signal{Name: SignalRequisition, Detail: truncateBytes(id, 120)})
	}
	if !untrusted && len(facts.urls) > 0 {
		if normalized := normalizeJobURL(candidate.URL); normalized != "" && facts.urls[normalized] {
			signals = append(signals, Signal{Name: SignalJobURL, Detail: truncateBytes(normalized, 120)})
		}
	}
	if host := urlHost(candidate.URL); host != "" && facts.domains[host] {
		signals = append(signals, Signal{Name: SignalCompanyDomain, Detail: truncateBytes(host, 120)})
	}
	if company := strings.TrimSpace(candidate.Company); len(company) >= 4 && containsFold(facts.text, company) {
		signals = append(signals, Signal{Name: SignalCompanyName, Detail: truncateBytes(company, 120)})
	}
	if role := strings.TrimSpace(candidate.Role); len(role) >= 4 && containsFold(facts.text, role) {
		signals = append(signals, Signal{Name: SignalTitle, Detail: truncateBytes(role, 120)})
	}
	if email := strings.TrimSpace(candidate.ApplicationEmail); len(email) >= 5 && containsFold(facts.text, email) {
		signals = append(signals, Signal{Name: SignalApplicationEmail, Detail: truncateBytes(email, 120)})
	}
	// A nearby date supports another signal but is never one by itself: every
	// recent application would otherwise look like a match for any email.
	if facts.hasDate && len(signals) > 0 {
		if applied, err := time.Parse("2006-01-02", candidate.AppliedOn); err == nil {
			days := facts.date.Sub(applied).Hours() / 24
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

func containsIdentifier(text, identifier string) bool {
	text, identifier = strings.ToLower(text), strings.ToLower(strings.TrimSpace(identifier))
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], identifier)
		if index < 0 {
			return false
		}
		start, end := offset+index, offset+index+len(identifier)
		leftOK, rightOK := true, true
		if start > 0 {
			previous, _ := utf8.DecodeLastRuneInString(text[:start])
			leftOK = !unicode.IsLetter(previous) && !unicode.IsNumber(previous)
		}
		if end < len(text) {
			next, _ := utf8.DecodeRuneInString(text[end:])
			rightOK = !unicode.IsLetter(next) && !unicode.IsNumber(next)
		}
		if leftOK && rightOK {
			return true
		}
		offset = end
	}
	return false
}

func preferSpecificMatches(matches []Match, candidates map[string]Candidate) []Match {
	strongMatches := make([]Match, 0, len(matches))
	for _, match := range matches {
		if strongCount(match.Signals) > 0 {
			strongMatches = append(strongMatches, match)
		}
	}
	if len(strongMatches) > 0 {
		return strongMatches
	}

	bestRoleLength := 0
	for _, match := range matches {
		for _, signal := range match.Signals {
			if signal.Name == SignalTitle && len(signal.Detail) > bestRoleLength {
				bestRoleLength = len(signal.Detail)
			}
		}
	}
	if bestRoleLength == 0 {
		return matches
	}

	roleMatches := make([]Match, 0, len(matches))
	for _, match := range matches {
		for _, signal := range match.Signals {
			if signal.Name == SignalTitle && len(signal.Detail) == bestRoleLength {
				roleMatches = append(roleMatches, match)
				break
			}
		}
	}
	if len(roleMatches) != 1 {
		return matches
	}

	selected := roleMatches[0]
	filtered := []Match{selected}
	for _, match := range matches {
		if match.ApplicationID == selected.ApplicationID {
			continue
		}
		if !sameCompany(candidates[selected.ApplicationID], candidates[match.ApplicationID]) {
			filtered = append(filtered, match)
		}
	}
	return filtered
}

func roleDisambiguates(match Match, all []Candidate, byID map[string]Candidate) bool {
	hasRole := false
	for _, signal := range match.Signals {
		if signal.Name == SignalTitle {
			hasRole = true
			break
		}
	}
	if !hasRole {
		return false
	}
	selected := byID[match.ApplicationID]
	for _, candidate := range all {
		if candidate.ID != selected.ID && sameCompany(selected, candidate) && !strings.EqualFold(strings.TrimSpace(selected.Role), strings.TrimSpace(candidate.Role)) {
			return true
		}
	}
	return false
}

func sameCompany(a, b Candidate) bool {
	companyA := strings.ToLower(strings.Join(strings.Fields(a.Company), " "))
	companyB := strings.ToLower(strings.Join(strings.Fields(b.Company), " "))
	if companyA != "" && companyB != "" {
		return companyA == companyB
	}
	return urlHost(a.URL) != "" && urlHost(a.URL) == urlHost(b.URL)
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

func evidenceDomains(evidence Evidence, text string) map[string]bool {
	domains := map[string]bool{}
	if address, err := mail.ParseAddress(evidence.FromAddress); err == nil {
		if at := strings.LastIndexByte(address.Address, '@'); at >= 0 && at < len(address.Address)-1 {
			domains[strings.ToLower(address.Address[at+1:])] = true
		}
	}
	for _, raw := range urlPattern.FindAllString(text, -1) {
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
	{EventReschedule, []string{
		"reschedul", "rebook", "postpon", "push back", "another slot", "move my interview", "move the interview", "move the call", "move the panel", "move it to", "shift our interview", "shift the interview", "interview moved", "panel moved", "call moved", "interview was moved", "interview was rescheduled", "moved from", "shifted from",
		"reprogram", "posponer", "cambiar la fecha", "mover la entrevista", "reagendar", "adiar", "déplac", "deplac", "reporter l", "reporter not", "reporter vot", "reporter cet", "reporter à", "reporter au", "décaler", "decaler", "verschieb", "verschob", "verleg", "neu termin", "改期", "改到", "改时间",
	}},
	{EventCancellation, []string{"cancel", "annuler", "anular", "absagen", "abgesagt", "取消"}},
	{EventRejection, []string{
		"reject", "not moving forward", "not be moving forward", "not proceeding", "not be proceeding", "will not continue", "not be continuing", "no avanzaremos", "no continuaremos", "no podemos continuar", "ne pas donner suite", "ne donnerons pas suite", "refus", "nicht weiter", "nicht fortsetzen", "nicht fortgeführt", "不会继续推进", "不再继续", "很遗憾地通知",
	}},
	{EventOffer, []string{"offer", "offered", "oferta", "offre", "angebot", "录用"}},
	{EventInterview, []string{
		"interview", "slot", "meeting", "call", "calls", "screen", "entrevista", "llamada", "reunión", "reunion", "entretien", "appel", "réunion", "gespräch", "gespraech", "vorstellungsgespräch", "vorstellungsgespraech", "面试", "面谈",
	}},
}

// wholeWords are event words that also occur inside unrelated ones, such as
// "call" in "locally" or "offer" in "offerings".
var wholeWords = map[string]bool{"call": true, "calls": true, "slot": true, "offer": true, "offered": true, "offre": true, "appel": true}

func detectEvent(text string) string {
	if hasRescheduleEvidence(text) {
		return EventReschedule
	}
	for _, rule := range eventRules {
		if rule.event == EventReschedule {
			continue
		}
		if rule.event == EventRejection && hasAnyPhrase(text, []string{"not a rejection", "not be a rejection", "not a rejection of", "no rejection", "not rejecting", "never rejected", "isn't a rejection"}) {
			continue
		}
		for _, word := range rule.words {
			if wholeWords[word] && containsIdentifier(text, word) || !wholeWords[word] && strings.Contains(text, word) {
				return rule.event
			}
		}
	}
	if hasPanelEvent(text) {
		return EventInterview
	}
	return EventUpdate
}

func hasPanelEvent(text string) bool {
	if strings.Contains(text, "which panel") || !strings.Contains(text, "panel") {
		return false
	}
	return hasAnyPhrase(text, []string{
		"panel invitation", "panel interview", "panel is confirmed", "panel confirmed", "panel is scheduled", "panel scheduled", "panel on ", "panel for ", "panel is set", "panel timing", "panel will be", "panel is now confirmed", "panel confirmation",
	})
}

func hasRescheduleEvidence(text string) bool {
	if hasAnyPhrase(text, []string{
		"reschedul", "rebook", "postpon", "push back", "another slot", "move my interview", "move the interview", "move the call", "move the panel", "move it to", "shift our interview", "shift the interview",
		"reprogram", "posponer", "cambiar la fecha", "mover la entrevista", "reagendar", "adiar", "déplac", "deplac", "reporter l", "reporter not", "reporter vot", "reporter cet", "reporter à", "reporter au", "décaler", "decaler", "verschieb", "verschob", "verleg", "neu termin", "改期", "改到", "改时间",
	}) {
		return true
	}
	if !hasAnyPhrase(text, []string{"interview", "panel", "call", "meeting", "slot", "entretien", "entrevista", "gespräch", "gespraech", "面试", "面谈"}) {
		return false
	}
	return hasAnyPhrase(text, []string{"moved from", "moved to", "was moved", "shifted from", "shifted to", "was shifted", "changed from", "changed to", "verschoben auf", "verschoben vom", "改到"})
}

var (
	forwardMarker  = regexp.MustCompile(`(?im)^[ \t>*_-]*(?:begin )?forwarded (?:message|email)\b.*$`)
	forwardSubject = regexp.MustCompile(`(?i)^\s*(?:fwd?|wg|tr|rv|enc)\s*:`)
	quotedSender   = regexp.MustCompile(`(?im)^[*_ ]*(?:from|de|von)[*_ ]*:(.*)$`)
	quotedHeader   = regexp.MustCompile(`(?i)^[*_ ]*(?:date|sent|fecha|enviado|envoyé|gesendet|datum|to|para|à|an|cc|subject|asunto|objet|betreff|reply-to)[*_ ]*:`)
	emailAddress   = regexp.MustCompile(`[^\s<>"'()\[\]:;,]+@[^\s<>"'()\[\]:;,]+`)
)

// forwardedMessage splits a message the user forwarded by hand into the note
// above it, the original sender and the original's newest text. Its quoted header block is dropped so the original send
// date is never read as a deadline. A reply's quoted history is not a forward:
// without an explicit marker the subject must carry a forward prefix.
func forwardedMessage(subject, excerpt string) (note, from, body string) {
	text := normalizeNewlines(excerpt)
	marker := forwardMarker.FindStringIndex(text)
	if marker != nil {
		note, text = text[:marker[0]], text[marker[1]:]
	} else if !forwardSubject.MatchString(subject) {
		return "", "", ""
	}
	header := quotedSender.FindStringSubmatchIndex(text)
	if header == nil {
		if marker == nil {
			return "", "", ""
		}
		return newestMessageText(note), "", newestMessageText(text)
	}
	if marker == nil {
		note = text[:header[0]]
	}
	from = senderAddress(text[header[2]:header[3]])
	lines := strings.Split(text[header[1]:], "\n")
	for len(lines) > 0 && (strings.TrimSpace(lines[0]) == "" || quotedHeader.MatchString(lines[0])) {
		lines = lines[1:]
	}
	return newestMessageText(note), from, newestMessageText(strings.Join(lines, "\n"))
}

// senderAddress reduces a quoted From line to its address. Two different
// addresses are a spoofing marker, so the raw value is kept for that check.
func senderAddress(value string) string {
	found := emailAddress.FindAllString(value, -1)
	for _, address := range found {
		if !strings.EqualFold(address, found[0]) {
			return strings.TrimSpace(value)
		}
	}
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

func newestMessageText(text string) string {
	lines := strings.Split(normalizeNewlines(text), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		lower := strings.ToLower(strings.TrimSpace(line))
		marker := strings.Trim(lower, " \t-–—_:")
		if lower == "" {
			kept = append(kept, line)
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), ">") ||
			strings.Contains(marker, "original message") || strings.Contains(marker, "forwarded message") ||
			strings.Contains(marker, "original email") || strings.Contains(marker, "forwarded email") || marker == "original" ||
			(strings.HasPrefix(lower, "on ") && strings.Contains(lower, " wrote:")) ||
			(strings.HasPrefix(lower, "le ") && strings.Contains(lower, " a écrit")) ||
			(strings.HasPrefix(lower, "el ") && strings.Contains(lower, " escribió")) ||
			(strings.HasPrefix(lower, "am ") && strings.Contains(lower, " schrieb")) {
			break
		}
		if len(kept) > 0 && (strings.HasPrefix(lower, "from:") || strings.HasPrefix(lower, "de:") || strings.HasPrefix(lower, "von:")) {
			break
		}
		if hasAnyPhrase(lower, []string{
			"confidentiality notice", "this message and its attachments", "this message and any attachments", "this email and its attachments", "this email and any attachments", "the information contained in this email", "the information in this message", "if you are not the intended recipient", "intended solely for the recipient", "please consider the environment", "unsubscribe", "manage your preferences", "manage email preferences", "email preferences", "notification settings", "cancel your email alerts", "cancel your candidate alert subscription", "view this email in your browser",
		}) {
			break
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// hasBulkFooter recognises the standard mass-mail footer wording that ATS
// notices do not use. It is kept apart from the phrase list so that ordinary
// "unsubscribe" or "link below" text in a real status update does not count.
// The list-unsubscribe header name can appear when a full message (headers
// included) is pasted as text, so it is a footer marker here too.
func hasBulkFooter(text string) bool {
	return hasAnyPhrase(text, []string{
		"you are receiving this email because", "you received this email because", "you're receiving this email because",
		"view this email in your browser", "view in browser", "why am i receiving this", "unsubscribe from this list",
		"list-unsubscribe", "to unsubscribe from", "unsubscribe here", "manage your subscription",
	})
}

func isUntrustedMail(evidence Evidence, text string) bool {
	if strings.Count(evidence.FromAddress, "@") > 1 {
		return true
	}
	return hasAnyPhrase(text, []string{
		"verify your account", "confirm your account", "confirm your identity", "confirm your details", "sign in at https://", "sign in to verify", "sign in to confirm", "log in to verify", "login to verify", "password", "credentials", "account is suspended", "account has been suspended", "account will be closed", "mailbox is full", "upgrade storage", "failure to verify", "will expire", "offer will expire", "click here to", "use the link in this message", "link below", "invoice attached", "unfreeze your application", "your application will be frozen", "security alert", "urgent action required", "verify at https://",
		"verify your identity", "identity verification", "requires verification", "verification at http", "bank details", "payment settings", "confirm your payment", "credit card details", "claim it at", "claim your offer", "reply with your bank",
		"newsletter", "weekly digest", "weekly job alert", "job alert", "new jobs matching your profile", "featured jobs", "blog:", "careers blog", "research roundup", "limited time offer", "resume review service", "crash course", "interview-ready", "coupon", "flash sale", "sale:", "upgrade to premium", "free consultation", "conference invitation", "early bird", "documentary about job hunting", "not related to any application", "no relation to any application", "we reject boring resumes", "cancel your plan",
	})
}

// isApplicationSolicitation recognises a message that invites the reader to
// start a new application ("apply now", "apply to X with this link") rather
// than reporting on an application they already made. Its requisition ids and
// job URLs describe the advertised opening, not the reader's application, so
// they must never produce a confident association. A routine status update
// does not ask the reader to apply.
func isApplicationSolicitation(text string) bool {
	if hasAnyPhrase(text, []string{"apply now", "apply today", "apply here", "apply online today"}) {
		return true
	}
	return strings.Contains(text, "apply to ") && strings.Contains(text, "link")
}

// hasLookalikeDomain reports whether a sender or link host disagrees with a
// candidate's own domain: either the candidate host is embedded as the leading
// labels of a longer impostor host (jobs.example.com.evil.test), or a host
// carries the candidate's brand label on a different registrable domain
// (brand.example.net where the candidate lives at brand.example.com). A
// genuine subdomain of the candidate host, or any host on the same
// registrable domain, is not a lookalike. The comparison uses only hosts
// already present in the evidence and the candidate's own saved URL/email.
func hasLookalikeDomain(evidence Evidence, text string, candidates []Candidate) bool {
	hosts := evidenceHosts(evidence, text)
	if len(hosts) == 0 {
		return false
	}
	for _, candidate := range candidates {
		expected := expectedCandidateHosts(candidate)
		for _, want := range expected {
			wantDomain := registrableDomain(want)
			brand := brandLabel(want)
			for _, host := range hosts {
				if host == want || strings.HasSuffix(host, "."+want) {
					continue
				}
				if strings.HasPrefix(host, want+".") {
					return true
				}
				if brand != "" && registrableDomain(host) != wantDomain && hostHasLabel(host, brand) {
					return true
				}
			}
		}
	}
	return false
}

// evidenceHosts collects the from-address domain and every link host already
// present in the newest message text, normalised (lowercase, no trailing dot,
// no leading www.). Hosts are not fetched or resolved.
func evidenceHosts(evidence Evidence, text string) []string {
	seen := map[string]bool{}
	hosts := []string{}
	add := func(host string) {
		host = cleanEvidenceHost(host)
		if host != "" && !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	if address, err := mail.ParseAddress(evidence.FromAddress); err == nil {
		if at := strings.LastIndexByte(address.Address, '@'); at >= 0 {
			add(address.Address[at+1:])
		}
	} else if at := strings.LastIndexByte(evidence.FromAddress, '@'); at >= 0 {
		add(evidence.FromAddress[at+1:])
	}
	for _, raw := range urlPattern.FindAllString(text, -1) {
		add(urlHost(raw))
	}
	return hosts
}

func expectedCandidateHosts(candidate Candidate) []string {
	hosts := []string{}
	if host := urlHost(candidate.URL); host != "" {
		hosts = append(hosts, host)
	}
	if email := strings.TrimSpace(candidate.ApplicationEmail); strings.Count(email, "@") == 1 {
		if host := cleanEvidenceHost(email[strings.LastIndexByte(email, '@')+1:]); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func cleanEvidenceHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(host), ".")))
	host = strings.TrimPrefix(host, "www.")
	// A from-address may carry trailing display debris after the domain
	// (for example "hr@acme.test>"); keep only the host characters.
	end := len(host)
	for i, r := range host {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '.') {
			end = i
			break
		}
	}
	return strings.TrimSuffix(host[:end], ".")
}

func hostLabels(host string) []string {
	if host == "" {
		return nil
	}
	return strings.Split(host, ".")
}

func hostHasLabel(host, label string) bool {
	for _, part := range hostLabels(host) {
		if part == label {
			return true
		}
	}
	return false
}

// registrableDomain approximates the registrable domain as the last two
// labels, or the last three behind a common second-level suffix (co.uk and
// friends). It is used only to compare two hosts already in hand, never to
// resolve or fetch anything.
func registrableDomain(host string) string {
	labels := hostLabels(host)
	if len(labels) <= 2 {
		return host
	}
	switch labels[len(labels)-2] {
	case "co", "com", "org", "net", "ac", "gov", "edu", "mil":
		return strings.Join(labels[len(labels)-3:], ".")
	}
	return strings.Join(labels[len(labels)-2:], ".")
}

// brandLabel returns the label immediately left of the registrable domain
// (northwind in careers.northwind.example.com), or the registrable domain's
// first label when the host has no subdomain (northwind.com). Generic
// placeholder labels are never treated as a brand.
func brandLabel(host string) string {
	labels := hostLabels(host)
	regLen := len(hostLabels(registrableDomain(host)))
	var brand string
	if len(labels) > regLen {
		brand = labels[len(labels)-regLen-1]
	} else if len(labels) > 0 {
		brand = labels[0]
	}
	switch brand {
	case "", "example", "test", "invalid", "localhost":
		return ""
	}
	if len(brand) < 3 {
		return ""
	}
	return brand
}

func hasAnyPhrase(text string, phrases []string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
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

type datedPhrase struct {
	value string // normalized YYYY-MM-DD
	start int
	end   int
}

// explicitDates lists only calendar dates written in the text, with their
// positions. Header dates and relative words are never included. Positions are
// kept so a reschedule can tell which date follows "to" without guessing.
func explicitDates(text string) []datedPhrase {
	type span struct{ start, end int }
	seen := map[span]bool{}
	found := []datedPhrase{}
	for _, pattern := range []*regexp.Regexp{isoDate, monthDate, dayMonth} {
		for _, location := range pattern.FindAllStringIndex(text, -1) {
			key := span{location[0], location[1]}
			if seen[key] {
				continue
			}
			seen[key] = true
			clean := strings.Trim(strings.TrimSpace(text[location[0]:location[1]]), ".,;:")
			for _, layout := range dateLayouts {
				if parsed, err := time.Parse(layout, clean); err == nil {
					found = append(found, datedPhrase{
						value: parsed.Format("2006-01-02"), start: location[0], end: location[1],
					})
					break
				}
			}
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].start < found[j].start })
	return found
}

// detectDeadline accepts only an explicit calendar date in the subject or the
// sanitized body. Relative words ("tomorrow", "Tuesday") and header dates do
// not become deadlines. Two or more explicit dates are left for the reviewer
// rather than picking one at random. No time or zone is ever inferred.
func detectDeadline(text string) Deadline {
	found := map[string]bool{}
	for _, date := range explicitDates(text) {
		found[date.value] = true
	}
	if len(found) != 1 {
		return Deadline{Precision: "none"}
	}
	for value := range found {
		return Deadline{Precision: "date", Date: value}
	}
	return Deadline{Precision: "none"}
}

// detectReschedule reads a "from A to B" style update. Only an explicit date
// after "to" (or an arrow) is proposed as the new deadline, and only when the
// preceding explicit date is present. Any other shape leaves the deadline for
// the reviewer instead of choosing between two dates.
func detectReschedule(text string) (Deadline, string) {
	dates := explicitDates(text)
	if len(dates) == 0 {
		return Deadline{Precision: "none"}, ""
	}
	if len(dates) == 1 {
		// A lone date introduced as the *old* time must not become the new
		// deadline. Without an explicit "to" date, ask the reviewer instead.
		before := strings.ToLower(text[:dates[0].start])
		for _, marker := range []string{"from ", "was ", "previously ", "currently ", "old ", "before "} {
			if strings.HasSuffix(before, marker) {
				return Deadline{Precision: "none"}, dates[0].value
			}
		}
		return Deadline{Precision: "date", Date: dates[0].value}, ""
	}
	allSame := true
	for _, date := range dates[1:] {
		if date.value != dates[0].value {
			allSame = false
			break
		}
	}
	if allSame {
		return Deadline{Precision: "date", Date: dates[0].value}, ""
	}
	// Only adjacent dates in reading order form a "from A to B" transition, so
	// a "to" that belongs to a later sentence cannot pair unrelated dates.
	for index := 0; index+1 < len(dates); index++ {
		between := " " + strings.ToLower(text[dates[index].end:dates[index+1].start]) + " "
		if hasRescheduleDateTransition(between) {
			return Deadline{Precision: "date", Date: dates[index+1].value}, dates[index].value
		}
	}
	for index := len(dates) - 1; index >= 0; index-- {
		start := dates[index].start - 120
		if start < 0 {
			start = 0
		}
		before := strings.ToLower(text[start:dates[index].start])
		if hasNewRescheduleDateMarker(before) {
			return Deadline{Precision: "date", Date: dates[index].value}, ""
		}
	}
	return Deadline{Precision: "none"}, ""
}

func hasRescheduleDateTransition(between string) bool {
	return hasAnyPhrase(between, []string{
		" to ", " -> ", "→", " until ", "rebook for", "rebooked for", "reschedule for", "rescheduled for", "move it to", "moved to", "shifted to", "postponed to", "verschoben auf", "verlegt auf", " auf ", " para ", " au ", " jusqu'au ", " jusqu’au ",
	})
}

func hasNewRescheduleDateMarker(before string) bool {
	return hasAnyPhrase(before, []string{
		"reschedule for", "rescheduled for", "rebook for", "rebooked for", "move it to", "move the interview to", "moved to", "shifted to", "postponed to", "new date is", "new date will be", "reprogram", "reagendar", "cambiar la fecha", "déplac", "deplac", "reporter l", "reporter not", "reporter vot", "reporter cet", "reporter à", "reporter au", "verschieb", "verschob", "au ", "nouvelle date", "nouveau rendez-vous", "verschoben auf", "neuer termin am", "nuevo horario para", "nueva fecha para",
	})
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
