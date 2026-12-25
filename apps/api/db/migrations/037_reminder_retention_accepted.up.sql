-- Include 'accepted' jobs in reminder payload and pending-event retention
-- cleanup (followup to migration 012).
--
-- Jobs that remain in 'accepted' (for example when webhooks are unconfigured
-- or a delivery event is missed) previously retained recipient addresses,
-- subjects and message bodies indefinitely. Applying the same 7-day retention
-- window to 'accepted' jobs bounds stored PII while still covering Resend's
-- 24-hour idempotency retention and late delivery webhooks.
--
-- Rollback: restore the migration 012 definition of
-- public.cleanup_reminder_retention() (see 037_reminder_retention_accepted.down.sql).

CREATE OR REPLACE FUNCTION public.cleanup_reminder_retention()
RETURNS TABLE(deleted_payloads int, deleted_pending_events int)
LANGUAGE plpgsql
AS $$
DECLARE
    payload_cutoff timestamptz := now() - interval '7 days';
    event_cutoff timestamptz := now() - interval '7 days';
    payload_count int;
    superseded_count int;
    event_count int;
BEGIN
    -- 1. Delete delivery payloads for accepted and terminal jobs older than 7 days.
    DELETE FROM public.reminder_delivery_payloads dp
    USING public.reminder_jobs rj
    WHERE dp.job_id = rj.id
      AND rj.delivery_state IN ('accepted', 'delivered', 'exhausted', 'suppressed', 'permanent_failed')
      AND rj.updated_at < payload_cutoff;

    GET DIAGNOSTICS payload_count = ROW_COUNT;

    -- 2. Delete delivery payloads for superseded versions (rescheduled or
    --    version-bumped jobs) regardless of job state.
    DELETE FROM public.reminder_delivery_payloads dp
    USING public.reminder_jobs rj
    WHERE dp.job_id = rj.id
      AND dp.delivery_version < rj.delivery_version;

    GET DIAGNOSTICS superseded_count = ROW_COUNT;
    payload_count := payload_count + superseded_count;

    -- 3. Delete pending email events older than 7 days that will never
    --    apply to the live job (accepted/terminal, rescheduled, or uncorrelated).
    --    Applied/ignored events are kept as durable evidence.
    DELETE FROM public.reminder_email_events ee
    WHERE ee.resolution = 'pending'
      AND ee.received_at < event_cutoff
      AND (
          EXISTS (
              SELECT 1 FROM public.reminder_jobs rj
              WHERE rj.id = ee.job_id
                AND (
                    rj.delivery_state IN ('accepted', 'delivered', 'exhausted', 'suppressed', 'permanent_failed')
                    OR rj.delivery_version <> COALESCE(ee.delivery_version, 0)
                )
          )
          OR ee.job_id IS NULL
      );

    GET DIAGNOSTICS event_count = ROW_COUNT;

    RETURN QUERY SELECT payload_count, event_count;
END;
$$;

GRANT EXECUTE ON FUNCTION public.cleanup_reminder_retention() TO CURRENT_USER;
