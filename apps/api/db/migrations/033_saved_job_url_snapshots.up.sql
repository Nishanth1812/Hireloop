ALTER TABLE public.resume_job_snapshots
    DROP CONSTRAINT resume_job_snapshots_source_kind_check,
    DROP CONSTRAINT resume_job_snapshots_source_url_check;

ALTER TABLE public.resume_job_snapshots
    ADD CONSTRAINT resume_job_snapshots_source_kind_check
        CHECK (source_kind IN ('paste', 'application_url')),
    ADD CONSTRAINT resume_job_snapshots_source_url_check
        CHECK (
            (source_kind = 'paste' AND source_url = '') OR
            (source_kind = 'application_url' AND source_url <> '' AND octet_length(source_url) <= 2000 AND source_url LIKE 'https://%')
        );
