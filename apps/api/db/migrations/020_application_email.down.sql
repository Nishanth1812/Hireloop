-- Rollback removes only the additive application_email column. It is safe to
-- run repeatedly, but it permanently discards any values recorded in it.
-- Export the applications first if those unverified addresses are still needed.

ALTER TABLE public.applications DROP COLUMN IF EXISTS application_email;
