-- Phase 3, increments 1-2: reviewed master résumé and evidence library.
--
-- Additive and forward-only. No existing table or row is changed. Two new
-- owner-scoped tables hold the only data this increment creates:
--
-- * resume_master has one row per owner, keyed by the verified owner id. The
--   résumé is stored as bounded, structured sections rather than an opaque
--   blob, so a later review/diff can address one section at a time. The
--   "other" array is explicit: text the extractor did not recognise is kept
--   verbatim for the user to place, never guessed into a section.
-- * resume_evidence_items holds user-authored evidence with a closed type set.
--   An optional attachment is metadata only (filename, size, content type);
--   no file bytes and no parsed content are stored or inspected here.
--
-- Every array is a jsonb array with a bounded length; element-level bounds and
-- all enum/URL validation are enforced again in Go before any write. The same
-- account_deletion_guard trigger as every other owner-scoped table serializes
-- writes with erasure and rejects writes for tombstoned owners. RLS is enabled
-- with no direct client policies: the backend role is the only writer.
--
-- Rollback refuses while either table has rows. A reviewed master or an
-- evidence item is user-authored content, so dropping it would be an
-- unannounced data loss. Export first, then reverse once both are empty.

CREATE TABLE public.resume_master (
    user_id text PRIMARY KEY,
    summary text NOT NULL DEFAULT '' CHECK (length(summary) <= 4000),
    experience jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(experience) = 'array'
                    THEN jsonb_array_length(experience) <= 100 ELSE false END),
    education jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(education) = 'array'
                    THEN jsonb_array_length(education) <= 100 ELSE false END),
    projects jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(projects) = 'array'
                    THEN jsonb_array_length(projects) <= 100 ELSE false END),
    skills jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(skills) = 'array'
                    THEN jsonb_array_length(skills) <= 200 ELSE false END),
    certifications jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(certifications) = 'array'
                    THEN jsonb_array_length(certifications) <= 100 ELSE false END),
    other jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(other) = 'array'
                    THEN jsonb_array_length(other) <= 2000 ELSE false END),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE public.resume_master ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.resume_master
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

CREATE TABLE public.resume_evidence_items (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    item_type text NOT NULL CHECK (item_type IN
        ('project', 'internship', 'coursework', 'certification', 'other')),
    title text NOT NULL CHECK (length(trim(title)) BETWEEN 1 AND 300),
    description text NOT NULL DEFAULT '' CHECK (length(description) <= 4000),
    dates text NOT NULL DEFAULT '' CHECK (length(dates) <= 200),
    skills jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (CASE WHEN jsonb_typeof(skills) = 'array'
                    THEN jsonb_array_length(skills) <= 50 ELSE false END),
    link text NOT NULL DEFAULT '' CHECK (length(link) <= 2000),
    -- Three nullable columns describe an attachment the caller already has.
    -- This increment stores no bytes, opens no file and parses no document.
    attachment_filename text,
    attachment_size_bytes bigint,
    attachment_content_type text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT resume_evidence_attachment_shape CHECK (
        (attachment_filename IS NULL AND attachment_size_bytes IS NULL
         AND attachment_content_type IS NULL)
        OR (attachment_filename IS NOT NULL
            AND length(attachment_filename) BETWEEN 1 AND 200
            AND attachment_size_bytes IS NOT NULL
            AND attachment_size_bytes BETWEEN 1 AND 20971520
            AND attachment_content_type IS NOT NULL
            AND length(attachment_content_type) BETWEEN 1 AND 100)
    )
);

CREATE INDEX resume_evidence_owner_created_idx
    ON public.resume_evidence_items (user_id, created_at DESC, id DESC);

CREATE INDEX resume_evidence_owner_type_idx
    ON public.resume_evidence_items (user_id, item_type, created_at DESC, id DESC);

ALTER TABLE public.resume_evidence_items ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.resume_evidence_items
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
