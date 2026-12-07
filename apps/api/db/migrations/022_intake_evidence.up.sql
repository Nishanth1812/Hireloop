-- Phase 2, Increment 1: manual paste/text intake evidence.
--
-- One new owner-scoped table holds the *minimum* a reviewer needs: bounded
-- header metadata, a sanitized excerpt of at most 2 KB, a one-way content
-- digest, and a seven-day retention deadline. The submitted message body is
-- never stored. Attachments are never opened; the metadata only records that
-- one was noticed in part headers.
--
-- The table is additive: no existing table or row is changed. It is covered by
-- the same deletion guard as every other owner-scoped table, so a tombstoned
-- owner cannot create new evidence and account deletion erases what exists.
--
-- Retention is enforced by cleanup_intake_evidence_retention(), which deletes
-- only rows past retention_until and takes the owner advisory lock before
-- deletion so it cannot interleave with an in-flight capture.
--
-- Rollback: the down migration refuses to run while evidence remains, because
-- dropping the table would discard captured excerpts before their retention
-- window has passed.

CREATE TABLE public.intake_evidence (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    source_type text NOT NULL CHECK (source_type IN ('paste', 'upload')),
    subject text NOT NULL DEFAULT '' CHECK (length(subject) <= 500),
    from_address text NOT NULL DEFAULT '' CHECK (length(from_address) <= 500),
    date_header text NOT NULL DEFAULT '' CHECK (length(date_header) <= 500),
    message_id text NOT NULL DEFAULT '' CHECK (length(message_id) <= 500),
    excerpt text NOT NULL CHECK (length(excerpt) BETWEEN 1 AND 2048),
    content_hash text NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    retention_until timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX intake_evidence_owner_created_idx
    ON public.intake_evidence (user_id, created_at DESC, id DESC);

CREATE INDEX intake_evidence_retention_idx
    ON public.intake_evidence (retention_until);

ALTER TABLE public.intake_evidence ENABLE ROW LEVEL SECURITY;

-- Deletion guard: serialize against account erasure and reject writes for
-- tombstoned owners, exactly as migration 019 does for CSV import records.
CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.intake_evidence
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

CREATE OR REPLACE FUNCTION public.cleanup_intake_evidence_retention()
RETURNS int
LANGUAGE plpgsql
AS $$
DECLARE
    owner text;
    deleted int;
BEGIN
    FOR owner IN
        SELECT DISTINCT user_id FROM public.intake_evidence
        WHERE retention_until <= now() ORDER BY user_id
    LOOP
        PERFORM pg_advisory_xact_lock(hashtext(owner)::bigint);
    END LOOP;
    DELETE FROM public.intake_evidence WHERE retention_until <= now();
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END $$;

GRANT EXECUTE ON FUNCTION public.cleanup_intake_evidence_retention() TO CURRENT_USER;
