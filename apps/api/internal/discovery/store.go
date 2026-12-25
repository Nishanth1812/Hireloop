package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"hireloop/api/internal/applications"
)

var (
	ErrStalePreferences = errors.New("discovery: preferences changed; reload before saving")
	ErrListingNotFound  = errors.New("discovery: listing not found")
)

type ListResult struct {
	Items               []Listing       `json:"items"`
	Sources             []SourceSummary `json:"sources"`
	DegradedSources     []SourceSummary `json:"degraded_sources"`
	NoSourcesConfigured bool            `json:"no_sources_configured"`
	Preferences         Preferences     `json:"preferences"`
}

type SaveResult struct {
	Application  applications.Application `json:"application"`
	Attribution  []Attribution            `json:"attribution"`
	AlreadySaved bool                     `json:"already_saved"`
}

type PreferencesExport struct {
	RoleKeywords  []string     `json:"role_keywords"`
	Locations     []string     `json:"locations"`
	RemotePolicy  RemotePolicy `json:"remote_policy"`
	VisaRequired  bool         `json:"visa_required"`
	SalaryMin     *int64       `json:"salary_min,omitempty"`
	HiddenSources []string     `json:"hidden_sources"`
	UpdatedAt     time.Time    `json:"updated_at"`
}

type SavedListingExport struct {
	Company     string        `json:"company"`
	Role        string        `json:"role"`
	Attribution []Attribution `json:"attribution"`
	SavedAt     time.Time     `json:"saved_at"`
}

type PostgresStore struct{ DB *sql.DB }

func (s PostgresStore) GetPreferences(ctx context.Context, owner string) (Preferences, error) {
	if s.DB == nil || strings.TrimSpace(owner) == "" {
		return Preferences{}, errors.New("discovery: store and owner are required")
	}
	var prefs Preferences
	var roles, locations, hidden []byte
	err := s.DB.QueryRowContext(ctx, `SELECT role_keywords, locations, remote_policy, visa_required, salary_min, hidden_sources, stamp::text, updated_at
		FROM public.discovery_preferences WHERE user_id=$1`, owner).Scan(&roles, &locations, &prefs.RemotePolicy, &prefs.VisaRequired, &prefs.SalaryMin, &hidden, &prefs.Stamp, &prefs.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{RoleKeywords: []string{}, Locations: []string{}, HiddenSources: []string{}}, nil
	}
	if err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(roles, &prefs.RoleKeywords); err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(locations, &prefs.Locations); err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(hidden, &prefs.HiddenSources); err != nil {
		return Preferences{}, err
	}
	return prefs, nil
}

func (s PostgresStore) SavePreferences(ctx context.Context, owner, expectedStamp string, prefs Preferences) (Preferences, error) {
	if s.DB == nil || strings.TrimSpace(owner) == "" {
		return Preferences{}, errors.New("discovery: store and owner are required")
	}
	if err := prefs.Validate(); err != nil {
		return Preferences{}, err
	}
	prefs.RoleKeywords = normalizePreferences(prefs.RoleKeywords)
	prefs.Locations = normalizePreferences(prefs.Locations)
	prefs.HiddenSources = normalizePreferences(prefs.HiddenSources)
	roles, _ := json.Marshal(prefs.RoleKeywords)
	locations, _ := json.Marshal(prefs.Locations)
	hidden, _ := json.Marshal(prefs.HiddenSources)
	var result Preferences
	err := s.DB.QueryRowContext(ctx, `INSERT INTO public.discovery_preferences
		(user_id, role_keywords, locations, remote_policy, visa_required, salary_min, hidden_sources)
		VALUES ($1,$2::jsonb,$3::jsonb,$4,$5,$6,$7::jsonb)
		ON CONFLICT (user_id) DO UPDATE SET role_keywords=EXCLUDED.role_keywords, locations=EXCLUDED.locations,
		remote_policy=EXCLUDED.remote_policy, visa_required=EXCLUDED.visa_required, salary_min=EXCLUDED.salary_min,
		hidden_sources=EXCLUDED.hidden_sources, stamp=gen_random_uuid(), updated_at=now()
		WHERE public.discovery_preferences.stamp::text=$8
		RETURNING role_keywords, locations, remote_policy, visa_required, salary_min, hidden_sources, stamp::text, updated_at`,
		owner, roles, locations, prefs.RemotePolicy, prefs.VisaRequired, prefs.SalaryMin, hidden, expectedStamp).
		Scan(&roles, &locations, &result.RemotePolicy, &result.VisaRequired, &result.SalaryMin, &hidden, &result.Stamp, &result.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{}, ErrStalePreferences
	}
	if err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(roles, &result.RoleKeywords); err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(locations, &result.Locations); err != nil {
		return Preferences{}, err
	}
	if err := json.Unmarshal(hidden, &result.HiddenSources); err != nil {
		return Preferences{}, err
	}
	return result, nil
}

