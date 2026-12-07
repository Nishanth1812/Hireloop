-- Refuse rollback while user-owned identity data exists.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.application_email_identities)
       OR EXISTS (SELECT 1 FROM public.application_email_identity_sends) THEN
        RAISE EXCEPTION 'refusing to roll back application email identities: user data exists';
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.application_email_identities;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.application_email_identity_sends;
DROP TABLE IF EXISTS public.application_email_identity_sends;
DROP TABLE IF EXISTS public.application_email_identities;
