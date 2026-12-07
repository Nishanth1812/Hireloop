-- Phase 2, increment 5: reschedule, cancellation and stale-reminder suppression.
--
-- Additive and forward-only. A reschedule is a new, append-only evidence-confirmed
-- event that names the earlier event it replaces. The earlier event is never
-- edited: it is presented as superseded in history because a later event points
-- at it. No historical date, status, note or timestamp is rewritten.
--
-- * application_events gains a nullable self-reference. ON DELETE SET NULL keeps
--   the existing application cascade and account deletion intact: erasing an
--   event never fails because another row still points at it.
-- * intake_proposals gains the same nullable link so the reviewer sees exactly
--   which event a proposal would supersede. The link is validated again at
--   approval time (same owner, same application) before any write.
--
-- Both tables already carry the account_deletion_guard trigger from migration
-- 017/023; new writes to these columns take the same owner lock as every other
-- owner-scoped write. No new table is introduced.

ALTER TABLE public.application_events
    ADD COLUMN supersedes_event_id uuid
        REFERENCES public.application_events(id) ON DELETE SET NULL;

CREATE INDEX application_events_supersedes_idx
    ON public.application_events (user_id, supersedes_event_id)
    WHERE supersedes_event_id IS NOT NULL;

ALTER TABLE public.intake_proposals
    ADD COLUMN supersedes_event_id uuid
        REFERENCES public.application_events(id) ON DELETE SET NULL;

-- A second approval that would follow this link must never be possible after a
-- rollback: the down migration refuses to discard recorded supersessions.
