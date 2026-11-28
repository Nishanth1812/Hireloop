-- Phase 2, increments 2-3: deterministic, owner-scoped matching and a review
-- inbox with explicit user approval.
--
-- Additive and forward-only. Existing evidence, applications, events and tasks
-- are left exactly as they are; no deadline, stage or reminder is created here.
--
-- * intake_evidence gains a review status. It starts at CAPTURED. Only an
--   explicit user action can set SOURCE_VERIFIED_BY_USER or DISMISSED.
-- * application_events gains one append-only event type, evidence_confirmed,
--   and two nullable provenance columns. It remains the single immutable event
--   ledger; a review never invents a stage change or backdates an event.
-- * Two new owner-scoped tables hold proposals and their candidate matches.
--   A proposal is a position, never a committed state change. The UNIQUE
--   (user_id, evidence_id) key makes repeated "prepare review" calls idempotent
--   and stops a record from being overwritten.
--
-- Every write is guarded by the same account-deletion trigger as all other
-- owner-scoped tables. The down migration refuses to run while any proposal or
-- evidence-confirmed event remains, because dropping them would discard a
-- user's recorded review decisions.

ALTER TABLE public.intake_evidence
    ADD COLUMN review_status text NOT NULL DEFAULT 'CAPTURED'
        CHECK (review_status IN ('CAPTURED', 'SOURCE_VERIFIED_BY_USER', 'DISMISSED'));

-- Widen the ledger's event type check without dropping the existing constraint
-- by name: migration 016 discovered it dynamically, so its name is not stable.
DO $$
DECLARE
    constraint_name text;
BEGIN
    SELECT conname INTO constraint_name
    FROM pg_constraint
    WHERE conrelid = 'public.application_events'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%event_type%';
    IF constraint_name IS NOT NULL THEN
        EXECUTE format('ALTER TABLE public.application_events DROP CONSTRAINT %I', constraint_name);
    END IF;
END $$;

ALTER TABLE public.application_events
    ADD CONSTRAINT application_events_event_type_check
    CHECK (event_type IN ('created', 'stage_changed', 'evidence_confirmed'));

ALTER TABLE public.application_events
    ADD COLUMN evidence_id uuid,
    ADD COLUMN proposal_id uuid;

CREATE TABLE public.intake_proposals (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    evidence_id uuid NOT NULL REFERENCES public.intake_evidence(id) ON DELETE CASCADE,
    status text NOT NULL DEFAULT 'proposed'
        CHECK (status IN ('proposed', 'approved', 'dismissed')),
    -- "match" names an existing application; "new" asks the reviewer to supply
    -- a company and role before a saved application can be created.
    kind text NOT NULL CHECK (kind IN ('match', 'new')),
    -- Derived only from deterministic signals. "ambiguous" means a human must
    -- choose; it is never a numeric or machine-learned guess.
    confidence text NOT NULL CHECK (confidence IN ('high', 'ambiguous', 'none')),
    event_type text NOT NULL CHECK (event_type IN (
        'interview', 'offer', 'rejection', 'reschedule', 'cancellation', 'update')),
    title text NOT NULL CHECK (length(trim(title)) BETWEEN 1 AND 200),
    reason text NOT NULL CHECK (length(reason) <= 1000),
    application_id uuid,
    new_company text CHECK (new_company IS NULL OR length(trim(new_company)) BETWEEN 1 AND 200),
    new_role text CHECK (new_role IS NULL OR length(trim(new_role)) BETWEEN 1 AND 200),
    due_precision text NOT NULL DEFAULT 'none' CHECK (due_precision IN ('none', 'date', 'instant')),
    due_date date,
    due_local text,
    time_zone text,
    reminder_zone text,
    CONSTRAINT intake_proposals_deadline_shape CHECK (
        (due_precision = 'none'    AND due_date IS NULL AND due_local IS NULL AND time_zone IS NULL AND reminder_zone IS NULL) OR
        (due_precision = 'date'    AND due_date IS NOT NULL AND due_local IS NULL AND time_zone IS NULL) OR
        (due_precision = 'instant' AND due_date IS NULL AND due_local IS NOT NULL AND time_zone IS NOT NULL AND reminder_zone IS NULL)
    ),
    event_id uuid,
    task_id uuid,
    created_at timestamptz NOT NULL DEFAULT now(),
    decided_at timestamptz,
    CONSTRAINT intake_proposals_evidence_key UNIQUE (user_id, evidence_id)
);

CREATE INDEX intake_proposals_owner_status_idx
    ON public.intake_proposals (user_id, status, created_at DESC, id DESC);

ALTER TABLE public.intake_proposals ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.intake_proposals
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

-- Candidate applications are stored with the exact signals that produced them,
-- so the review inbox can show *why* each match was suggested. No raw message
-- body is stored here: signals are short, labelled facts.
CREATE TABLE public.intake_proposal_matches (
    proposal_id uuid NOT NULL REFERENCES public.intake_proposals(id) ON DELETE CASCADE,
    application_id uuid NOT NULL,
    signals jsonb NOT NULL DEFAULT '[]'::jsonb,
    rank int NOT NULL,
    PRIMARY KEY (proposal_id, application_id)
);

ALTER TABLE public.intake_proposal_matches ENABLE ROW LEVEL SECURITY;
