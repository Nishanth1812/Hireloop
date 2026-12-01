DO $$
BEGIN
 IF EXISTS (SELECT 1 FROM public.intake_aliases) THEN
  RAISE EXCEPTION 'cannot remove forwarding aliases while user data exists';
 END IF;
 IF EXISTS (SELECT 1 FROM public.intake_evidence WHERE source_type = 'forwarded') THEN
  RAISE EXCEPTION 'cannot remove forwarded evidence while user data exists';
 END IF;
END $$;
ALTER TABLE public.intake_evidence DROP CONSTRAINT intake_evidence_source_type_check_v2;
ALTER TABLE public.intake_evidence ADD CONSTRAINT intake_evidence_source_type_check
 CHECK (source_type IN ('paste', 'upload'));
DROP TABLE public.intake_aliases;
