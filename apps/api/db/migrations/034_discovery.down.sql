DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.discovery_saved_listings)
       OR EXISTS (SELECT 1 FROM public.discovery_preferences)
       OR EXISTS (SELECT 1 FROM public.discovery_listings)
       OR EXISTS (SELECT 1 FROM public.discovery_sources) THEN
        RAISE EXCEPTION 'refusing to roll back discovery data';
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.discovery_saved_listings;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.discovery_preferences;
DROP TABLE IF EXISTS public.discovery_saved_listings;
DROP TABLE IF EXISTS public.discovery_preferences;
DROP TABLE IF EXISTS public.discovery_listings;
DROP TABLE IF EXISTS public.discovery_sources;
