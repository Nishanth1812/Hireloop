-- Refuse rollback while request guard history exists.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.intake_request_events) THEN
        RAISE EXCEPTION 'refusing to roll back intake request events: request history exists';
    END IF;
END $$;

DROP FUNCTION public.cleanup_intake_request_events();
DROP TRIGGER IF EXISTS account_deletion_guard ON public.intake_request_events;
DROP TABLE public.intake_request_events;
