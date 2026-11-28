-- Rollback removes only the additive category column. Older code paths keep
-- working with uncategorized tasks, but any recorded category is lost. Export
-- the tasks first if those values must be kept.

ALTER TABLE public.tasks DROP COLUMN IF EXISTS category;