const listingRetentionDays = 30

type listingRow struct {
	ExternalID      string       `json:"external_id"`
	Title           string       `json:"title"`
	Company         string       `json:"company"`
	Location        string       `json:"location"`
	RemotePolicy    RemotePolicy `json:"remote_policy"`
	SalaryMin       *int64       `json:"salary_min"`
	SalaryMax       *int64       `json:"salary_max"`
	SalaryCurrency  string       `json:"salary_currency"`
	VisaSponsorship VisaPolicy   `json:"visa_sponsorship"`
	PostedAt        *time.Time   `json:"posted_at"`
	FetchedAt       time.Time    `json:"fetched_at"`
	FreshnessAt     time.Time    `json:"freshness_at"`
	ListingURL      string       `json:"listing_url"`
	Keywords        []string     `json:"keywords"`
	ContentHash     string       `json:"content_hash"`
}

func (s PostgresStore) Publish(ctx context.Context, source SourceConfig, items []Listing) error {
	if s.DB == nil || validateSourceConfig(source) != nil {
		return ErrSourceUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	hosts, _ := json.Marshal(source.AllowedHosts)
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.discovery_sources
		(id,name,adapter_id,endpoint,allowed_hosts,enabled,permission_reference,terms_url,terms_checked_at,
		 freshness_sla_seconds,cost_assessment_ref,cost_per_fetch,rate_limit,health_state,last_fetched_at,last_error,updated_at)
		VALUES ($1,$2,$3,$4,$5::jsonb,true,$6,$7,$8,$9,$10,$11,$12,'healthy',now(),NULL,now())
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name,adapter_id=EXCLUDED.adapter_id,endpoint=EXCLUDED.endpoint,
		allowed_hosts=EXCLUDED.allowed_hosts,enabled=true,permission_reference=EXCLUDED.permission_reference,
		terms_url=EXCLUDED.terms_url,terms_checked_at=EXCLUDED.terms_checked_at,
		freshness_sla_seconds=EXCLUDED.freshness_sla_seconds,cost_assessment_ref=EXCLUDED.cost_assessment_ref,
		cost_per_fetch=EXCLUDED.cost_per_fetch,rate_limit=EXCLUDED.rate_limit,health_state='healthy',last_fetched_at=now(),last_error=NULL,updated_at=now()`,
		source.ID, source.Name, source.AdapterID, source.Endpoint, hosts, source.Compliance.PermissionReference,
		source.Compliance.TermsURL, source.Compliance.TermsCheckedAt, int64(math.Ceil(source.Compliance.FreshnessSLA.Seconds())),
		source.Compliance.CostAssessmentRef, source.Compliance.CostPerFetch, source.Compliance.RateLimit); err != nil {
		return err
	}
	rows := make([]listingRow, 0, len(items))
	// One statement cannot update a row twice, so a repeated hash keeps the last.
	byHash := map[string]int{}
	for i := range items {
		if err := validateListing(&items[i], source, items[i].FetchedAt); err != nil {
			return err
		}
		item := items[i]
		row := listingRow{item.ExternalID, item.Title, item.Company, item.Location, item.RemotePolicy, item.SalaryMin, item.SalaryMax,
			item.SalaryCurrency, item.VisaSponsorship, item.PostedAt, item.FetchedAt, item.FreshnessAt, item.ListingURL, item.Keywords, item.ContentHash}
		if at, seen := byHash[item.ContentHash]; seen {
			rows[at] = row
			continue
		}
		byHash[item.ContentHash] = len(rows)
		rows = append(rows, row)
	}
	batch, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.discovery_listings
		(source_id,external_id,title,company,location,remote_policy,salary_min,salary_max,salary_currency,visa_sponsorship,
		 posted_at,fetched_at,freshness_at,listing_url,keywords,content_hash)
		SELECT $1,NULLIF(external_id,''),title,company,location,remote_policy,salary_min,salary_max,salary_currency,visa_sponsorship,
		 posted_at,fetched_at,freshness_at,listing_url,keywords,content_hash
		FROM jsonb_to_recordset($2::jsonb) AS t(external_id text,title text,company text,location text,remote_policy text,
		 salary_min bigint,salary_max bigint,salary_currency text,visa_sponsorship text,posted_at timestamptz,
		 fetched_at timestamptz,freshness_at timestamptz,listing_url text,keywords jsonb,content_hash text)
		ON CONFLICT (source_id,content_hash) DO UPDATE SET fetched_at=EXCLUDED.fetched_at,
		freshness_at=CASE WHEN public.discovery_listings.posted_at IS NULL THEN EXCLUDED.freshness_at ELSE public.discovery_listings.freshness_at END,
		updated_at=now()`, source.ID, string(batch)); err != nil {
		return err
	}
	// fetched_at moves on every sighting, so this drops only listings the source
	// stopped returning. Saved ones stay.
	if _, err := tx.ExecContext(ctx, `DELETE FROM public.discovery_listings l
		WHERE l.source_id=$1 AND l.fetched_at < now() - make_interval(days => $2)
		AND NOT EXISTS (SELECT 1 FROM public.discovery_saved_listings s WHERE s.listing_id=l.id)`, source.ID, listingRetentionDays); err != nil {
		return err
	}
	return tx.Commit()
}

