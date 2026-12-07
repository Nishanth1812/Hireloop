-- Rollback removes both résumé tables and their deletion guards. It refuses to
-- run while either table holds a row: a reviewed master or a library item is
-- user-authored content and dropping it would silently lose it. Export first,
-- then reverse once every row has been removed.

DO $$
DECLARE
    masters int;
    items int;
BEGIN
    SELECT count(*) INTO masters FROM public.resume_master;
    IF masters > 0 THEN
        RAISE EXCEPTION 'resume_master is not empty (% rows); refusing to drop', masters;
    END IF;
    SELECT count(*) INTO items FROM public.resume_evidence_items;
    IF items > 0 THEN
        RAISE EXCEPTION 'resume_evidence_items is not empty (% rows); refusing to drop', items;
    END IF;
END $$;

DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_evidence_items;
DROP TRIGGER IF EXISTS account_deletion_guard ON public.resume_master;
DROP TABLE IF EXISTS public.resume_evidence_items;
DROP TABLE IF EXISTS public.resume_master;
