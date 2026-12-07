-- Phase 1, Increment 3: explicit Today task categories.
--
-- Additive and forward-only: one nullable column is added to tasks. Existing
-- rows keep NULL ("uncategorized") and need no backfill; older code paths keep
-- working unchanged. Only the two categories the user chooses explicitly are
-- stored. Must-do and Upcoming (7 days) are derived from the deadline by the
-- Today view and are deliberately never persisted, so a stored category can
-- never go stale when a deadline changes or time passes.
--
-- The CHECK allows only the two explicit values or NULL. The API maps an empty
-- category to NULL, so the wire's "" means "no explicit category" and a bogus
-- value is rejected at both layers.
--
-- Rollback: ALTER TABLE public.tasks DROP COLUMN IF EXISTS category;
-- This is safe to run repeatedly but permanently discards recorded categories;
-- export first if they are still needed.

ALTER TABLE public.tasks
    ADD COLUMN category text CHECK (
        category IS NULL OR category IN ('review_needed', 'waiting_on_employer')
    );
