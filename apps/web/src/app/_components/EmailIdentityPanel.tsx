"use client";

import { useEffect, useRef, useState } from "react";
import type { FormEvent } from "react";
import type { EmailIdentity } from "@/lib/api";

type Props = {
  get: () => Promise<EmailIdentity[]>;
  add: (email: string, label: string) => Promise<EmailIdentity>;
  verify: (id: string, code: string) => Promise<EmailIdentity>;
  resend: (id: string) => Promise<EmailIdentity>;
  onIdentitiesChange: (identities: EmailIdentity[] | null) => void;
};

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "Email identity could not be updated.";
}

export function EmailIdentityPanel({ get, add, verify, resend, onIdentitiesChange }: Props) {
  const actions = useRef({ get, add, verify, resend, onIdentitiesChange });
  const [identities, setIdentities] = useState<EmailIdentity[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [email, setEmail] = useState("");
  const [label, setLabel] = useState("");
  const [codes, setCodes] = useState<Record<string, string>>({});

  useEffect(() => {
    let current = true;
    void actions.current.get().then((items) => {
      if (!current) return;
      setIdentities(items);
      actions.current.onIdentitiesChange(items);
    }).catch((caught) => {
      if (!current) return;
      setError(messageOf(caught));
      actions.current.onIdentitiesChange(null);
    }).finally(() => { if (current) setLoading(false); });
    return () => { current = false; };
  }, []);

  function saveIdentity(identity: EmailIdentity, success: string) {
    const next = identities.some((item) => item.id === identity.id)
      ? identities.map((item) => item.id === identity.id ? identity : item)
      : [...identities, identity];
    setIdentities(next);
    actions.current.onIdentitiesChange(next);
    setNotice(success);
    setError("");
  }

  async function submitAdd(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setBusy("add"); setError(""); setNotice("");
    try {
      const identity = await actions.current.add(email.trim(), label.trim());
      saveIdentity(identity, "Verification email sent. The code expires in 10 minutes.");
      setEmail(""); setLabel("");
    } catch (caught) { setError(messageOf(caught)); }
    finally { setBusy(""); }
  }

  async function updateIdentity(id: string, action: "verify" | "resend") {
    setBusy(`${id}:${action}`); setError(""); setNotice("");
    try {
      const identity = action === "verify"
        ? await actions.current.verify(id, codes[id] ?? "")
        : await actions.current.resend(id);
      saveIdentity(identity, action === "verify" ? "Email address verified." : "A new verification code was sent. It expires in 10 minutes.");
      if (action === "verify") setCodes((items) => ({ ...items, [id]: "" }));
    } catch (caught) { setError(messageOf(caught)); }
    finally { setBusy(""); }
  }

  return (
    <section className="account-data-controls" aria-labelledby="email-identities-heading" aria-busy={loading || !!busy}>
      <h2 id="email-identities-heading">Verified application emails</h2>
      <p className="muted">Verify that you control an address used on an application. This does not connect an inbox or send notifications.</p>
      {loading ? <p role="status">Loading email identities…</p> : identities.length ? (
        <ul className="email-identity-list">
          {identities.map((identity) => (
            <li key={identity.id}>
              <strong>{identity.label}</strong> · <span>{identity.email_address}</span> · <span>{identity.verified ? "Verified" : "Unverified"}</span>
              {!identity.verified && (
                <>
                  <form className="email-identity-verify" onSubmit={(event) => { event.preventDefault(); void updateIdentity(identity.id, "verify"); }}>
                    <label htmlFor={`email-identity-code-${identity.id}`}>Verification code for {identity.email_address}</label>
                    <input
                      id={`email-identity-code-${identity.id}`}
                      inputMode="text"
                      autoComplete="one-time-code"
                      maxLength={32}
                      autoCapitalize="none"
                      value={codes[identity.id] ?? ""}
                      disabled={!!busy}
                      onChange={(event) => setCodes((items) => ({ ...items, [identity.id]: event.target.value }))}
                    />
                    <button className="button primary" type="submit" disabled={!!busy || !(codes[identity.id] ?? "").trim()}>
                      {busy === `${identity.id}:verify` ? "Verifying…" : "Verify email"}
                    </button>
                  </form>
                  <button className="button quiet" type="button" disabled={!!busy} onClick={() => void updateIdentity(identity.id, "resend")}>
                    {busy === `${identity.id}:resend` ? "Sending…" : "Resend code"}
                  </button>
                </>
              )}
            </li>
          ))}
        </ul>
      ) : !error ? <p className="muted" role="status">No application email identities yet.</p> : null}
      <form className="application-form email-identity-add" onSubmit={(event) => void submitAdd(event)}>
        <label htmlFor="email-identity-address">Email address</label>
        <input id="email-identity-address" name="email_address" type="email" autoComplete="email" maxLength={200} required value={email} disabled={!!busy} onChange={(event) => setEmail(event.target.value)} />
        <label htmlFor="email-identity-label">Label</label>
        <input id="email-identity-label" name="label" maxLength={80} required value={label} disabled={!!busy} onChange={(event) => setLabel(event.target.value)} placeholder="e.g. Personal" />
        <button className="button primary" type="submit" disabled={!!busy || loading}>{busy === "add" ? "Sending…" : "Add email and send code"}</button>
      </form>
      {error && <p className="message error-message" role="alert">{error}</p>}
      {notice && <p className="message success-message" role="status">{notice}</p>}
    </section>
  );
}
