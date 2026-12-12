DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.application_contacts) THEN
        RAISE EXCEPTION 'refusing to roll back application_contacts: contacts exist';
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.application_contacts;
DROP TABLE IF EXISTS public.application_contacts;
