package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fixtureAdapter struct{ id string }

func (a fixtureAdapter) SourceID() string { return a.id }
func (a fixtureAdapter) Parse(payload []byte, fetchedAt time.Time, source SourceConfig) ([]Listing, error) {
	var items []Listing
	if err := json.Unmarshal(payload, &items); err != nil {
		return nil, err
	}
	for i := range items {
		items[i].SourceID = source.ID
		items[i].SourceName = source.Name
		items[i].FetchedAt = fetchedAt
		items[i].FreshnessSLA = source.Compliance.FreshnessSLA
		if items[i].FreshnessAt.IsZero() {
			items[i].FreshnessAt = fetchedAt
		}
	}
	return items, nil
}

func compliantSource(id string) SourceConfig {
	return SourceConfig{
		ID: id, Name: "Fixture source", AdapterID: id, Endpoint: "https://jobs.example.test/feed", AllowedHosts: []string{"jobs.example.test"}, Enabled: true,
		Compliance: ComplianceRecord{
			PermissionReference: "docs/discovery-sources/fixture.md", TermsURL: "https://jobs.example.test/terms",
			TermsCheckedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), FreshnessSLA: 72 * time.Hour,
			CostAssessmentRef: "docs/discovery-sources/fixture.md#cost", CostPerFetch: "measured: 0 units",
			RateLimit: "one request per hour",
		},
	}
}

func TestEmptyRegistryFailsClosed(t *testing.T) {
	registry := NewRegistry(nil, nil)
	if got := registry.Sources(); len(got) != 0 {
		t.Fatalf("default registry sources = %v, want none", got)
	}
	if _, err := registry.Fetch(context.Background(), "any", time.Now()); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("fetch without a registered source error = %v", err)
	}
}

func TestRegistryRequiresEnabledAdapterAndCompleteCompliance(t *testing.T) {
	source := compliantSource("fixture")
	for name, mutate := range map[string]func(*SourceConfig){
		"disabled":               func(c *SourceConfig) { c.Enabled = false },
		"permission missing":     func(c *SourceConfig) { c.Compliance.PermissionReference = "" },
		"terms missing":          func(c *SourceConfig) { c.Compliance.TermsURL = "" },
		"freshness missing":      func(c *SourceConfig) { c.Compliance.FreshnessSLA = 0 },
		"cost missing":           func(c *SourceConfig) { c.Compliance.CostAssessmentRef = "" },
		"rate limit missing":     func(c *SourceConfig) { c.Compliance.RateLimit = "" },
		"adapter missing":        func(c *SourceConfig) {},
		"endpoint host mismatch": func(c *SourceConfig) { c.AllowedHosts = []string{"elsewhere.example.test"} },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := source
			mutate(&candidate)
			adapters := []SourceAdapter{fixtureAdapter{id: candidate.ID}}
			if name == "adapter missing" {
				adapters = nil
			}
			if got := NewRegistry([]SourceConfig{candidate}, adapters).Sources(); len(got) != 0 {
				t.Fatalf("invalid source was registered: %+v", got)
			}
		})
	}
}

