"use client";

import { useEffect, useRef, useState } from "react";
import type { ForwardingAliasResponse } from "@/lib/api";

type Props = {
  get: () => Promise<ForwardingAliasResponse | null>;
  create: () => Promise<ForwardingAliasResponse>;
  rotate: () => Promise<ForwardingAliasResponse>;
  revoke: () => Promise<void>;
};

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "Forwarding alias could not be updated.";
}

export function ForwardingAliasPanel({ get, create, rotate, revoke }: Props) {
  const actions = useRef({ get, create, rotate, revoke });
  const [alias, setAlias] = useState<ForwardingAliasResponse["alias"] | null>(null);
  const [address, setAddress] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  useEffect(() => {
    let current = true;
    void actions.current.get().then((result) => { if (current) setAlias(result?.alias ?? null); })
      .catch((caught) => { if (current) setError(messageOf(caught)); })
      .finally(() => { if (current) setLoading(false); });
    return () => { current = false; };
  }, []);

  async function update(action: "create" | "rotate" | "revoke") {
    if (action !== "create" && !window.confirm(action === "rotate"
      ? "Rotate this address? The old address will stop receiving mail."
      : "Revoke this address? Forwarded email will stop being received.")) return;
    setBusy(true); setError(""); setNotice("");
    try {
      if (action === "revoke") {
        await actions.current.revoke(); setAlias(null); setAddress(""); setNotice("Forwarding address revoked.");
      } else {
        const result = await (action === "create" ? actions.current.create() : actions.current.rotate());
        setAlias(result.alias); setAddress(result.address ?? "");
        setNotice(action === "create" ? "Forwarding address created. Copy it now; it will not be shown again." : "Address rotated. Copy the new address now; it will not be shown again.");
      }
    } catch (caught) { setError(messageOf(caught)); }
    finally { setBusy(false); }
  }

  return (
    <section className="account-data-controls" aria-labelledby="forwarding-alias-heading">
      <h2 id="forwarding-alias-heading">Email forwarding</h2>
      <p className="muted">Forward recruiting emails to a private address to add them to your review inbox. Messages are suggestions; nothing is applied without your approval.</p>
      {loading ? <p role="status">Loading forwarding address…</p> : alias ? (
        <>
          <p>Active address: <code>{alias.masked}</code></p>
          <button className="button quiet" type="button" disabled={busy} onClick={() => void update("rotate")}>Rotate address</button>{" "}
          <button className="button quiet" type="button" disabled={busy} onClick={() => void update("revoke")}>Revoke address</button>
        </>
      ) : <><p className="muted">No forwarding alias is configured.</p><button className="button primary" type="button" disabled={busy || loading || !!error} onClick={() => void update("create")}>Create forwarding address</button></>}
      {address && <p role="status">New address (shown once): <code>{address}</code></p>}
      {error && <p className="message error-message" role="alert">{error}</p>}
      {notice && <p className="message success-message" role="status">{notice}</p>}
    </section>
  );
}
