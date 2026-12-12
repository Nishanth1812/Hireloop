"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { createTask, listAllApplications, listAllOpenTasks } from "@/lib/api";
import type { Application, Task } from "@/lib/api";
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
  // creates a date-only task on the matching application, and the panel reads
  // the open tasks so a suggestion already scheduled is not offered again.
  getToken?: () => Promise<string>;
  onTaskCreated?: () => void;
  // accountWide reads every application (from the shared short-lived cache)
  // instead of only `applications`, which stays the fallback while loading or
  // if the read fails. Needs getToken.
  accountWide?: boolean;
  // Changing refreshKey re-reads open tasks, for example after the Today panel
  // completes one.
  refreshKey?: unknown;
};

// RecommendationsPanel lists suggested next steps. It is advisory: nothing is
// created until the owner presses "Add task" on a suggestion.
export function RecommendationsPanel({ applications, scope = "page", getToken, onTaskCreated, accountWide = false, refreshKey }: Props) {
  const [account, setAccount] = useState<{ applications: Application[] | null; openTasks: Task[] }>({ applications: null, openTasks: [] });
  const [reload, setReload] = useState(0);
  const [added, setAdded] = useState<Set<string>>(new Set());
  const [busyId, setBusyId] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  // Callers often pass a fresh getToken closure on every render. Reading it
  // through a ref keeps those renders from re-reading the account.
  const tokenRef = useRef(getToken);
  useEffect(() => {
    tokenRef.current = getToken;
  }, [getToken]);
  const canRead = Boolean(getToken);

  useEffect(() => {
    if (!canRead) return;
    let active = true;
    void (async () => {
      try {
        const read = tokenRef.current;
        if (!read) return;
        const token = await read();
        const [all, openTasks] = await Promise.all([
          accountWide ? listAllApplications(token).catch(() => null) : Promise.resolve(null),
          listAllOpenTasks(token).catch(() => [] as Task[]),
        ]);
        if (active) setAccount({ applications: all, openTasks });
      } catch {
        // Without a token the panel still works from the given applications.
      }
    })();
    return () => {
      active = false;
    };
  }, [canRead, accountWide, applications, refreshKey, reload]);

  const considered = account.applications ?? applications;
  const effectiveScope = account.applications ? "all" : scope;
  const recommendations = useMemo(() => recommendNextSteps(considered, new Date(), account.openTasks), [considered, account.openTasks]);

  async function addTask(item: Recommendation) {
    if (!getToken || !item.task || !item.applicationId) return;
    setBusyId(item.id);
    setError("");
    setNotice("");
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
      setNotice(`Task added: ${item.task.title}, due in ${item.task.dueInDays} days.`);
      setReload((value) => value + 1);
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
      <p className="muted" role="status">{notice}</p>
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
                  !added.has(item.id) && (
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
      <p className="muted recommendation-scope">{effectiveScope === "all" ? "Based on all of your applications." : "Based only on the applications loaded on this page."}</p>
    </section>
  );
}