func (s PostgresStore) SetHealth(ctx context.Context, sourceID, health string) error {
	if health != "healthy" && health != "degraded" && health != "removed" {
		return errors.New("discovery: invalid source health")
	}
	result, err := s.DB.ExecContext(ctx, `UPDATE public.discovery_sources SET health_state=$2, updated_at=now() WHERE id=$1`, sourceID, health)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrSourceUnavailable
	}
	return nil
}

func (s PostgresStore) List(ctx context.Context, owner string, now time.Time) (ListResult, error) {
	prefs, err := s.GetPreferences(ctx, owner)
	if err != nil {
		return ListResult{}, err
	}
	result := ListResult{Items: []Listing{}, Sources: []SourceSummary{}, DegradedSources: []SourceSummary{}, Preferences: prefs}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,health_state,COALESCE(last_fetched_at,'epoch'::timestamptz),freshness_sla_seconds
		FROM public.discovery_sources WHERE enabled ORDER BY id`)
	if err != nil {
		return ListResult{}, err
	}
	sources := map[string]SourceSummary{}
	for rows.Next() {
		var source SourceSummary
		if err := rows.Scan(&source.ID, &source.Name, &source.Health, &source.FetchedAt, &source.FreshnessSLA); err != nil {
			rows.Close()
			return ListResult{}, err
		}
		source.FreshnessSLA *= time.Second
		sources[source.ID] = source
		result.Sources = append(result.Sources, source)
		if source.Health == "degraded" {
			result.DegradedSources = append(result.DegradedSources, source)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ListResult{}, err
	}
	rows.Close()
	result.NoSourcesConfigured = len(result.Sources) == 0
	// Per-owner hides are applied in SQL so they cannot use up the page limit.
	// shortcut: one unpaginated page of the 500 freshest listings, upgrade to keyset paging when the corpus outgrows it
	rows, err = s.DB.QueryContext(ctx, `SELECT l.id::text,l.source_id,s.name,COALESCE(l.external_id,''),l.title,l.company,l.location,
		l.remote_policy,l.salary_min,l.salary_max,l.salary_currency,l.visa_sponsorship,l.posted_at,l.fetched_at,l.freshness_at,
		l.listing_url,l.keywords,l.content_hash,s.freshness_sla_seconds
		FROM public.discovery_listings l JOIN public.discovery_sources s ON s.id=l.source_id
		WHERE s.enabled AND s.health_state='healthy' AND NOT (l.source_id = ANY($1::text[]))
		AND (NOT $2 OR l.visa_sponsorship='yes')
		ORDER BY l.freshness_at DESC,l.id LIMIT 500`, hiddenSources(prefs), prefs.VisaRequired)
	if err != nil {
		return ListResult{}, err
	}
	for rows.Next() {
		var item Listing
		var keywords []byte
		var sla int64
		if err := rows.Scan(&item.ID, &item.SourceID, &item.SourceName, &item.ExternalID, &item.Title, &item.Company, &item.Location,
			&item.RemotePolicy, &item.SalaryMin, &item.SalaryMax, &item.SalaryCurrency, &item.VisaSponsorship, &item.PostedAt,
			&item.FetchedAt, &item.FreshnessAt, &item.ListingURL, &keywords, &item.ContentHash, &sla); err != nil {
			rows.Close()
			return ListResult{}, err
		}
		if err := json.Unmarshal(keywords, &item.Keywords); err != nil {
			rows.Close()
			return ListResult{}, err
		}
		item.FreshnessSLA = time.Duration(sla) * time.Second
		item.Attributions = []Attribution{{SourceID: item.SourceID, SourceName: item.SourceName, FetchedAt: item.FetchedAt, ListingURL: item.ListingURL}}
		item.Freshness = Freshness(item, now)
		item.MatchReasons = MatchReasons(item, prefs)
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ListResult{}, err
	}
	rows.Close()
	result.Items = Deduplicate(result.Items)
	for i := range result.Items {
		result.Items[i].Freshness = Freshness(result.Items[i], now)
		result.Items[i].MatchReasons = MatchReasons(result.Items[i], prefs)
	}
	sort.SliceStable(result.Items, func(i, j int) bool {
		if len(result.Items[i].MatchReasons) != len(result.Items[j].MatchReasons) {
			return len(result.Items[i].MatchReasons) > len(result.Items[j].MatchReasons)
		}
		if result.Items[i].Freshness != result.Items[j].Freshness {
			return result.Items[i].Freshness == FreshnessFresh
		}
		return result.Items[i].FreshnessAt.After(result.Items[j].FreshnessAt)
	})
	return result, nil
}

func (s PostgresStore) SaveToTracker(ctx context.Context, owner, listingID string) (SaveResult, error) {
	if s.DB == nil || strings.TrimSpace(owner) == "" {
		return SaveResult{}, errors.New("discovery: store and owner are required")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SaveResult{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, owner+"|"+listingID); err != nil {
		return SaveResult{}, err
	}
	var appID string
	var saved []byte
	err = tx.QueryRowContext(ctx, `SELECT application_id::text, attribution_snapshot FROM public.discovery_saved_listings WHERE user_id=$1 AND listing_id=$2`, owner, listingID).Scan(&appID, &saved)
	if err == nil {
		var attribution []Attribution
		if err := json.Unmarshal(saved, &attribution); err != nil {
			return SaveResult{}, err
		}
		app, err := applications.GetInTx(ctx, tx, owner, appID)
		if err != nil {
			return SaveResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return SaveResult{}, err
		}
		return SaveResult{Application: app, Attribution: attribution, AlreadySaved: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SaveResult{}, err
	}
	var item Listing
	var sla int64
	err = tx.QueryRowContext(ctx, `SELECT l.id::text,l.source_id,s.name,l.title,l.company,l.listing_url,l.fetched_at,s.freshness_sla_seconds
		FROM public.discovery_listings l JOIN public.discovery_sources s ON s.id=l.source_id
		WHERE l.id=$1 AND s.enabled AND s.health_state='healthy'`, listingID).
		Scan(&item.ID, &item.SourceID, &item.SourceName, &item.Title, &item.Company, &item.ListingURL, &item.FetchedAt, &sla)
	if errors.Is(err, sql.ErrNoRows) {
		return SaveResult{}, ErrListingNotFound
	}
	if err != nil {
		return SaveResult{}, err
	}
	item.FreshnessSLA = time.Duration(sla) * time.Second
	item.Attributions = []Attribution{{SourceID: item.SourceID, SourceName: item.SourceName, FetchedAt: item.FetchedAt, ListingURL: item.ListingURL}}
	app, err := (applications.PostgresStore{}).CreateInTx(ctx, tx, owner, applications.Input{Company: item.Company, Role: item.Title, Status: applications.StatusSaved, Source: "discovery", URL: item.ListingURL})
	if err != nil {
		return SaveResult{}, err
	}
	snapshot, _ := json.Marshal(item.Attributions)
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.discovery_saved_listings (user_id,listing_id,application_id,attribution_snapshot)
		VALUES ($1,$2,$3,$4::jsonb)`, owner, listingID, app.ID, snapshot); err != nil {
		return SaveResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SaveResult{}, err
	}
	return SaveResult{Application: app, Attribution: item.Attributions}, nil
}

