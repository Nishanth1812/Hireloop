DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM public.resume_tailored_versions)
       OR EXISTS (SELECT 1 FROM public.resume_suggestion_decisions) THEN
        RAISE EXCEPTION 'tailored version data exists; refusing to drop';
    END IF;
END $$;

DROP TRIGGER IF EXISTS resume_tailored_versions_immutable ON public.resume_tailored_versions;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_tailored_versions;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_suggestion_decisions;
DROP FUNCTION IF EXISTS public.prevent_resume_tailored_version_update();
DROP TABLE IF EXISTS public.resume_tailored_versions;
DROP TABLE IF EXISTS public.resume_suggestion_decisions;
ALTER TABLE public.resume_suggestions DROP CONSTRAINT IF EXISTS resume_suggestions_owner_identity;
ALTER TABLE public.resume_tailor_requests DROP CONSTRAINT IF EXISTS resume_tailor_requests_owner_identity;
