-- Phase 1 CSV import: durable operation record for idempotent batch confirmation.
--
-- The operation record stores the owner, a random operation ID chosen by the
-- client, a SHA-256 digest of the exact selected payload, and the resulting
-- application IDs. This enables:
--   * Lost-response retry: same owner + same ID + same digest returns record
--   * Conflict rejection: same owner + same ID + different digest is rejected
--   * Intentional reimport: a different ID is a new operation, even for the
--     exact same rows
-- No raw CSV or preview payload is stored.
--
-- The key is (user_id, id): the operation ID is owner-scoped, so two owners may
-- independently use the same random UUID without blocking each other. The
-- primary key IS the uniqueness boundary that serializes concurrent requests
-- for the same owner and operation: the loser of INSERT ... ON CONFLICT waits
-- for the winner to commit, then reads its recorded result. A plain unique id
-- would instead let one owner's UUID collide with another owner's operation.
--
-- The table is owner-scoped and covered by the account deletion guard trigger.
-- Reconciliation erases these records along with all other owner data, and
-- export includes the non-sensitive fields of any still-retained record.
--
-- Retention is bounded by cleanup_csv_import_operations(): records older than
-- the replay window are deleted, so a retry after the window is a new operation
-- and the client must generate a fresh ID. Cleanup takes the same owner
-- advisory lock as the write and deletion paths before deleting, so it cannot
-- interleave with a confirmation still in flight for that owner.
--
-- Rollback: DROP FUNCTION and DROP TABLE. The down migration refuses to run
-- while the table is non-empty, because dropping it would discard the keys that
-- protect intentional reimport semantics.

CREATE TABLE public.csv_import_operations (
    user_id text NOT NULL,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    request_digest text NOT NULL CHECK (request_digest ~ '^[0-9a-f]{64}$'),
    result_ids uuid[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, id)
);

-- Cleanup scans by age; the PK already serves owner + operation lookups.
CREATE INDEX csv_import_operations_created_at_idx
    ON public.csv_import_operations (created_at);

ALTER TABLE public.csv_import_operations ENABLE ROW LEVEL SECURITY;

-- Deletion guard: serialize against account erasure and reject writes for
-- tombstoned owners. The same advisory lock is taken by the deletion path.
CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.csv_import_operations
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();

-- Bounded replay window. The only purpose of an operation record is to make a
-- lost response retryable; it is not a second copy of the application data.
-- Once the window passes, replay is no longer promised and the caller must
-- start a new operation with a fresh random ID. Owners are locked in sorted
-- order so two cleanup runs cannot deadlock against each other.
CREATE OR REPLACE FUNCTION public.cleanup_csv_import_operations(retention interval DEFAULT interval '7 days')
RETURNS int
LANGUAGE plpgsql
AS $$
DECLARE
    cutoff timestamptz := now() - retention;
    owner text;
    deleted int;
BEGIN
    FOR owner IN
        SELECT DISTINCT user_id FROM public.csv_import_operations
        WHERE created_at < cutoff ORDER BY user_id
    LOOP
        PERFORM pg_advisory_xact_lock(hashtext(owner)::bigint);
    END LOOP;
    DELETE FROM public.csv_import_operations WHERE created_at < cutoff;
    GET DIAGNOSTICS deleted = ROW_COUNT;
    RETURN deleted;
END $$;

GRANT EXECUTE ON FUNCTION public.cleanup_csv_import_operations(interval) TO CURRENT_USER;
