-- Rollback: refuses to discard review decisions. A proposal, or an event that
-- was committed from one, is a user-approved record; silently dropping it
-- would be an unannounced data loss. Export first, then reverse once no review
-- remains.

DO $$
DECLARE
    proposals int;
    confirmed int;
BEGIN
    SELECT count(*) INTO proposals FROM public.intake_proposals;
    IF proposals > 0 THEN
        RAISE EXCEPTION 'intake_proposals is not empty (% rows); refusing to drop', proposals;
    END IF;
    SELECT count(*) INTO confirmed
    FROM public.application_events WHERE event_type = 'evidence_confirmed';
    IF confirmed > 0 THEN
        RAISE EXCEPTION 'application_events holds % evidence_confirmed rows; refusing to reverse', confirmed;
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.intake_proposals;
DROP TABLE IF EXISTS public.intake_proposal_matches;
DROP TABLE IF EXISTS public.intake_proposals;

ALTER TABLE public.application_events
    DROP COLUMN IF EXISTS proposal_id,
    DROP COLUMN IF EXISTS evidence_id;

DO $$
DECLARE
    constraint_name text;
BEGIN
    SELECT conname INTO constraint_name
    FROM pg_constraint
    WHERE conrelid = 'public.application_events'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%event_type%';
    IF constraint_name IS NOT NULL THEN
        EXECUTE format('ALTER TABLE public.application_events DROP CONSTRAINT %I', constraint_name);
    END IF;
END $$;

ALTER TABLE public.application_events
    ADD CONSTRAINT application_events_event_type_check
    CHECK (event_type IN ('created', 'stage_changed'));

ALTER TABLE public.intake_evidence
    DROP COLUMN IF EXISTS review_status;
