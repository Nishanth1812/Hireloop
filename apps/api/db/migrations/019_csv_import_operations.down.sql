-- Rollback removes the CSV import operation table, its deletion guard and its
-- cleanup function. It refuses to run while the table is non-empty, because
-- dropping it would lose the keys that protect intentional reimport semantics.

DO $$
DECLARE
    remaining int;
BEGIN
    SELECT count(*) INTO remaining FROM public.csv_import_operations;
    IF remaining > 0 THEN
        RAISE EXCEPTION 'csv_import_operations table is not empty (% rows); refusing to drop', remaining;
    END IF;
END $$;

DROP FUNCTION IF EXISTS public.cleanup_csv_import_operations(interval);
DROP TRIGGER IF EXISTS account_deletion_guard ON public.csv_import_operations;
DROP TABLE IF EXISTS public.csv_import_operations;
