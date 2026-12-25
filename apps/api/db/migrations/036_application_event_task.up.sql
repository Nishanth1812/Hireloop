-- Remember which task a confirmed review created or changed.
--
-- The link used to live only on intake_proposals, whose rows are deleted with
-- their evidence after seven days. A later reschedule then created a duplicate
-- task and a later cancellation could not be approved. The event ledger
-- outlives the evidence, so it carries the link; no message text is kept.
--
-- Like evidence_id and proposal_id this is a plain uuid. A foreign key with
-- ON DELETE SET NULL would update events during account erasure, which the
-- deletion guard rejects. Readers join tasks, so a stale id reads as no link.

ALTER TABLE public.application_events ADD COLUMN task_id uuid;

UPDATE public.application_events e
SET task_id = p.task_id
FROM public.intake_proposals p
WHERE p.event_id = e.id AND p.user_id = e.user_id AND p.task_id IS NOT NULL;

-- One hourly pass removed at most 1000 rows, so a busy deployment could only
-- fall behind. The bound stays, but far above what one hour can produce.
CREATE OR REPLACE FUNCTION public.cleanup_intake_request_events()
RETURNS integer
LANGUAGE plpgsql
AS $$
DECLARE
    deleted integer;
BEGIN
    WITH stale AS (
        SELECT id
        FROM public.intake_request_events
        WHERE created_at <= CASE
            WHEN replay_hash IS NULL THEN now() - interval '1 hour'
            ELSE now() - interval '11 minutes'
        END
        ORDER BY created_at, id
        LIMIT 50000
        FOR UPDATE SKIP LOCKED
    )
    DELETE FROM public.intake_request_events events
    USING stale
    WHERE events.id = stale.id;
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END;
$$;
