CREATE TABLE public.resume_job_snapshots (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 user_id text NOT NULL,
 application_id uuid NOT NULL REFERENCES public.applications(id) ON DELETE CASCADE,
 source_kind text NOT NULL CHECK (source_kind = 'paste'),
 source_url text NOT NULL DEFAULT '' CHECK (source_url = ''),
 text text NOT NULL CHECK (octet_length(text) BETWEEN 1 AND 65536),
 content_hash text NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
 char_count integer NOT NULL CHECK (char_count = char_length(text)),
 fetched_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX resume_job_snapshots_owner_idx ON public.resume_job_snapshots (user_id, fetched_at, id);
ALTER TABLE public.resume_job_snapshots ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER account_deletion_guard BEFORE INSERT OR UPDATE ON public.resume_job_snapshots FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
