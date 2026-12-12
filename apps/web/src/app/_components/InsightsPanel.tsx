"use client";

import { useMemo } from "react";
import type { Application } from "@/lib/api";
import { applicationsPerWeek, sourceBreakdown } from "@/lib/insights";

// InsightsPanel summarises where applications came from and how many were sent
// each week. It states what was recorded and nothing more: no response rate is
// inferred from stage alone.
export function InsightsPanel({ applications }: { applications: Application[] }) {
  const sources = useMemo(() => sourceBreakdown(applications), [applications]);
  const weekly = useMemo(() => applicationsPerWeek(applications, new Date()), [applications]);
  const total = weekly.reduce((sum, count) => sum + count, 0);

  return (
    <section className="insights-panel" aria-labelledby="insights-heading">
      <h2 id="insights-heading">Where your applications go</h2>
      {sources.length === 0 ? <p className="muted">No applications yet.</p> : (
        <table className="insights-table">
          <caption className="visually-hidden">Applications by source</caption>
          <thead>
            <tr><th scope="col">Source</th><th scope="col">Total</th><th scope="col">Open</th><th scope="col">Interviewing</th><th scope="col">Offers</th><th scope="col">Closed</th></tr>
          </thead>
          <tbody>
            {sources.map((row) => (
              <tr key={row.source.toLowerCase()}>
                <th scope="row">{row.source}</th>
                <td>{row.total}</td><td>{row.open}</td><td>{row.interviewing}</td><td>{row.offers}</td><td>{row.closed}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="muted">
        Last 8 weeks, oldest first: {weekly.join(" · ")} ({total} with an applied date).
        Counts show recorded stages only; a closed application may or may not have reached an interview.
      </p>
    </section>
  );
}
