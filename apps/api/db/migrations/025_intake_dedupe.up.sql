-- Phase 2, increment 6: duplicate and retry handling.
--
-- Additive and forward-only. One nullable column holds a deterministic,
-- owner-scoped dedupe key and a unique index makes a repeated capture a no-op
-- at the database boundary. Owner scoping lives in the index key
-- (user_id, dedupe_key), never in the hash itself, so the same text for two
-- owners can never collide. PostgreSQL treats NULLs as distinct in a unique
-- index, so legacy rows written before this migration may keep a NULL key
-- without blocking each other; retention cleanup removes them as usual.
-- Physical rows are the only key holders: once an expired row is deleted the
-- same evidence can be captured again with a fresh retention window.
--
-- The derivation mirrors intake.DedupeKey exactly:
--   * a normalized provider Message-ID wins, because it survives transport
--     copies that only rewrite envelope/relay identifiers;
--   * otherwise sha256 over a lower-cased subject, from address and the
--     already-computed content hash, separated by ASCII unit separator (U+001F),
--     which cleanField() strips from stored headers and so cannot occur inside
--     a field. sha256()/convert_to() are built into PostgreSQL 14+; no
--     extension is needed and no new PII or message body is stored.
--
-- Deletion guard and retention cleanup from migrations 022/023 are untouched.

ALTER TABLE public.intake_evidence
    ADD COLUMN dedupe_key text;

-- Backfill rows that already exist. A pre-existing duplicate group has no
-- single row that represents the capture: keep the first and leave the rest
-- unlinked rather than failing the migration or discarding a row.
UPDATE public.intake_evidence
SET dedupe_key = encode(sha256(convert_to(
    CASE
        WHEN btrim(lower(btrim(message_id, '<>'))) <> ''
            THEN 'message-id:' || btrim(lower(btrim(message_id, '<>')))
        ELSE 'content:' || lower(subject) || E'\x1f' || lower(from_address)
             || E'\x1f' || content_hash
    END, 'UTF8')), 'hex');

UPDATE public.intake_evidence
SET dedupe_key = NULL
WHERE id IN (
    SELECT id FROM (
        SELECT id, row_number() OVER (
            PARTITION BY user_id, dedupe_key ORDER BY created_at, id
        ) AS rn
        FROM public.intake_evidence
    ) ranked
    WHERE rn > 1
);

CREATE UNIQUE INDEX intake_evidence_owner_dedupe_key
    ON public.intake_evidence (user_id, dedupe_key);

-- A second capture that races the first is resolved by ON CONFLICT DO NOTHING
-- plus the owner advisory lock in intake.PostgresStore.Create; neither path
-- rewrites retention_until or review_status.
