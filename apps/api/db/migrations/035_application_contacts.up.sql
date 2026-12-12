-- People the owner has dealt with at an employer (recruiters, referrers,
-- interviewers), recorded per application. Additive and forward-only.
--
-- The owner types every value; nothing is looked up or inferred. Contacts are
-- third-party personal data, so they are owner-scoped, exported with the
-- account, and erased with it. The account_deletion_guard trigger serializes
-- writes with erasure like every other owner table, and RLS has no direct
-- client policies: the backend role is the only writer. Rows cascade with their
-- application.
--
-- Rollback refuses while any contact exists so user-authored data is never
-- dropped silently.

CREATE TABLE public.application_contacts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 120),
    title text NOT NULL DEFAULT '' CHECK (length(title) <= 120),
    email text NOT NULL DEFAULT '' CHECK (length(email) <= 254),
    link text NOT NULL DEFAULT '' CHECK (length(link) <= 2048),
    notes text NOT NULL DEFAULT '' CHECK (length(notes) <= 1000),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX application_contacts_owner_app_idx
    ON public.application_contacts (user_id, application_id, created_at, id);

ALTER TABLE public.application_contacts ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.application_contacts
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
