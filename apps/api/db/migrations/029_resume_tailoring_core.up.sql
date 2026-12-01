CREATE TABLE public.resume_provider_consents (
    user_id text NOT NULL,
    provider_id text NOT NULL CHECK (provider_id = 'mock'),
    operation text NOT NULL CHECK (operation IN ('tailor_resume', 'parse_job', 'extract_email')),
    enabled boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, provider_id, operation)
);

CREATE TABLE public.resume_ai_budgets (
    user_id text NOT NULL,
    month date NOT NULL CHECK (extract(day FROM month) = 1),
    limit_units bigint NOT NULL DEFAULT 0 CHECK (limit_units BETWEEN 0 AND 1000000000),
    spent_units bigint NOT NULL DEFAULT 0 CHECK (spent_units BETWEEN 0 AND 1000000000),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, month)
);

CREATE TABLE public.resume_ai_calls (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
    snapshot_id uuid NOT NULL REFERENCES public.resume_job_snapshots(id) ON DELETE CASCADE,
    provider_id text NOT NULL CHECK (provider_id = 'mock'),
    model text NOT NULL CHECK (length(model) BETWEEN 1 AND 100),
    operation text NOT NULL CHECK (operation = 'tailor_resume'),
    prompt_hash text NOT NULL CHECK (prompt_hash ~ '^[0-9a-f]{64}$'),
    snapshot_hash text NOT NULL CHECK (snapshot_hash ~ '^[0-9a-f]{64}$'),
    master_updated_at timestamptz NOT NULL,
    nonce text NOT NULL CHECK (nonce ~ '^[0-9a-f]{32}$'),
    estimated_tokens_in integer NOT NULL CHECK (estimated_tokens_in BETWEEN 0 AND 1000000),
    estimated_tokens_out integer NOT NULL CHECK (estimated_tokens_out BETWEEN 0 AND 1000000),
    estimated_units bigint NOT NULL CHECK (estimated_units BETWEEN 0 AND 1000000),
    actual_tokens_in integer,
    actual_tokens_out integer,
    actual_units bigint,
    budget_month date CHECK (budget_month IS NULL OR extract(day FROM budget_month) = 1),
    outcome text NOT NULL DEFAULT 'estimated' CHECK (outcome IN ('estimated', 'pending', 'succeeded', 'rejected', 'failed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    CHECK (estimated_units = estimated_tokens_in + estimated_tokens_out),
    CHECK ((actual_tokens_in IS NULL AND actual_tokens_out IS NULL AND actual_units IS NULL)
        OR (actual_tokens_in IS NOT NULL AND actual_tokens_out IS NOT NULL AND actual_units IS NOT NULL
            AND actual_tokens_in BETWEEN 0 AND 1000000 AND actual_tokens_out BETWEEN 0 AND 1000000
            AND actual_units BETWEEN 0 AND 1000000)),
    CHECK ((outcome = 'estimated' AND used_at IS NULL AND budget_month IS NULL)
        OR (outcome <> 'estimated' AND used_at IS NOT NULL AND budget_month IS NOT NULL))
);
CREATE INDEX resume_ai_calls_owner_created_idx ON public.resume_ai_calls (user_id, created_at DESC, id);

CREATE TABLE public.resume_tailor_requests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
    snapshot_id uuid NOT NULL REFERENCES public.resume_job_snapshots(id) ON DELETE CASCADE,
    estimate_id uuid NOT NULL UNIQUE REFERENCES public.resume_ai_calls(id) ON DELETE CASCADE,
    master_updated_at timestamptz NOT NULL,
    provider_id text NOT NULL CHECK (provider_id = 'mock'),
    model text NOT NULL CHECK (length(model) BETWEEN 1 AND 100),
    prompt_hash text NOT NULL CHECK (prompt_hash ~ '^[0-9a-f]{64}$'),
    job_hash text NOT NULL CHECK (job_hash ~ '^[0-9a-f]{64}$'),
    generated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX resume_tailor_requests_owner_app_idx ON public.resume_tailor_requests (user_id, application_id, generated_at DESC, id);

CREATE TABLE public.resume_suggestions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    request_id uuid NOT NULL REFERENCES public.resume_tailor_requests(id) ON DELETE CASCADE,
    position integer NOT NULL CHECK (position BETWEEN 0 AND 49),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 8192),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (request_id, position)
);
CREATE INDEX resume_suggestions_owner_request_idx ON public.resume_suggestions (user_id, request_id, position);

DO $$
DECLARE table_name text;
BEGIN
    FOREACH table_name IN ARRAY ARRAY[
        'resume_provider_consents', 'resume_ai_budgets', 'resume_ai_calls',
        'resume_tailor_requests', 'resume_suggestions'
    ] LOOP
        EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', table_name);
        EXECUTE format('CREATE TRIGGER account_deletion_guard BEFORE INSERT OR UPDATE ON public.%I FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard()', table_name);
    END LOOP;
END $$;
