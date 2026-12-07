-- Rollback: refuses to discard recorded dedupe links. Each non-null key is a
-- capture the owner may already have reviewed or had a proposal prepared for;
-- dropping it would let the same message be captured twice and create a second
-- proposal. Run retention cleanup and wait for the seven-day window to pass,
-- then reverse once no linked row remains. Null keys (legacy rows and legacy
-- duplicates) carry no decision and do not block rollback.

DO $$
DECLARE
    linked int;
BEGIN
    SELECT count(*) INTO linked
    FROM public.intake_evidence WHERE dedupe_key IS NOT NULL;
    IF linked > 0 THEN
        RAISE EXCEPTION 'intake_evidence holds % dedupe links; refusing to reverse', linked;
    END IF;
END $$;

DROP INDEX IF EXISTS public.intake_evidence_owner_dedupe_key;

ALTER TABLE public.intake_evidence
    DROP COLUMN IF EXISTS dedupe_key;
