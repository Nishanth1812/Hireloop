-- Phase 1 verified application email identities.
-- Rollback: the down migration refuses to discard any user-owned identity.
-- Verification challenges store only a SHA-256 digest of a random 128-bit code.
CREATE TABLE public.application_email_identities (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id text NOT NULL,
    email_address text NOT NULL
        CHECK (length(email_address) BETWEEN 3 AND 200 AND email_address = lower(btrim(email_address))),
    label text NOT NULL CHECK (length(btrim(label)) BETWEEN 1 AND 80),
    verification_code_hash bytea CHECK (verification_code_hash IS NULL OR octet_length(verification_code_hash) = 32),
    verification_expires_at timestamptz,
    verification_attempts integer NOT NULL DEFAULT 0 CHECK (verification_attempts BETWEEN 0 AND 5),
    verification_sent_at timestamptz,
    verified_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((verification_code_hash IS NULL) = (verification_expires_at IS NULL)),
    CHECK (verified_at IS NULL OR verification_code_hash IS NULL)
);

CREATE UNIQUE INDEX application_email_identities_owner_email_idx
    ON public.application_email_identities (user_id, lower(btrim(email_address)));
CREATE INDEX application_email_identities_send_limit_idx
    ON public.application_email_identities (user_id, verification_sent_at)
    WHERE verification_sent_at IS NOT NULL;

-- Retain only owner and send time so the hourly limit counts repeated sends
-- to the same address without storing verification codes or recipients.
CREATE TABLE public.application_email_identity_sends (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id text NOT NULL,
    sent_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX application_email_identity_sends_owner_time_idx
    ON public.application_email_identity_sends (user_id, sent_at);

ALTER TABLE public.application_email_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.application_email_identity_sends ENABLE ROW LEVEL SECURITY;

CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.application_email_identities
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
CREATE TRIGGER account_deletion_guard
    BEFORE INSERT OR UPDATE ON public.application_email_identity_sends
    FOR EACH ROW EXECUTE FUNCTION public.account_deletion_guard();
