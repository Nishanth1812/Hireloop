-- Rollback removes the intake evidence table, its deletion guard and its
-- retention cleanup function. It refuses to run while any evidence remains:
-- those excerpts may still be inside their seven-day retention window, so
-- dropping them would be an unannounced data loss.

DO $$
DECLARE
    remaining int;
BEGIN
    SELECT count(*) INTO remaining FROM public.intake_evidence;
    IF remaining > 0 THEN
        RAISE EXCEPTION 'intake_evidence table is not empty (% rows); refusing to drop', remaining;
    END IF;
END $$;

DROP FUNCTION IF EXISTS public.cleanup_intake_evidence_retention();
DROP TRIGGER IF EXISTS account_deletion_guard ON public.intake_evidence;
DROP TABLE IF EXISTS public.intake_evidence;