func TestFixtureAdapterProducesValidatedListingAndSourceAttribution(t *testing.T) {
	registry := NewRegistry([]SourceConfig{compliantSource("fixture")}, []SourceAdapter{fixtureAdapter{id: "fixture"}})
	registry.fetchPayload = func(_ context.Context, _ SourceConfig) ([]byte, error) {
		return []byte(`[{"title":"  Backend   Engineer ","company":" Acme ","location":"Remote","listing_url":"https://jobs.example.test/42","keywords":["Go"]}]`), nil
	}
	fetchedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	items, err := registry.Fetch(context.Background(), "fixture", fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	want := Listing{
		Title: "Backend Engineer", Company: "Acme", Location: "Remote", ListingURL: "https://jobs.example.test/42",
		Keywords: []string{"Go"}, RemotePolicy: RemoteUnspecified, VisaSponsorship: VisaUnspecified,
		SourceID: "fixture", SourceName: "Fixture source", FetchedAt: fetchedAt,
		FreshnessAt: fetchedAt, FreshnessSLA: 72 * time.Hour,
		Attributions: []Attribution{{SourceID: "fixture", SourceName: "Fixture source", FetchedAt: fetchedAt, ListingURL: "https://jobs.example.test/42"}},
	}
	if len(items) != 1 || items[0].ContentHash == "" {
		t.Fatalf("parsed listing count or content hash invalid: %#v", items)
	}
	want.ContentHash = items[0].ContentHash
	want.DuplicateCount = 1
	if !reflect.DeepEqual(items[0], want) {
		t.Fatalf("parsed listings = %#v, want %#v", items, []Listing{want})
	}
}

func TestDeduplicateOnlyMergesConservativeMatches(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	base := Listing{Title: "Backend Engineer", Company: "Acme", Location: "Remote", ListingURL: "https://a.example.test/job/1", FetchedAt: now, FreshnessAt: now, Keywords: []string{"Go"}, Attributions: []Attribution{{SourceID: "a", SourceName: "A", FetchedAt: now, ListingURL: "https://a.example.test/job/1"}}}
	duplicate := base
	duplicate.SourceID = "b"
	duplicate.SourceName = "B"
	duplicate.ListingURL = base.ListingURL
	duplicate.FetchedAt = now.Add(time.Hour)
	duplicate.FreshnessAt = duplicate.FetchedAt
	duplicate.Keywords = []string{"SQL"}
	duplicate.Attributions = []Attribution{{SourceID: "b", SourceName: "B", FetchedAt: duplicate.FetchedAt, ListingURL: duplicate.ListingURL}}
	distinct := duplicate
	distinct.Title = "Software Engineer"
	distinct.ListingURL = base.ListingURL
	distinct.Attributions = []Attribution{{SourceID: "c", SourceName: "C", FetchedAt: now, ListingURL: base.ListingURL}}

	got := Deduplicate([]Listing{base, duplicate, distinct})
	if len(got) != 2 {
		t.Fatalf("deduplicated count = %d, want 2", len(got))
	}
	if got[0].Title != "Backend Engineer" || !got[0].FetchedAt.Equal(duplicate.FetchedAt) || len(got[0].Attributions) != 2 || !reflect.DeepEqual(got[0].Keywords, []string{"Go", "SQL"}) {
		t.Fatalf("merged listing = %+v", got[0])
	}
	if got[1].Title != "Software Engineer" {
		t.Fatalf("distinct role was merged: %+v", got)
	}
}

func TestMatchExplainsOnlyMatchedPreferencesInStableOrder(t *testing.T) {
	listing := Listing{Title: "Go backend engineer", Company: "Acme", Location: "Remote", RemotePolicy: Remote, VisaSponsorship: VisaYes, SalaryMin: int64ptr(120000), Keywords: []string{"Go", "Postgres"}}
	prefs := Preferences{RoleKeywords: []string{"Go", "backend"}, Locations: []string{"Remote"}, RemotePolicy: Remote, VisaRequired: true, SalaryMin: int64ptr(100000)}
	want := []string{"role: Go", "role: backend", "location: Remote", "remote: remote", "visa sponsorship", "salary meets minimum"}
	for range 3 {
		if got := MatchReasons(listing, prefs); !reflect.DeepEqual(got, want) {
			t.Fatalf("match reasons = %v, want %v", got, want)
		}
	}
}

func TestFreshnessUsesSourceSLAAndLabelsStale(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	listing := Listing{FetchedAt: now.Add(-time.Hour), FreshnessAt: now.Add(-73 * time.Hour), FreshnessSLA: 72 * time.Hour}
	if got := Freshness(listing, now); got != FreshnessStale {
		t.Fatalf("freshness = %q, want %q", got, FreshnessStale)
	}
	listing.FreshnessAt = now.Add(-time.Hour)
	if got := Freshness(listing, now); got != FreshnessFresh {
		t.Fatalf("freshness = %q, want %q", got, FreshnessFresh)
	}
}

func int64ptr(value int64) *int64 { return &value }

type recordingPublisher struct {
	published []Listing
	health    map[string]string
}

func (p *recordingPublisher) Publish(_ context.Context, _ SourceConfig, items []Listing) error {
	p.published = append(p.published, items...)
	return nil
}

func (p *recordingPublisher) SetHealth(_ context.Context, sourceID, health string) error {
	if p.health == nil {
		p.health = map[string]string{}
	}
	p.health[sourceID] = health
	return nil
}

func TestRefreshPublishesOnSuccessAndDegradesOnFailure(t *testing.T) {
	registry := NewRegistry([]SourceConfig{compliantSource("fixture")}, []SourceAdapter{fixtureAdapter{id: "fixture"}})
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	publisher := &recordingPublisher{}

	registry.fetchPayload = func(context.Context, SourceConfig) ([]byte, error) {
		return []byte(`[{"title":"Engineer","company":"Acme","location":"Remote","listing_url":"https://jobs.example.test/1"}]`), nil
	}
	if err := registry.Refresh(context.Background(), publisher, "fixture", now); err != nil || len(publisher.published) != 1 {
		t.Fatalf("refresh success err=%v published=%d", err, len(publisher.published))
	}

	registry.fetchPayload = func(context.Context, SourceConfig) ([]byte, error) { return nil, errors.New("HTTP 503") }
	if err := registry.Refresh(context.Background(), publisher, "fixture", now); err == nil {
		t.Fatal("refresh failure was not reported")
	}
	if publisher.health["fixture"] != "degraded" || len(publisher.published) != 1 {
		t.Fatalf("failed refresh must degrade the source without publishing: health=%v published=%d", publisher.health, len(publisher.published))
	}
	if err := registry.Refresh(context.Background(), publisher, "unknown", now); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("unregistered refresh error = %v", err)
	}
}

