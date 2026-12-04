DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM public.resume_job_snapshots
        WHERE source_kind <> 'paste' OR source_url <> ''
    ) THEN
        RAISE EXCEPTION 'cannot roll back URL snapshot support while fetched snapshots exist';
    END IF;
END $$;

ALTER TABLE public.resume_job_snapshots
    DROP CONSTRAINT resume_job_snapshots_source_kind_check,
    DROP CONSTRAINT resume_job_snapshots_source_url_check;

ALTER TABLE public.resume_job_snapshots
    ADD CONSTRAINT resume_job_snapshots_source_kind_check CHECK (source_kind = 'paste'),
    ADD CONSTRAINT resume_job_snapshots_source_url_check CHECK (source_url = '');
