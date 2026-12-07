-- Rollback: refuses to discard a recorded supersession. Both the event chain
-- and the pending proposal link are user-visible decisions; dropping either
-- would silently make a superseded deadline look current again. Export first,
-- then reverse once no linked row remains.

DO $$
DECLARE
    linked_events int;
    linked_proposals int;
BEGIN
    SELECT count(*) INTO linked_events
    FROM public.application_events WHERE supersedes_event_id IS NOT NULL;
    IF linked_events > 0 THEN
        RAISE EXCEPTION 'application_events holds % supersession links; refusing to reverse', linked_events;
    END IF;
    SELECT count(*) INTO linked_proposals
    FROM public.intake_proposals WHERE supersedes_event_id IS NOT NULL;
    IF linked_proposals > 0 THEN
        RAISE EXCEPTION 'intake_proposals holds % supersession links; refusing to reverse', linked_proposals;
    END IF;
END $$;

DROP INDEX IF EXISTS public.application_events_supersedes_idx;

ALTER TABLE public.intake_proposals
    DROP COLUMN IF EXISTS supersedes_event_id;

ALTER TABLE public.application_events
    DROP COLUMN IF EXISTS supersedes_event_id;
