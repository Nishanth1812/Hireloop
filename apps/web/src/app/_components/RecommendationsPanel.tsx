"use client";

import { useMemo } from "react";
import type { Application } from "@/lib/api";
import { recommendNextSteps } from "@/lib/recommendations";
import type { RecommendationPriority } from "@/lib/recommendations";

const PRIORITY_LABEL: Record<RecommendationPriority, string> = {
  high: "High",
  medium: "Medium",
  low: "Low",
};

type Props = {
  applications: Application[];
  // "page" (default) notes that only the loaded page was considered.
  scope?: "page" | "all";
};

// RecommendationsPanel lists suggested next steps for the applications on the
// current page. It is advisory only: each item names the record it concerns
// and changes nothing until the owner acts on it in the tracker.
export function RecommendationsPanel({ applications, scope = "page" }: Props) {
  const recommendations = useMemo(() => recommendNextSteps(applications), [applications]);

  return (
    <section className="recommendations-panel" aria-labelledby="recommendations-heading">
      <h2 id="recommendations-heading">Suggested next steps</h2>
      {recommendations.length === 0 ? (
        <p className="muted">Nothing needs attention right now.</p>
      ) : (
        <ul className="recommendation-list">
          {recommendations.map((item) => (
            <li key={item.id} className={`recommendation recommendation-${item.priority}`}>
              <span className="recommendation-priority">
                <span className="visually-hidden">Priority: </span>
                {PRIORITY_LABEL[item.priority]}
              </span>
              <div>
                <p className="recommendation-title">{item.title}</p>
                <p className="muted">{item.reason}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
      <p className="muted recommendation-scope">{scope === "all" ? "Based on all of your applications." : "Based only on the applications loaded on this page."}</p>
    </section>
  );
}
