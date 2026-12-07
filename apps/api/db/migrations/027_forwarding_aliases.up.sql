CREATE TABLE public.intake_aliases (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 user_id text NOT NULL,
 token_hash text NOT NULL CHECK (token_hash ~ '^[0-9a-f]{64}$'),
 status text NOT NULL CHECK (status IN ('active', 'rotated', 'revoked')),
 created_at timestamptz NOT NULL DEFAULT now(),
 retired_at timestamptz
);
CREATE UNIQUE INDEX intake_aliases_token_hash_key ON public.intake_aliases (token_hash);
CREATE UNIQUE INDEX intake_aliases_owner_active ON public.intake_aliases (user_id) WHERE status = 'active';
ALTER TABLE public.intake_aliases ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER account_deletion_guard BEFORE INSERT OR UPDATE ON public.intake_aliases
 FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
DO $$
DECLARE constraint_name text;
BEGIN
 SELECT conname INTO constraint_name FROM pg_constraint
 WHERE conrelid = 'public.intake_evidence'::regclass AND contype = 'c'
 AND pg_get_constraintdef(oid) LIKE '%source_type%';
 IF constraint_name IS NULL THEN RAISE EXCEPTION 'source_type constraint missing'; END IF;
 EXECUTE format('ALTER TABLE public.intake_evidence DROP CONSTRAINT %I', constraint_name);
END $$;
ALTER TABLE public.intake_evidence ADD CONSTRAINT intake_evidence_source_type_check_v2
 CHECK (source_type IN ('paste', 'upload', 'forwarded'));
