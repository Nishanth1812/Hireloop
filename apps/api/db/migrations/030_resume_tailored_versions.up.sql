ALTER TABLE public.resume_tailor_requests
    ADD CONSTRAINT resume_tailor_requests_owner_identity UNIQUE (id, user_id, application_id);
ALTER TABLE public.resume_suggestions
    ADD CONSTRAINT resume_suggestions_owner_identity UNIQUE (id, request_id, user_id);

CREATE TABLE public.resume_suggestion_decisions (
    user_id text NOT NULL,
    suggestion_id uuid NOT NULL PRIMARY KEY,
    request_id uuid NOT NULL,
    decision text NOT NULL CHECK (decision IN ('accepted', 'rejected', 'edited')),
    edited_proposed text,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (suggestion_id, request_id, user_id)
        REFERENCES public.resume_suggestions (id, request_id, user_id) ON DELETE CASCADE,
    CHECK ((decision = 'edited' AND edited_proposed IS NOT NULL AND length(trim(edited_proposed)) BETWEEN 1 AND 1000 AND octet_length(edited_proposed) <= 1000)
        OR (decision <> 'edited' AND edited_proposed IS NULL))
);
CREATE INDEX resume_suggestion_decisions_owner_request_idx
    ON public.resume_suggestion_decisions (user_id, request_id, created_at);

CREATE TABLE public.resume_tailored_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
    request_id uuid NOT NULL,
    snapshot_id uuid NOT NULL REFERENCES public.resume_job_snapshots(id) ON DELETE CASCADE,
    master_updated_at timestamptz NOT NULL,
    provider_id text NOT NULL CHECK (provider_id = 'mock'),
    model text NOT NULL CHECK (length(model) BETWEEN 1 AND 100),
    job_hash text NOT NULL CHECK (job_hash ~ '^[0-9a-f]{64}$'),
    sections jsonb NOT NULL CHECK (jsonb_typeof(sections) = 'object' AND octet_length(sections::text) <= 1048576),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, request_id),
    FOREIGN KEY (request_id, user_id, application_id)
        REFERENCES public.resume_tailor_requests (id, user_id, application_id) ON DELETE CASCADE,
    CHECK (CASE WHEN jsonb_typeof(sections->'experience') = 'array' THEN jsonb_array_length(sections->'experience') <= 100 ELSE false END),
    CHECK (CASE WHEN jsonb_typeof(sections->'education') = 'array' THEN jsonb_array_length(sections->'education') <= 100 ELSE false END),
    CHECK (CASE WHEN jsonb_typeof(sections->'projects') = 'array' THEN jsonb_array_length(sections->'projects') <= 100 ELSE false END),
    CHECK (CASE WHEN jsonb_typeof(sections->'skills') = 'array' THEN jsonb_array_length(sections->'skills') <= 200 ELSE false END),
    CHECK (CASE WHEN jsonb_typeof(sections->'certifications') = 'array' THEN jsonb_array_length(sections->'certifications') <= 100 ELSE false END),
    CHECK (CASE WHEN jsonb_typeof(sections->'other') = 'array' THEN jsonb_array_length(sections->'other') <= 2000 ELSE false END)
);
CREATE INDEX resume_tailored_versions_owner_app_idx
    ON public.resume_tailored_versions (user_id, application_id, created_at DESC, id);

CREATE FUNCTION public.prevent_resume_tailored_version_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'tailored versions are immutable';
END;
$$;

ALTER TABLE public.resume_suggestion_decisions ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER account_deletion_guard BEFORE INSERT OR UPDATE ON public.resume_suggestion_decisions
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

ALTER TABLE public.resume_tailored_versions ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER account_deletion_guard BEFORE INSERT OR UPDATE ON public.resume_tailored_versions
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
CREATE TRIGGER resume_tailored_versions_immutable BEFORE UPDATE ON public.resume_tailored_versions
    FOR EACH ROW EXECUTE FUNCTION public.prevent_resume_tailored_version_update();
