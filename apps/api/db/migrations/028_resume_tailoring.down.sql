DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM public.resume_job_snapshots) THEN
  RAISE EXCEPTION 'resume_job_snapshots is not empty; refusing to drop';
 END IF;
END $$;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_job_snapshots;
DROP TABLE IF EXISTS public.resume_job_snapshots;
