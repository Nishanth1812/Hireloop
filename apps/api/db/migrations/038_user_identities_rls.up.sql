-- Enable row level security on public.user_identities with no end-user
-- policies, matching every other owner table (e.g. migrations 031 and 035).
-- The backend/API role (table owner / service role) bypasses RLS, while direct
-- client roles have no access to identity bindings.
--
-- Rollback: ALTER TABLE public.user_identities DISABLE ROW LEVEL SECURITY;

ALTER TABLE public.user_identities ENABLE ROW LEVEL SECURITY;
