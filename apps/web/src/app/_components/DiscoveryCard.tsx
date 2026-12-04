"use client";

import { useState } from "react";
import { freshnessLabel, openableListingURL, remotePolicyLabel } from "@/lib/discovery";
import type { DiscoveryListing } from "@/lib/discovery";

type Props = {
  listing: DiscoveryListing;
  saved: boolean;
  busy: boolean;
  onSave: (listing: DiscoveryListing) => void;
};

function salaryLabel(listing: DiscoveryListing): string | null {
  // Salary is shown only when the source stated it explicitly.
  const { salary_min: min, salary_max: max, salary_currency: currency = "" } = listing;
  if (min == null && max == null) return null;
  const range = min != null && max != null && min !== max ? `${min.toLocaleString()}–${max.toLocaleString()}` : (min ?? max)!.toLocaleString();
  return `${currency ? `${currency} ` : ""}${range}`;
}

export function DiscoveryCard({ listing, saved, busy, onSave }: Props) {
  const [confirming, setConfirming] = useState(false);
  const href = openableListingURL(listing.listing_url);
  const titleID = `discovery-listing-${listing.id}`;
  const others = listing.attributions.filter((item) => item.source_id !== listing.source_id);
  const salary = salaryLabel(listing);
  const remote = remotePolicyLabel(listing.remote_policy);
  const matches = (listing.match_reasons ?? []).join(", ");

  return (
    <article className="discovery-card" aria-labelledby={titleID} aria-busy={busy}>
      <header className="discovery-card-head">
        <h3 id={titleID}>{listing.title}</h3>
        <p className="discovery-card-company">{listing.company}{listing.location ? ` · ${listing.location}` : ""}</p>
      </header>
      <ul className="discovery-badges" aria-label="Listing details">
        <li className="discovery-badge">Source: {listing.source_name}</li>
        <li className={`discovery-badge ${listing.freshness === "stale" ? "discovery-badge-stale" : ""}`}>
          {freshnessLabel(listing, new Date())}
        </li>
        {remote && <li className="discovery-badge">{remote}</li>}
        {salary && <li className="discovery-badge">Salary: {salary}</li>}
        {listing.visa_sponsorship === "yes" && <li className="discovery-badge">Visa sponsorship stated</li>}
      </ul>
      {matches ? (
        <p className="discovery-matches"><span className="discovery-matches-label">Why it matched:</span> {matches}</p>
      ) : (
        <p className="muted discovery-matches">No clear match with your preferences.</p>
      )}
      {others.length > 0 && (
        <p className="muted discovery-also">Also on: {others.map((item) => item.source_name).join(", ")}</p>
      )}
      <div className="discovery-card-actions">
        {href ? (
          <a className="application-link" href={href} target="_blank" rel="noopener noreferrer">
            View original posting<span className="visually-hidden"> (opens in a new tab)</span>
          </a>
        ) : (
          <span className="muted">Original link unavailable</span>
        )}
        {saved ? (
          <p className="discovery-saved" role="status">Saved to your tracker as Saved.</p>
        ) : confirming ? (
          <div className="discovery-confirm" role="group" aria-labelledby={`${titleID}-confirm`}>
            <p id={`${titleID}-confirm`}>
              Save “{listing.title}” to your tracker as Saved? This only adds a reference. Nothing is applied for you.
            </p>
            <button className="button primary" type="button" disabled={busy} autoFocus onClick={() => { setConfirming(false); onSave(listing); }}>
              {busy ? "Saving…" : "Confirm save"}
            </button>
            <button className="button quiet" type="button" disabled={busy} onClick={() => setConfirming(false)}>Cancel</button>
          </div>
        ) : (
          <button className="button quiet" type="button" disabled={busy} onClick={() => setConfirming(true)}>
            Save to tracker
          </button>
        )}
      </div>
    </article>
  );
}
