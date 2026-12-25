-- Restore pre-039 indexes.
CREATE INDEX IF NOT EXISTS reminder_provider_emails_job_idx
    ON public.reminder_provider_emails (job_id, delivery_version);

DROP INDEX IF EXISTS public.account_deletions_pending_retry_idx;
DROP INDEX IF EXISTS public.reminder_jobs_user_task_idx;

DROP INDEX IF EXISTS public.reminder_jobs_claim_idx;
CREATE INDEX reminder_jobs_claim_idx
    ON public.reminder_jobs (due_at);
