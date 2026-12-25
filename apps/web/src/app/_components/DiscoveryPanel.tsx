"use client";

import { useEffect, useRef, useState } from "react";
import { DiscoveryHTTPError } from "@/lib/discovery";
import type { DiscoveryPage, DiscoveryPreferencesInput, DiscoverySaveResult, DiscoveryPreferences } from "@/lib/discovery";
import { DiscoveryCard } from "./DiscoveryCard";
import { DiscoveryPreferencesPanel } from "./DiscoveryPreferencesPanel";

type Props = {
  load: () => Promise<DiscoveryPage>;
  savePreferences: (input: DiscoveryPreferencesInput) => Promise<DiscoveryPreferences>;
  saveListing: (listingID: string) => Promise<DiscoverySaveResult>;
  // onSaved lets the tracker refresh so the new SAVED entry appears there.
  onSaved?: () => void;
};

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "Job discovery could not be updated.";
}

export function DiscoveryPanel({ load, savePreferences, saveListing, onSaved }: Props) {
  const actions = useRef({ load, savePreferences, saveListing, onSaved });
  const [page, setPage] = useState<DiscoveryPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");
  const [saved, setSaved] = useState<string[]>([]);

  function refresh() {
    setLoading(true);
    return actions.current.load()
      .then((next) => { setPage(next); setUnavailable(false); setError(""); setConflict(false); })
      .catch((caught) => {
        setUnavailable(caught instanceof DiscoveryHTTPError && caught.status === 503);
        setError(messageOf(caught));
      })
      .finally(() => setLoading(false));
  }

  useEffect(() => {
    let current = true;
    void actions.current.load()
      .then((next) => { if (current) { setPage(next); } })
      .catch((caught) => {
        if (!current) return;
        setUnavailable(caught instanceof DiscoveryHTTPError && caught.status === 503);
        setError(messageOf(caught));
      })
      .finally(() => { if (current) setLoading(false); });
    return () => { current = false; };
  }, []);

  async function submitPreferences(input: DiscoveryPreferencesInput) {
    setBusy("preferences"); setError(""); setNotice(""); setConflict(false);
    try {
      await actions.current.savePreferences(input);
      setNotice("Preferences saved. Listings were updated.");
      await refresh();
    } catch (caught) {
      setConflict(caught instanceof DiscoveryHTTPError && caught.status === 409);
      setError(messageOf(caught));
    } finally {
      setBusy("");
    }
  }

  async function confirmSave(listingID: string) {
    setBusy(listingID); setError(""); setNotice("");
    try {
      const result = await actions.current.saveListing(listingID);
      setSaved((items) => items.includes(listingID) ? items : [...items, listingID]);
      setNotice(result.already_saved
        ? "That role is already in your tracker as Saved."
        : "Saved to your tracker as Saved. Nothing was applied for you.");
      actions.current.onSaved?.();
    } catch (caught) {
      setError(messageOf(caught));
    } finally {
      setBusy("");
    }
  }

  const degraded = page?.degraded_sources ?? [];

  return (
    <section className="discovery-panel" aria-labelledby="discovery-heading" aria-busy={loading || !!busy}>
      <h2 id="discovery-heading">Job discovery</h2>
      <p className="muted">
        Listings come only from configured sources. Each one links to the original posting in a new tab. Saving adds a Saved
        entry to your tracker; Hireloop never applies for you.
      </p>

      {loading && !page && <p role="status">Loading job discovery…</p>}

      {unavailable && (
        <p className="message error-message" role="alert">Job discovery is unavailable right now. Your tracker is unaffected.</p>
      )}

      {page?.no_sources_configured && (
        <div className="discovery-empty" role="status">
          <strong>No job sources are configured.</strong>
          <p className="muted">
            Discovery shows nothing until a source with written reuse permission is set up. The tracker, intake and tailoring work as usual.
          </p>
        </div>
      )}

      {degraded.length > 0 && (
        <p className="message" role="status">
          Source temporarily unavailable: {degraded.map((source) => source.name).join(", ")}. Your saved roles are unaffected.
        </p>
      )}

      {page && (
        <DiscoveryPreferencesPanel
          key={page.preferences.stamp}
          preferences={page.preferences}
          sources={page.sources}
          saving={busy === "preferences"}
          error={conflict ? error : ""}
          conflict={conflict}
          onSave={(input) => void submitPreferences(input)}
          onReload={() => void refresh()}
        />
      )}

      {page && !page.no_sources_configured && page.items.length === 0 && (
        <p className="muted" role="status">No listings match your preferences yet.</p>
      )}

      {page && page.items.length > 0 && (
        <ul className="discovery-list" aria-label="Job listings">
          {page.items.map((listing) => (
            <li key={listing.id}>
              <DiscoveryCard
                listing={listing}
                saved={saved.includes(listing.id)}
                busy={busy === listing.id}
                onSave={(item) => void confirmSave(item.id)}
              />
            </li>
          ))}
        </ul>
      )}

      {error && !conflict && !unavailable && <p className="message error-message" role="alert">{error}</p>}
      {notice && <p className="message success-message" role="status">{notice}</p>}
    </section>
  );
}
