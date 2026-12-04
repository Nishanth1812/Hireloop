package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const MaxPayloadBytes = 2 << 20

var ErrSourceUnavailable = errors.New("discovery: source unavailable")

type RemotePolicy string

const (
	RemoteUnspecified RemotePolicy = "unspecified"
	OnSite            RemotePolicy = "on_site"
	Hybrid            RemotePolicy = "hybrid"
	Remote            RemotePolicy = "remote"
)

type VisaPolicy string

const (
	VisaUnspecified VisaPolicy = "unspecified"
	VisaYes         VisaPolicy = "yes"
	VisaNo          VisaPolicy = "no"
)

type ComplianceRecord struct {
	PermissionReference string        `json:"permission_reference"`
	TermsURL            string        `json:"terms_url"`
	TermsCheckedAt      time.Time     `json:"terms_checked_at"`
	FreshnessSLA        time.Duration `json:"freshness_sla"`
	CostAssessmentRef   string        `json:"cost_assessment_ref"`
	CostPerFetch        string        `json:"cost_per_fetch"`
	RateLimit           string        `json:"rate_limit"`
}

func (c ComplianceRecord) valid() bool {
	terms, err := url.Parse(c.TermsURL)
	return strings.TrimSpace(c.PermissionReference) != "" && err == nil && terms.Scheme == "https" && terms.Host != "" &&
		!c.TermsCheckedAt.IsZero() && c.FreshnessSLA > 0 && strings.TrimSpace(c.CostAssessmentRef) != "" &&
		strings.TrimSpace(c.CostPerFetch) != "" && strings.TrimSpace(c.RateLimit) != ""
}

type SourceConfig struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	AdapterID    string           `json:"adapter_id"`
	Endpoint     string           `json:"endpoint"`
	AllowedHosts []string         `json:"allowed_hosts"`
	Enabled      bool             `json:"enabled"`
	Compliance   ComplianceRecord `json:"compliance"`
}

func (c SourceConfig) valid() bool {
	endpoint, err := url.Parse(c.Endpoint)
	if !c.Enabled || strings.TrimSpace(c.ID) == "" || strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.AdapterID) == "" ||
		err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		(endpoint.Port() != "" && endpoint.Port() != "443") || !c.Compliance.valid() {
		return false
	}
	for _, host := range c.AllowedHosts {
		if strings.EqualFold(host, endpoint.Hostname()) {
			return true
		}
	}
	return false
}

type Attribution struct {
	SourceID   string    `json:"source_id"`
	SourceName string    `json:"source_name"`
	FetchedAt  time.Time `json:"fetched_at"`
	ListingURL string    `json:"listing_url"`
}

type Listing struct {
	ID              string        `json:"id,omitempty"`
	SourceID        string        `json:"source_id"`
	SourceName      string        `json:"source_name"`
	ExternalID      string        `json:"external_id,omitempty"`
	Title           string        `json:"title"`
	Company         string        `json:"company"`
	Location        string        `json:"location"`
	RemotePolicy    RemotePolicy  `json:"remote_policy"`
	SalaryMin       *int64        `json:"salary_min,omitempty"`
	SalaryMax       *int64        `json:"salary_max,omitempty"`
	SalaryCurrency  string        `json:"salary_currency,omitempty"`
	VisaSponsorship VisaPolicy    `json:"visa_sponsorship"`
	PostedAt        *time.Time    `json:"posted_at,omitempty"`
	FetchedAt       time.Time     `json:"fetched_at"`
	FreshnessAt     time.Time     `json:"freshness_at"`
	FreshnessSLA    time.Duration `json:"freshness_sla"`
	ListingURL      string        `json:"listing_url"`
	Keywords        []string      `json:"keywords"`
	ContentHash     string        `json:"-"`
	DuplicateCount  int           `json:"duplicate_count"`
	Attributions    []Attribution `json:"attributions"`
	Freshness       string        `json:"freshness,omitempty"`
	MatchReasons    []string      `json:"match_reasons,omitempty"`
}

type SourceAdapter interface {
	SourceID() string
	Parse(payload []byte, fetchedAt time.Time, source SourceConfig) ([]Listing, error)
}

type registeredSource struct {
	config  SourceConfig
	adapter SourceAdapter
}

type Registry struct {
	sources      map[string]registeredSource
	fetchPayload func(context.Context, SourceConfig) ([]byte, error)
}

