DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.application_events WHERE task_id IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to roll back application_events.task_id: linked events exist';
    END IF;
END $$;

ALTER TABLE public.application_events DROP COLUMN IF EXISTS task_id;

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
        LIMIT 1000
        FOR UPDATE SKIP LOCKED
    )
    DELETE FROM public.intake_request_events events
    USING stale
    WHERE events.id = stale.id;
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END;
$$;
