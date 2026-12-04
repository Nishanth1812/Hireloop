-- Rollback: the down migration refuses to discard request guard history.
-- Share intake rate limits and signed-request replay protection across API instances.
-- Retain only owner IDs, purpose-scoped digests and timestamps; request bodies,
-- aliases and tokens are never stored.
CREATE TABLE public.intake_request_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id text NOT NULL,
    event_type text NOT NULL CHECK (event_type IN ('rate_limit', 'signed_replay')),
    bucket_hash bytea NOT NULL CHECK (octet_length(bucket_hash) = 32),
    replay_hash bytea CHECK (replay_hash IS NULL OR octet_length(replay_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((event_type = 'signed_replay') = (replay_hash IS NOT NULL))
);

CREATE INDEX intake_request_events_rate_window_idx
    ON public.intake_request_events (user_id, bucket_hash, created_at)
    WHERE event_type = 'rate_limit';
CREATE UNIQUE INDEX intake_request_events_replay_hash_key
    ON public.intake_request_events (replay_hash)
    WHERE replay_hash IS NOT NULL;
CREATE INDEX intake_request_events_created_at_idx
    ON public.intake_request_events (created_at, id);

ALTER TABLE public.intake_request_events ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.intake_request_events
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

-- At most 1000 expired rows are removed per worker pass. Rate windows last
-- at most one hour; signed request claims match the existing 11-minute window.
CREATE FUNCTION public.cleanup_intake_request_events()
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