// NewRegistry registers only enabled, complete source configurations with a
// matching adapter. An empty or incomplete configuration therefore fetches nothing.
func NewRegistry(configs []SourceConfig, adapters []SourceAdapter) *Registry {
	registry := &Registry{sources: map[string]registeredSource{}, fetchPayload: Fetch}
	byID := make(map[string]SourceAdapter, len(adapters))
	for _, adapter := range adapters {
		if adapter != nil && adapter.SourceID() != "" {
			byID[adapter.SourceID()] = adapter
		}
	}
	for _, config := range configs {
		adapter := byID[config.AdapterID]
		if !config.valid() || adapter == nil || adapter.SourceID() != config.ID {
			continue
		}
		registry.sources[config.ID] = registeredSource{config: config, adapter: adapter}
	}
	return registry
}

type SourceSummary struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Health       string        `json:"health"`
	FetchedAt    time.Time     `json:"fetched_at,omitempty"`
	FreshnessSLA time.Duration `json:"freshness_sla"`
}

func (r *Registry) Sources() []SourceSummary {
	result := make([]SourceSummary, 0, len(r.sources))
	for _, source := range r.sources {
		result = append(result, SourceSummary{ID: source.config.ID, Name: source.config.Name, Health: "healthy", FreshnessSLA: source.config.Compliance.FreshnessSLA})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (r *Registry) Fetch(ctx context.Context, id string, fetchedAt time.Time) ([]Listing, error) {
	if r == nil {
		return nil, ErrSourceUnavailable
	}
	source, ok := r.sources[id]
	if !ok || !source.config.valid() || r.fetchPayload == nil {
		return nil, ErrSourceUnavailable
	}
	payload, err := r.fetchPayload(ctx, source.config)
	if err != nil {
		return nil, err
	}
	items, err := source.adapter.Parse(payload, fetchedAt, source.config)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if err := validateListing(&items[i], source.config, fetchedAt); err != nil {
			return nil, err
		}
	}
	return Deduplicate(items), nil
}

// Publisher is the persistence side of a refresh; PostgresStore implements it.
type Publisher interface {
	Publish(ctx context.Context, source SourceConfig, items []Listing) error
	SetHealth(ctx context.Context, sourceID, health string) error
}

// Refresh fetches one registered source and publishes its listings. A failed
// fetch marks the source degraded: readers hide its listings, while saved
// applications and their attribution snapshots are left untouched.
func (r *Registry) Refresh(ctx context.Context, publisher Publisher, id string, now time.Time) error {
	if r == nil || publisher == nil {
		return ErrSourceUnavailable
	}
	source, ok := r.sources[id]
	if !ok {
		return ErrSourceUnavailable
	}
	items, err := r.Fetch(ctx, id, now)
	if err != nil {
		_ = publisher.SetHealth(ctx, id, "degraded")
		return err
	}
	return publisher.Publish(ctx, source.config, items)
}

type Preferences struct {
	RoleKeywords  []string     `json:"role_keywords"`
	Locations     []string     `json:"locations"`
	RemotePolicy  RemotePolicy `json:"remote_policy"`
	VisaRequired  bool         `json:"visa_required"`
	SalaryMin     *int64       `json:"salary_min,omitempty"`
	HiddenSources []string     `json:"hidden_sources"`
	Stamp         string       `json:"stamp"`
	UpdatedAt     time.Time    `json:"updated_at,omitempty"`
}

func (p Preferences) Validate() error {
	if len(p.RoleKeywords) > 50 || len(p.Locations) > 50 || len(p.HiddenSources) > 100 {
		return errors.New("discovery: too many preference values")
	}
	if p.RemotePolicy != "" && p.RemotePolicy != RemoteUnspecified && p.RemotePolicy != OnSite && p.RemotePolicy != Hybrid && p.RemotePolicy != Remote {
		return errors.New("discovery: invalid remote policy")
	}
	if p.SalaryMin != nil && *p.SalaryMin < 0 {
		return errors.New("discovery: salary minimum must not be negative")
	}
	for _, values := range [][]string{p.RoleKeywords, p.Locations, p.HiddenSources} {
		seen := map[string]bool{}
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" || len(value) > 100 || strings.ContainsAny(value, "\x00\r\n") || seen[strings.ToLower(value)] {
				return errors.New("discovery: invalid or duplicate preference value")
			}
			seen[strings.ToLower(value)] = true
		}
	}
	return nil
}

const (
	FreshnessFresh = "fresh"
	FreshnessStale = "stale"
)

func Freshness(listing Listing, now time.Time) string {
	if listing.FreshnessAt.IsZero() {
		listing.FreshnessAt = listing.FetchedAt
	}
	if listing.FreshnessAt.IsZero() || listing.FreshnessSLA <= 0 || now.Sub(listing.FreshnessAt) > listing.FreshnessSLA {
		return FreshnessStale
	}
	return FreshnessFresh
}

