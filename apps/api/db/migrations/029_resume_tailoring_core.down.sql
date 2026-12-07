DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM public.resume_suggestions)
       OR EXISTS (SELECT 1 FROM public.resume_tailor_requests)
       OR EXISTS (SELECT 1 FROM public.resume_ai_calls)
       OR EXISTS (SELECT 1 FROM public.resume_ai_budgets)
       OR EXISTS (SELECT 1 FROM public.resume_provider_consents) THEN
        RAISE EXCEPTION 'resume tailoring data exists; refusing to drop';
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_suggestions;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_tailor_requests;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_ai_calls;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_ai_budgets;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_provider_consents;
DROP TABLE IF EXISTS public.resume_suggestions;
DROP TABLE IF EXISTS public.resume_tailor_requests;
DROP TABLE IF EXISTS public.resume_ai_calls;
DROP TABLE IF EXISTS public.resume_ai_budgets;
DROP TABLE IF EXISTS public.resume_provider_consents;
