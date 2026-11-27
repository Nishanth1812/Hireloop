-- Phase 1 incremental: records which email address the candidate used on an
-- application.
--
-- This is a single optional, user-entered field on applications. It is
-- UNVERIFIED: adding it neither proves ownership nor connects an inbox, and it
-- is never used to deliver notifications. Reminder delivery always resolves the
-- owner's Clerk-verified primary email from the Backend API at send time.
--
-- The column is nullable and additive, so existing rows stay valid with no
-- backfill. The API reads it with COALESCE(..., '') and treats an empty value
-- as "not recorded"; no value is invented for existing applications. The length
-- bound mirrors the Go validation so the database rejects the same oversized
-- input the API does.
--
-- Rollback: the column is additive and unused by older code paths, so this
-- migration is safe to reverse. It discards any recorded application email;
-- export first if those values are still needed:
--   ALTER TABLE public.applications DROP COLUMN IF EXISTS application_email;

ALTER TABLE public.applications
    ADD COLUMN application_email text
        CHECK (application_email IS NULL OR length(trim(application_email)) <= 200);
