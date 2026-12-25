-- Index improvements for reminder polling, owner scans, pending account
-- deletions, and duplicate index cleanup.
--
-- Changes:
--   1. Replace full reminder_jobs_claim_idx (due_at) with a partial index on
--      (due_at, id) matching ClaimDue's active delivery_state predicate so
--      historical terminal/accepted rows do not bloat the claim index.
--   2. Add reminder_jobs_user_task_idx (user_id, task_id) for owner-scoped
--      erasure/export scans and per-owner task lookups.
--   3. Add account_deletions_pending_retry_idx partial index matching
--      accounts.Store.Pending so retry polling does not scan completed
--      tombstones.
--   4. Drop reminder_provider_emails_job_idx (from migration 010), which is an
--      exact non-unique duplicate of unique index
--      reminder_provider_emails_job_version_idx (from migration 011) on
--      (job_id, delivery_version).
--
-- Rollback: see 039_reminder_and_deletion_indexes.down.sql.

DROP INDEX IF EXISTS public.reminder_jobs_claim_idx;
CREATE INDEX reminder_jobs_claim_idx
    ON public.reminder_jobs (due_at, id)
    WHERE delivery_state IN ('scheduled', 'leased', 'failed', 'uncertain');

CREATE INDEX IF NOT EXISTS reminder_jobs_user_task_idx
    ON public.reminder_jobs (user_id, task_id);

CREATE INDEX IF NOT EXISTS account_deletions_pending_retry_idx
    ON public.account_deletions (updated_at, created_at, clerk_subject)
    WHERE state = 'pending';

DROP INDEX IF EXISTS public.reminder_provider_emails_job_idx;