func ExportPreferences(ctx context.Context, tx *sql.Tx, owners []string) ([]PreferencesExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT role_keywords,locations,remote_policy,visa_required,salary_min,hidden_sources,updated_at
		FROM public.discovery_preferences WHERE user_id=ANY($1::text[]) ORDER BY user_id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PreferencesExport{}
	for rows.Next() {
		var item PreferencesExport
		var roles, locations, hidden []byte
		if err := rows.Scan(&roles, &locations, &item.RemotePolicy, &item.VisaRequired, &item.SalaryMin, &hidden, &item.UpdatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(roles, &item.RoleKeywords); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(locations, &item.Locations); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(hidden, &item.HiddenSources); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func ExportSavedListings(ctx context.Context, tx *sql.Tx, owners []string) ([]SavedListingExport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.company,a.role,r.attribution_snapshot,r.saved_at
		FROM public.discovery_saved_listings r JOIN public.applications a ON a.id=r.application_id
		WHERE r.user_id=ANY($1::text[]) ORDER BY r.saved_at,r.id`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SavedListingExport{}
	for rows.Next() {
		var item SavedListingExport
		var snapshot []byte
		if err := rows.Scan(&item.Company, &item.Role, &snapshot, &item.SavedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(snapshot, &item.Attribution); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func normalizePreferences(values []string) []string {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.Join(strings.Fields(value), " ")
		key := strings.ToLower(value)
		if value != "" && !seen[key] {
			seen[key] = true
			result = append(result, value)
		}
	}
	return result
}

func (s PostgresStore) String() string {
	return fmt.Sprintf("discovery postgres store (%t)", s.DB != nil)
}

// hiddenSources is never nil so the array parameter always binds as text[].
func hiddenSources(prefs Preferences) []string {
	if prefs.HiddenSources == nil {
		return []string{}
	}
	return prefs.HiddenSources
}

// Store is the persistence surface the HTTP layer depends on. PostgresStore
// implements it; tests supply fakes.
type Store interface {
	List(ctx context.Context, owner string, now time.Time) (ListResult, error)
	GetPreferences(ctx context.Context, owner string) (Preferences, error)
	SavePreferences(ctx context.Context, owner, expectedStamp string, prefs Preferences) (Preferences, error)
	SaveToTracker(ctx context.Context, owner, listingID string) (SaveResult, error)
}

var _ Store = PostgresStore{}
