-- Phase 4 discovery foundations (additive). The registry starts empty; a source
-- row can only be enabled when every compliance evidence field is recorded.
CREATE TABLE public.discovery_sources (
    id text PRIMARY KEY CHECK (length(btrim(id)) BETWEEN 1 AND 100),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 200),
    adapter_id text NOT NULL CHECK (length(btrim(adapter_id)) BETWEEN 1 AND 100),
    endpoint text NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 2000),
    allowed_hosts jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(allowed_hosts) = 'array'),
    enabled boolean NOT NULL DEFAULT false,
    permission_reference text,
    terms_url text,
    terms_checked_at timestamptz,
    freshness_sla_seconds integer CHECK (freshness_sla_seconds IS NULL OR freshness_sla_seconds > 0),
    cost_assessment_ref text,
    cost_per_fetch text,
    rate_limit text,
    health_state text NOT NULL DEFAULT 'healthy' CHECK (health_state IN ('healthy', 'degraded', 'removed')),
    last_fetched_at timestamptz,
    last_error text,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (
        NOT enabled OR (
            endpoint LIKE 'https://%' AND jsonb_array_length(allowed_hosts) > 0 AND
            permission_reference IS NOT NULL AND length(btrim(permission_reference)) > 0 AND
            terms_url LIKE 'https://%' AND terms_checked_at IS NOT NULL AND
            freshness_sla_seconds IS NOT NULL AND
            cost_assessment_ref IS NOT NULL AND length(btrim(cost_assessment_ref)) > 0 AND
            cost_per_fetch IS NOT NULL AND length(btrim(cost_per_fetch)) > 0 AND
            rate_limit IS NOT NULL AND length(btrim(rate_limit)) > 0
        )
    )
);

CREATE TABLE public.discovery_listings (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    source_id text NOT NULL REFERENCES public.discovery_sources(id) ON DELETE RESTRICT,
    external_id text,
    title text NOT NULL CHECK (length(btrim(title)) BETWEEN 1 AND 200),
    company text NOT NULL CHECK (length(btrim(company)) BETWEEN 1 AND 200),
    location text NOT NULL DEFAULT '' CHECK (length(location) <= 200),
    remote_policy text NOT NULL DEFAULT 'unspecified' CHECK (remote_policy IN ('on_site', 'hybrid', 'remote', 'unspecified')),
    salary_min bigint CHECK (salary_min IS NULL OR salary_min >= 0),
    salary_max bigint CHECK (salary_max IS NULL OR salary_max >= 0),
    salary_currency text NOT NULL DEFAULT '',
    visa_sponsorship text NOT NULL DEFAULT 'unspecified' CHECK (visa_sponsorship IN ('yes', 'no', 'unspecified')),
    posted_at timestamptz,
    fetched_at timestamptz NOT NULL,
    freshness_at timestamptz NOT NULL,
    listing_url text NOT NULL CHECK (length(listing_url) BETWEEN 1 AND 2000 AND listing_url LIKE 'https://%'),
    keywords jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(keywords) = 'array'),
    content_hash text NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (salary_min IS NULL OR salary_max IS NULL OR salary_max >= salary_min),
    UNIQUE (source_id, content_hash)
);

CREATE INDEX discovery_listings_freshness_idx ON public.discovery_listings (freshness_at DESC, id);
CREATE INDEX discovery_listings_source_freshness_idx ON public.discovery_listings (source_id, freshness_at DESC, id);
ALTER TABLE public.discovery_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.discovery_listings ENABLE ROW LEVEL SECURITY;

CREATE TABLE public.discovery_preferences (
    user_id text PRIMARY KEY,
    role_keywords jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(role_keywords) = 'array'),
    locations jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(locations) = 'array'),
    remote_policy text NOT NULL DEFAULT '' CHECK (remote_policy IN ('', 'on_site', 'hybrid', 'remote', 'unspecified')),
    visa_required boolean NOT NULL DEFAULT false,
    salary_min bigint CHECK (salary_min IS NULL OR salary_min >= 0),
    hidden_sources jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(hidden_sources) = 'array'),
    stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE public.discovery_saved_listings (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    listing_id uuid NOT NULL,
    application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
    attribution_snapshot jsonb NOT NULL CHECK (jsonb_typeof(attribution_snapshot) = 'array'),
    saved_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, listing_id),
    UNIQUE (user_id, application_id)
);

CREATE INDEX discovery_saved_listings_owner_idx ON public.discovery_saved_listings (user_id, saved_at DESC);
ALTER TABLE public.discovery_preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.discovery_saved_listings ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.discovery_preferences
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.discovery_saved_listings
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