func MatchReasons(listing Listing, prefs Preferences) []string {
	var reasons []string
	title := strings.ToLower(listing.Title)
	keywords := make([]string, 0, len(listing.Keywords))
	for _, keyword := range listing.Keywords {
		keywords = append(keywords, strings.ToLower(keyword))
	}
	for _, role := range prefs.RoleKeywords {
		needle := strings.ToLower(strings.TrimSpace(role))
		if needle != "" && (strings.Contains(title, needle) || containsSubstring(keywords, needle)) {
			reasons = append(reasons, "role: "+strings.TrimSpace(role))
		}
	}
	for _, location := range prefs.Locations {
		needle := strings.ToLower(strings.TrimSpace(location))
		if needle != "" && strings.Contains(strings.ToLower(listing.Location), needle) {
			reasons = append(reasons, "location: "+strings.TrimSpace(location))
		}
	}
	if prefs.RemotePolicy != "" && prefs.RemotePolicy != RemoteUnspecified && listing.RemotePolicy == prefs.RemotePolicy {
		reasons = append(reasons, "remote: "+string(prefs.RemotePolicy))
	}
	if prefs.VisaRequired && listing.VisaSponsorship == VisaYes {
		reasons = append(reasons, "visa sponsorship")
	}
	if prefs.SalaryMin != nil && ((listing.SalaryMin != nil && *listing.SalaryMin >= *prefs.SalaryMin) || (listing.SalaryMax != nil && *listing.SalaryMax >= *prefs.SalaryMin)) {
		reasons = append(reasons, "salary meets minimum")
	}
	return reasons
}

