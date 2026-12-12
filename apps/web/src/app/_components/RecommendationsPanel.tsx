"use client";

import { useMemo, useState } from "react";
import { createTask } from "@/lib/api";
import type { Application } from "@/lib/api";
import { dueDateAfter, recommendNextSteps } from "@/lib/recommendations";
import type { Recommendation, RecommendationPriority } from "@/lib/recommendations";
import { browserTimeZone } from "@/lib/tasks";

const PRIORITY_LABEL: Record<RecommendationPriority, string> = {
  high: "High",
  medium: "Medium",
  low: "Low",
};

type Props = {
  applications: Application[];
  // "page" (default) notes that only the loaded page was considered.
  scope?: "page" | "all";
  // When given, suggestions that carry a task show an "Add task" button that
  // creates a date-only task on the matching application.
  getToken?: () => Promise<string>;
  onTaskCreated?: () => void;
};

// RecommendationsPanel lists suggested next steps. It is advisory: nothing is
// created until the owner presses "Add task" on a suggestion.
export function RecommendationsPanel({ applications, scope = "page", getToken, onTaskCreated }: Props) {
  const recommendations = useMemo(() => recommendNextSteps(applications), [applications]);
  const [added, setAdded] = useState<Set<string>>(new Set());
  const [busyId, setBusyId] = useState("");
  const [error, setError] = useState("");

  async function addTask(item: Recommendation) {
    if (!getToken || !item.task || !item.applicationId) return;
    setBusyId(item.id);
    setError("");
    try {
      const token = await getToken();
      const zone = browserTimeZone();
      await createTask(token, {
        application_id: item.applicationId,
        title: item.task.title,
        due_precision: "date",
        due_date: dueDateAfter(new Date(), item.task.dueInDays),
        ...(zone ? { reminder_zone: zone } : {}),
      });
      setAdded((current) => new Set(current).add(item.id));
      onTaskCreated?.();
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : "The task could not be added.");
    } finally {
      setBusyId("");
    }
  }

  return (
    <section className="recommendations-panel" aria-labelledby="recommendations-heading">
      <h2 id="recommendations-heading">Suggested next steps</h2>
      {error && <p className="message error-message" role="alert">{error}</p>}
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
                {getToken && item.task && item.applicationId && (
                  added.has(item.id) ? (
                    <p className="muted" role="status">Task added with a due date in {item.task.dueInDays} days.</p>
                  ) : (
                    <button
                      className="button quiet"
                      type="button"
                      disabled={busyId !== ""}
                      aria-label={`Add task: ${item.task.title}`}
                      onClick={() => void addTask(item)}
                    >
                      Add task (due in {item.task.dueInDays} days)
                    </button>
                  )
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      <p className="muted recommendation-scope">{scope === "all" ? "Based on all of your applications." : "Based only on the applications loaded on this page."}</p>
    </section>
  );
}