func TestParseContractRejectsListingsOutsideTheContract(t *testing.T) {
	registry := NewRegistry([]SourceConfig{compliantSource("fixture")}, []SourceAdapter{fixtureAdapter{id: "fixture"}})
	for name, payload := range map[string]string{
		"missing title":        `[{"title":" ","company":"Acme","listing_url":"https://jobs.example.test/1"}]`,
		"off-host listing":     `[{"title":"Engineer","company":"Acme","listing_url":"https://apply.elsewhere.test/1"}]`,
		"http listing":         `[{"title":"Engineer","company":"Acme","listing_url":"http://jobs.example.test/1"}]`,
		"unknown remote value": `[{"title":"Engineer","company":"Acme","listing_url":"https://jobs.example.test/1","remote_policy":"anywhere"}]`,
		"negative salary":      `[{"title":"Engineer","company":"Acme","listing_url":"https://jobs.example.test/1","salary_min":-1}]`,
	} {
		t.Run(name, func(t *testing.T) {
			registry.fetchPayload = func(context.Context, SourceConfig) ([]byte, error) { return []byte(payload), nil }
			if _, err := registry.Fetch(context.Background(), "fixture", time.Now()); err == nil {
				t.Fatal("listing outside the parsing contract was accepted")
			}
		})
	}
}

func TestContentHashChangesWhenAnyParsedFieldChanges(t *testing.T) {
	base := Listing{Title: "Engineer", Company: "Acme", Location: "Remote", ListingURL: "https://jobs.example.test/1", Keywords: []string{"Go"}}
	changedSalary := base
	changedSalary.SalaryMin = int64ptr(100000)
	changedVisa := base
	changedVisa.VisaSponsorship = VisaYes
	if canonicalHash(base) == canonicalHash(changedSalary) || canonicalHash(base) == canonicalHash(changedVisa) {
		t.Fatal("a changed parsed field must produce a new content hash")
	}
	// An equal listing built separately (fresh slices) must hash the same, so
	// the hash depends on content and not on slice identity or map order.
	again := base
	again.Keywords = []string{"Go"}
	if canonicalHash(base) != canonicalHash(again) {
		t.Fatal("content hash is not deterministic")
	}
}

func TestPreferencesValidationBoundsValues(t *testing.T) {
	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = "role " + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	for name, prefs := range map[string]Preferences{
		"too many roles":     {RoleKeywords: tooMany},
		"unknown policy":     {RemotePolicy: "anywhere"},
		"negative salary":    {SalaryMin: int64ptr(-1)},
		"duplicate location": {Locations: []string{"Remote", " remote "}},
		"control character":  {RoleKeywords: []string{"Go\nSQL"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := prefs.Validate(); err == nil {
				t.Fatal("invalid preferences were accepted")
			}
		})
	}
	if err := (Preferences{RoleKeywords: []string{"Go"}, Locations: []string{"Remote"}, RemotePolicy: Remote}).Validate(); err != nil {
		t.Fatalf("valid preferences rejected: %v", err)
	}
}

func TestDeduplicateReplacesTheWholeListingWhenANewerOneWins(t *testing.T) {
	old := Listing{ID: "1", ExternalID: "a", SourceID: "one", Title: "Engineer", Company: "Acme", ListingURL: "https://jobs.example.test/1", FreshnessAt: time.Unix(100, 0)}
	newer := old
	newer.ID, newer.ExternalID, newer.SourceID, newer.FreshnessAt = "2", "b", "two", time.Unix(200, 0)
	for _, items := range [][]Listing{{old, newer}, {newer, old}} {
		got := Deduplicate(items)
		if len(got) != 1 || got[0].ID != "2" || got[0].ExternalID != "b" || got[0].SourceID != "two" || got[0].DuplicateCount != 2 {
			t.Fatalf("deduplicated = %+v", got)
		}
	}
}