func containsSubstring(values []string, needle string) bool {
	for _, value := range values {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func Deduplicate(items []Listing) []Listing {
	result := make([]Listing, 0, len(items))
	byCluster := map[string]int{}
	byURL := map[string]int{}
	for _, item := range items {
		cluster := dedupeText(item.Title) + "\x00" + dedupeText(item.Company) + "\x00" + dedupeText(item.Location) + "\x00" + canonicalURL(item.ListingURL)
		urlKey := dedupeText(item.Title) + "\x00" + dedupeText(item.Company) + "\x00" + canonicalURL(item.ListingURL)
		index, found := byCluster[cluster]
		if !found && canonicalURL(item.ListingURL) != "" {
			index, found = byURL[urlKey]
		}
		if !found {
			item.Keywords = uniqueSorted(item.Keywords)
			item.Attributions = uniqueAttributions(item.Attributions)
			item.DuplicateCount = 1
			index = len(result)
			result = append(result, item)
			byCluster[cluster] = index
			if canonicalURL(item.ListingURL) != "" {
				byURL[urlKey] = index
			}
			continue
		}
		current := &result[index]
		current.DuplicateCount++
		current.Keywords = uniqueSorted(append(current.Keywords, item.Keywords...))
		current.Attributions = uniqueAttributions(append(current.Attributions, item.Attributions...))
		if item.FreshnessAt.After(current.FreshnessAt) {
			current.SourceID = item.SourceID
			current.SourceName = item.SourceName
			current.Title = item.Title
			current.Company = item.Company
			current.Location = item.Location
			current.RemotePolicy = item.RemotePolicy
			current.SalaryMin = item.SalaryMin
			current.SalaryMax = item.SalaryMax
			current.SalaryCurrency = item.SalaryCurrency
			current.VisaSponsorship = item.VisaSponsorship
			current.PostedAt = item.PostedAt
			current.FetchedAt = item.FetchedAt
			current.FreshnessAt = item.FreshnessAt
			current.FreshnessSLA = item.FreshnessSLA
			current.ListingURL = item.ListingURL
			current.ContentHash = item.ContentHash
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].FreshnessAt.Equal(result[j].FreshnessAt) {
			if result[i].Company == result[j].Company {
				return result[i].Title < result[j].Title
			}
			return result[i].Company < result[j].Company
		}
		return result[i].FreshnessAt.After(result[j].FreshnessAt)
	})
	return result
}

func validateListing(item *Listing, source SourceConfig, fetchedAt time.Time) error {
	item.Title = normalizeWhitespace(item.Title)
	item.Company = normalizeWhitespace(item.Company)
	item.Location = normalizeWhitespace(item.Location)
	if item.Title == "" || len(item.Title) > 200 || item.Company == "" || len(item.Company) > 200 || len(item.Location) > 200 {
		return errors.New("discovery: listing title, company, or location is invalid")
	}
	if item.RemotePolicy == "" {
		item.RemotePolicy = RemoteUnspecified
	}
	if item.RemotePolicy != RemoteUnspecified && item.RemotePolicy != OnSite && item.RemotePolicy != Hybrid && item.RemotePolicy != Remote {
		return errors.New("discovery: invalid listing remote policy")
	}
	if item.VisaSponsorship == "" {
		item.VisaSponsorship = VisaUnspecified
	}
	if item.VisaSponsorship != VisaUnspecified && item.VisaSponsorship != VisaYes && item.VisaSponsorship != VisaNo {
		return errors.New("discovery: invalid visa sponsorship value")
	}
	if item.SalaryMin != nil && *item.SalaryMin < 0 || item.SalaryMax != nil && *item.SalaryMax < 0 || item.SalaryMin != nil && item.SalaryMax != nil && *item.SalaryMax < *item.SalaryMin {
		return errors.New("discovery: invalid salary range")
	}
	u, err := url.Parse(item.ListingURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Port() != "" && u.Port() != "443") || !allowedHost(source.AllowedHosts, u.Hostname()) {
		return errors.New("discovery: listing URL is outside the source host allowlist")
	}
	item.ListingURL = u.String()
	item.SourceID = source.ID
	item.SourceName = source.Name
	if item.FetchedAt.IsZero() {
		item.FetchedAt = fetchedAt
	}
	if item.FreshnessAt.IsZero() {
		item.FreshnessAt = item.FetchedAt
		if item.PostedAt != nil {
			item.FreshnessAt = *item.PostedAt
		}
	}
	item.FreshnessSLA = source.Compliance.FreshnessSLA
	item.Keywords = uniqueSorted(item.Keywords)
	item.ContentHash = canonicalHash(*item)
	item.Attributions = uniqueAttributions(append(item.Attributions, Attribution{SourceID: source.ID, SourceName: source.Name, FetchedAt: item.FetchedAt, ListingURL: item.ListingURL}))
	return nil
}

func canonicalHash(item Listing) string {
	// Every parsed field is hashed so a changed salary or visa flag is a new row,
	// while an unchanged re-fetch maps to the same (source_id, content_hash).
	posted := ""
	if item.PostedAt != nil {
		posted = item.PostedAt.UTC().Format(time.RFC3339)
	}
	canonical := strings.Join([]string{dedupeText(item.Title), dedupeText(item.Company), dedupeText(item.Location), canonicalURL(item.ListingURL),
		string(item.RemotePolicy), string(item.VisaSponsorship), optionalInt(item.SalaryMin), optionalInt(item.SalaryMax),
		item.SalaryCurrency, posted, strings.Join(uniqueSorted(item.Keywords), "\x00")}, "\x1f")
	digest := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(digest[:])
}

func optionalInt(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}

func normalizeWhitespace(value string) string { return strings.Join(strings.Fields(value), " ") }

func dedupeText(value string) string {
	var normalized strings.Builder
	for _, r := range strings.ToLower(normalizeWhitespace(value)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			normalized.WriteRune(r)
		}
	}
	return normalized.String()
}

func canonicalURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.Fragment = ""
	query := u.Query()
	for key := range query {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "utm_") || lower == "fbclid" || lower == "gclid" || lower == "ref" {
			query.Del(key)
		}
	}
	u.RawQuery = query.Encode()
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

func allowedHost(hosts []string, candidate string) bool {
	for _, host := range hosts {
		if strings.EqualFold(host, candidate) {
			return true
		}
	}
	return false
}

func uniqueSorted(values []string) []string {
	seen := map[string]string{}
	for _, value := range values {
		value = normalizeWhitespace(value)
		if value != "" {
			seen[strings.ToLower(value)] = value
		}
	}
	result := make([]string, 0, len(seen))
	for _, value := range seen {
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool { return strings.ToLower(result[i]) < strings.ToLower(result[j]) })
	return result
}

func uniqueAttributions(values []Attribution) []Attribution {
	seen := map[string]bool{}
	result := make([]Attribution, 0, len(values))
	for _, attribution := range values {
		key := attribution.SourceID + "\x00" + canonicalURL(attribution.ListingURL)
		if attribution.SourceID == "" || attribution.ListingURL == "" || seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, attribution)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].SourceID == result[j].SourceID {
			return result[i].ListingURL < result[j].ListingURL
		}
		return result[i].SourceID < result[j].SourceID
	})
	return result
}

func validateSourceConfig(source SourceConfig) error {
	if !source.valid() {
		return fmt.Errorf("discovery: incomplete or disabled source configuration")
	}
	return nil
}
