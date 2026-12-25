"use client";

import { useEffect, useState } from "react";
import type {
  Application, IntakeEvidence, ReviewEventType, ReviewProposal, ReviewProposalPage,
  ReviewProposalPatch, ReviewDeadline, Task,
} from "@/lib/api";
import { browserTimeZone, deadlineText, localDeadlineIssue } from "@/lib/tasks";

export interface ReviewInboxProps {
  applications: Application[];
  /** Whole-account read, so a review can be linked to an application on any page. */
  onListApplications?: () => Promise<Application[]>;
  /** Every task of one application, to choose which one an update changes. */
  onListTasks?: (applicationID: string) => Promise<Task[]>;
  onListEvidence: () => Promise<IntakeEvidence[]>;
  onListProposals: (cursor: string | null) => Promise<ReviewProposalPage>;
  onPrepare: (evidenceID: string) => Promise<ReviewProposal>;
  onEdit: (id: string, patch: ReviewProposalPatch) => Promise<ReviewProposal>;
  onApprove: (id: string) => Promise<ReviewProposal>;
  onDismiss: (id: string) => Promise<ReviewProposal>;
  /** Changes when something new was captured, so the inbox reads again. */
  refreshKey?: number;
  /** Reload applications and Today after a committed decision. */
  onCommitted: () => void;
}

const eventChoices: ReviewEventType[] = ["interview", "offer", "rejection", "reschedule", "cancellation", "update"];

type Editor = {
  applicationID: string;
  eventType: ReviewEventType;
  /** null lets the API find the task, as it does for a fresh proposal. */
  taskID: string | null;
  title: string;
  duePrecision: ReviewDeadline["due_precision"];
  dueDate: string;
  dueLocal: string;
  timeZone: string;
  newCompany: string;
  newRole: string;
};

function messageOf(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

function changesTask(eventType: ReviewEventType): boolean {
  return eventType === "reschedule" || eventType === "cancellation";
}

// The stored task still applies only while the application and kind of update do.
function storedTaskID(proposal: ReviewProposal, applicationID: string, eventType: ReviewEventType): string | null {
  return applicationID === proposal.application_id && changesTask(proposal.event_type) && changesTask(eventType)
    ? proposal.task_id ?? "" : null;
}

function editorFrom(proposal: ReviewProposal): Editor {
  return {
    applicationID: proposal.application_id,
    eventType: proposal.event_type,
    taskID: storedTaskID(proposal, proposal.application_id, proposal.event_type),
    title: proposal.title,
    duePrecision: proposal.deadline.due_precision,
    dueDate: proposal.deadline.due_date,
    dueLocal: proposal.deadline.due_local,
    timeZone: proposal.deadline.time_zone || browserTimeZone(),
    newCompany: proposal.new_company,
    newRole: proposal.new_role,
  };
}

function deadlineLabel(deadline: ReviewDeadline): string {
  switch (deadline.due_precision) {
    case "date":
      return `Date only: ${deadline.due_date}. No time was assumed.`;
    case "instant":
      return `Exact: ${deadline.due_local} in ${deadline.time_zone}.`;
    default:
      return "No deadline proposed. Nothing was invented.";
  }
}

// Reschedule and cancellation are state-changing positions, not ordinary notes.
// The label states what approval would do and where the old/new dates came from;
// the full plain-language source is in the proposal reason.
function updateContext(proposal: ReviewProposal): string | null {
  const linked = proposal.task_id || proposal.supersedes_event_id;
  const task = proposal.task_title
    ? `“${proposal.task_title}”${proposal.task_due ? ` (now due ${proposal.task_due})` : ""}` : "the existing task";
  if (proposal.event_type === "reschedule") {
    return linked
      ? `Reschedule: approval moves ${task} to the stated deadline${proposal.supersedes_event_id ? " and marks the earlier event superseded" : ""}. No stage is changed. Edit to change the task.`
      : "Reschedule: no task was chosen, so approval would create a new task from the stated deadline. Edit to choose an existing task.";
  }
  if (proposal.event_type === "cancellation") {
    return linked
      ? `Cancellation: approval marks ${task} CANCELLED and suppresses its unsent reminders. No new deadline is created. Edit to change the task.`
      : "Cancellation: no task was chosen, so this cannot be approved yet. Edit to choose the task, or dismiss this proposal.";
  }
  return null;
}

/** Names the task a reschedule or cancellation changes and lets the reviewer pick another. */
function TaskChoice({ id, applicationID, eventType, value, automatic, onListTasks, onChange }: {
  id: string;
  applicationID: string;
  eventType: ReviewEventType;
  value: string | null;
  automatic: boolean;
  onListTasks: (applicationID: string) => Promise<Task[]>;
  onChange: (taskID: string | null) => void;
}) {
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [error, setError] = useState("");
  const [retryKey, setRetryKey] = useState(0);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      setError("");
      try {
        const found = await onListTasks(applicationID);
        if (!cancelled) setTasks(found);
      } catch (caught) {
        if (!cancelled) setError(messageOf(caught, "The tasks could not be loaded."));
      }
    })();
    return () => { cancelled = true; };
  }, [applicationID, onListTasks, retryKey]);

  return (
    <>
      <label htmlFor={id}>Task to change</label>
      <select id={id} value={value ?? "auto"}
        onChange={(event) => onChange(event.target.value === "auto" ? null : event.target.value)}>
        {automatic && <option value="auto">Pick automatically if only one fits</option>}
        <option value="">{eventType === "cancellation" ? "No task chosen" : "Create a new task"}</option>
        {value && !tasks?.some((task) => task.id === value) && <option value={value}>Existing task</option>}
        {tasks?.map((task) => (
          <option key={task.id} value={task.id}>
            {task.title} ({deadlineText(task).when}{task.status === "open" ? "" : `, ${task.status}`})
          </option>
        ))}
      </select>
      {!tasks && !error && <p className="muted" role="status">Loading tasks…</p>}
      {error && (
        <p className="message error-message" role="alert">
          {error} <button className="button quiet" type="button" onClick={() => setRetryKey((key) => key + 1)}>Retry</button>
        </p>
      )}
      {eventType === "cancellation" && tasks?.length === 0 && (
        <p className="muted" role="note">This application has no task to cancel. Choose another application or event type, or dismiss the proposal.</p>
      )}
    </>
  );
}

/**
 * The review inbox shows evidence-derived positions and the exact signals
 * behind them. It never applies a change on its own: both approval and
 * dismissal need a second, explicit click before a request is sent.
 */
export function ReviewInboxPanel({
  applications, onListApplications, onListTasks, onListEvidence, onListProposals, onPrepare, onEdit, onApprove, onDismiss, onCommitted, refreshKey,
}: ReviewInboxProps) {
  const [allApplications, setAllApplications] = useState<Application[] | null>(null);
  const [applicationsError, setApplicationsError] = useState("");
  const [applicationsKey, setApplicationsKey] = useState(0);
  const [history, setHistory] = useState<Array<string | null>>([null]);
  const [pageIndex, setPageIndex] = useState(0);
  const [page, setPage] = useState<ReviewProposalPage>({ items: [], page_size: 25, next_cursor: null });
  const [evidence, setEvidence] = useState<IntakeEvidence[]>([]);
  const [reloadKey, setReloadKey] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busyID, setBusyID] = useState("");
  const [confirming, setConfirming] = useState<{ id: string; approve: boolean } | null>(null);
  const [editingID, setEditingID] = useState("");
  const [editor, setEditor] = useState<Editor | null>(null);

  const cursor = history[pageIndex] ?? null;

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      setLoading(true);
      setError("");
      try {
        const [next, recent] = await Promise.all([onListProposals(cursor), onListEvidence()]);
        if (cancelled) return;
        if (next.items.length === 0 && pageIndex > 0) {
          setPageIndex(pageIndex - 1);
          return;
        }
        setPage(next);
        setEvidence(recent);
      } catch (caught) {
        if (!cancelled) {
          setPage({ items: [], page_size: 25, next_cursor: null });
          setError(messageOf(caught, "The review inbox could not be loaded."));
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => { cancelled = true; };
  }, [cursor, pageIndex, reloadKey, refreshKey, onListProposals, onListEvidence]);

  useEffect(() => {
    if (!onListApplications) return;
    let cancelled = false;
    void (async () => {
      setApplicationsError("");
      try {
        const all = await onListApplications();
        if (!cancelled) setAllApplications(all);
      } catch (caught) {
        if (!cancelled) setApplicationsError(messageOf(caught, "Your applications could not be loaded."));
      }
    })();
    return () => { cancelled = true; };
  }, [onListApplications, reloadKey, applicationsKey]);

  const choices = allApplications ?? applications;

  function reload() {
    setReloadKey((key) => key + 1);
  }

  function openEditor(proposal: ReviewProposal) {
    setError("");
    setNotice("");
    setConfirming(null);
    setEditingID(proposal.id);
    setEditor(editorFrom(proposal));
  }

  async function saveEdit(proposal: ReviewProposal) {
    if (!editor || busyID) return;
    const patch: ReviewProposalPatch = {};
    if (editor.applicationID !== proposal.application_id) patch.application_id = editor.applicationID;
    if (editor.eventType !== proposal.event_type) patch.event_type = editor.eventType;
    if (editor.applicationID && changesTask(editor.eventType) && editor.taskID !== null &&
      editor.taskID !== storedTaskID(proposal, editor.applicationID, editor.eventType)) patch.task_id = editor.taskID;
    if (editor.title !== proposal.title) patch.title = editor.title;
    if (editor.newCompany !== proposal.new_company) patch.new_company = editor.newCompany;
    if (editor.newRole !== proposal.new_role) patch.new_role = editor.newRole;
    if (editor.duePrecision !== proposal.deadline.due_precision) patch.due_precision = editor.duePrecision;
    if (editor.dueDate !== proposal.deadline.due_date) patch.due_date = editor.dueDate;
    if (editor.dueLocal !== proposal.deadline.due_local) patch.due_local = editor.dueLocal;
    if (editor.duePrecision === "date") {
      // Same rule as a task edit: keep the stored zone, else use the browser's.
      const zone = proposal.deadline.reminder_zone || browserTimeZone();
      if (zone && zone !== proposal.deadline.reminder_zone) patch.reminder_zone = zone;
    }
    if (editor.duePrecision === "instant") {
      if (editor.timeZone !== proposal.deadline.time_zone) patch.time_zone = editor.timeZone;
      const issue = localDeadlineIssue(editor.dueLocal, editor.timeZone);
      if (issue) {
        setError(issue === "gap"
          ? "That local time does not exist in the chosen zone because the clocks jump forward."
          : "That local time happens twice when the clocks go back. Choose another time.");
        return;
      }
    }
    if (Object.keys(patch).length === 0) {
      setEditingID("");
      setEditor(null);
      setNotice("No changes to save.");
      return;
    }
    setBusyID(proposal.id);
    setError("");
    setNotice("");
    try {
      await onEdit(proposal.id, patch);
      setEditingID("");
      setEditor(null);
      setNotice("Review updated. Nothing has been applied yet.");
      reload();
    } catch (caught) {
      setError(messageOf(caught, "The review could not be updated."));
    } finally {
      setBusyID("");
    }
  }

  async function decide(proposal: ReviewProposal, approve: boolean) {
    if (busyID) return;
    setBusyID(proposal.id);
    setError("");
    setNotice("");
    try {
      if (approve) {
        // A date-only deadline needs a zone to be reminded in; without an edit
        // none was saved, so send the browser's first.
        const zone = browserTimeZone();
        if (proposal.deadline.due_precision === "date" && !proposal.deadline.reminder_zone && zone) {
          await onEdit(proposal.id, { reminder_zone: zone });
        }
        await onApprove(proposal.id);
        setNotice("Approved. The event and action were saved together.");
        onCommitted();
      } else {
        await onDismiss(proposal.id);
        setNotice("Dismissed. No application, event or deadline was changed.");
      }
      setConfirming(null);
      setEditingID("");
      setEditor(null);
      reload();
    } catch (caught) {
      setError(messageOf(caught, "The decision could not be saved. Nothing changed."));
    } finally {
      setBusyID("");
    }
  }

  async function prepare(evidenceID: string) {
    if (busyID) return;
    setBusyID(evidenceID);
    setError("");
    setNotice("");
    try {
      await onPrepare(evidenceID);
      setNotice("Review prepared. Check the match before approving anything.");
      setHistory([null]);
      setPageIndex(0);
      reload();
    } catch (caught) {
      setError(messageOf(caught, "This update could not be prepared for review."));
    } finally {
      setBusyID("");
    }
  }

  const proposedEvidence = new Set(page.items.map((item) => item.evidence_id));
  const pendingEvidence = evidence.filter((item) =>
    item.review_status === "CAPTURED" && !proposedEvidence.has(item.id));

  function appLabel(id: string): string {
    const found = choices.find((app) => app.id === id);
    return found ? `${found.role} at ${found.company}` : "Existing application";
  }

  return (
    <section className="review-panel" aria-labelledby="review-heading">
      <h2 id="review-heading">Review inbox</h2>
      <p className="muted">
        Matches are suggestions derived from deterministic signals. Nothing changes on an application,
        stage, deadline or reminder until you explicitly approve it. Approvals and dismissals cannot be
        changed afterwards.
      </p>

      {error && <p className="message error-message" role="alert">{error}</p>}
      {notice && <p className="message success-message" role="status">{notice}</p>}
      {loading && <p role="status">Loading reviews…</p>}

      {pendingEvidence.length > 0 && (
        <div>
          <h3>Captured updates awaiting review</h3>
          <ul className="review-list">
            {pendingEvidence.map((item) => (
              <li key={item.id} className="review-card">
                <blockquote className="intake-excerpt">{item.excerpt}</blockquote>
                <button
                  className="button quiet"
                  type="button"
                  disabled={busyID !== ""}
                  onClick={() => void prepare(item.id)}
                >
                  Prepare review
                </button>
              </li>
            ))}
          </ul>
        </div>
      )}

      <h3>Proposals</h3>
      {!loading && page.items.length === 0 && <p className="muted">No proposals need a decision.</p>}
      <ul className="review-list">
        {page.items.map((proposal) => {
          const context = updateContext(proposal);
          const pending = confirming?.id === proposal.id ? confirming : null;
          const nothingToCancel = proposal.event_type === "cancellation" && !proposal.task_id && !proposal.supersedes_event_id;
          return (
          <li key={proposal.id} className="review-card">
            <p className="review-card-meta">
              <strong>{proposal.title}</strong>
              <span>{proposal.confidence} confidence · {proposal.event_type} · {proposal.status}</span>
            </p>
            <blockquote className="intake-excerpt">{proposal.evidence_excerpt}</blockquote>
            <p className="muted">{proposal.reason}</p>
            <p className="muted">{deadlineLabel(proposal.deadline)}</p>
            {context && <p className="muted" role="note">{context}</p>}
            {proposal.matches.length > 0 && (
              <ul>
                {proposal.matches.map((match) => (
                  <li key={match.application_id}>
                    {appLabel(match.application_id)} — {match.signals.map((signal) => signal.name).join(", ") || "no signals"}
                  </li>
                ))}
              </ul>
            )}
            {proposal.kind === "new" && <p className="muted">No match was found. Supply a company and role below to create a saved application.</p>}

            {editingID === proposal.id && editor && (
              <form onSubmit={(event) => { event.preventDefault(); void saveEdit(proposal); }}>
                <label htmlFor={`review-app-${proposal.id}`}>Application</label>
                <select
                  id={`review-app-${proposal.id}`}
                  value={editor.applicationID}
                  onChange={(event) => setEditor({
                    ...editor, applicationID: event.target.value,
                    taskID: storedTaskID(proposal, event.target.value, editor.eventType),
                  })}
                >
                  <option value="">Create a new saved application</option>
                  {editor.applicationID && !choices.some((app) => app.id === editor.applicationID) && (
                    <option value={editor.applicationID}>Existing application</option>
                  )}
                  {choices.map((app) => (
                    <option key={app.id} value={app.id}>{app.role} at {app.company}</option>
                  ))}
                </select>
                {onListApplications && !allApplications && !applicationsError && (
                  <p className="muted" role="status">Loading all applications…</p>
                )}
                {applicationsError && (
                  <p className="message error-message" role="alert">
                    Only some applications are listed. {applicationsError}{" "}
                    <button className="button quiet" type="button" onClick={() => setApplicationsKey((key) => key + 1)}>Retry</button>
                  </p>
                )}
                {!editor.applicationID && (
                  <>
                    <label htmlFor={`review-company-${proposal.id}`}>Company</label>
                    <input
                      id={`review-company-${proposal.id}`}
                      value={editor.newCompany}
                      onChange={(event) => setEditor({ ...editor, newCompany: event.target.value })}
                    />
                    <label htmlFor={`review-role-${proposal.id}`}>Role</label>
                    <input
                      id={`review-role-${proposal.id}`}
                      value={editor.newRole}
                      onChange={(event) => setEditor({ ...editor, newRole: event.target.value })}
                    />
                  </>
                )}
                <label htmlFor={`review-title-${proposal.id}`}>Action title</label>
                <input
                  id={`review-title-${proposal.id}`}
                  value={editor.title}
                  onChange={(event) => setEditor({ ...editor, title: event.target.value })}
                />
                <label htmlFor={`review-event-${proposal.id}`}>Event type</label>
                <select
                  id={`review-event-${proposal.id}`}
                  value={editor.eventType}
                  onChange={(event) => {
                    const eventType = event.target.value as ReviewEventType;
                    setEditor({ ...editor, eventType, taskID: storedTaskID(proposal, editor.applicationID, eventType) });
                  }}
                >
                  {eventChoices.map((choice) => <option key={choice} value={choice}>{choice}</option>)}
                </select>
                {onListTasks && editor.applicationID && changesTask(editor.eventType) && (
                  <TaskChoice
                    key={editor.applicationID}
                    id={`review-task-${proposal.id}`}
                    applicationID={editor.applicationID}
                    eventType={editor.eventType}
                    value={editor.taskID}
                    automatic={storedTaskID(proposal, editor.applicationID, editor.eventType) === null}
                    onListTasks={onListTasks}
                    onChange={(taskID) => setEditor({ ...editor, taskID })}
                  />
                )}
                <label htmlFor={`review-precision-${proposal.id}`}>Deadline</label>
                <select
                  id={`review-precision-${proposal.id}`}
                  value={editor.duePrecision}
                  onChange={(event) => setEditor({ ...editor, duePrecision: event.target.value as ReviewDeadline["due_precision"] })}
                >
                  <option value="none">No deadline</option>
                  <option value="date">Date only</option>
                  <option value="instant">Exact time</option>
                </select>
                {editor.duePrecision === "date" && (
                  <>
                    <label htmlFor={`review-date-${proposal.id}`}>Date (YYYY-MM-DD)</label>
                    <input
                      id={`review-date-${proposal.id}`}
                      type="date"
                      value={editor.dueDate}
                      onChange={(event) => setEditor({ ...editor, dueDate: event.target.value })}
                    />
                  </>
                )}
                {editor.duePrecision === "instant" && (
                  <>
                    <label htmlFor={`review-local-${proposal.id}`}>Date and time</label>
                    <input
                      id={`review-local-${proposal.id}`}
                      type="datetime-local"
                      value={editor.dueLocal}
                      onChange={(event) => setEditor({ ...editor, dueLocal: event.target.value })}
                    />
                    <label htmlFor={`review-zone-${proposal.id}`}>Time zone (IANA)</label>
                    <input
                      id={`review-zone-${proposal.id}`}
                      value={editor.timeZone}
                      onChange={(event) => setEditor({ ...editor, timeZone: event.target.value })}
                    />
                  </>
                )}
                <button className="button quiet" type="submit" disabled={busyID !== ""}>Save review</button>
                <button className="button quiet" type="button" onClick={() => { setEditingID(""); setEditor(null); }}>Cancel</button>
              </form>
            )}

            <div className="review-actions">
              <button className="button quiet" type="button" disabled={busyID !== "" || editingID === proposal.id}
                onClick={() => openEditor(proposal)}>
                Edit
              </button>
              {pending?.approve ? (
                <button className="button primary" type="button" disabled={busyID !== ""}
                  onClick={() => void decide(proposal, true)}>Confirm approval</button>
              ) : (
                <button className="button primary" type="button" disabled={busyID !== "" || editingID === proposal.id || nothingToCancel}
                  onClick={() => { setError(""); setConfirming({ id: proposal.id, approve: true }); }}>Approve</button>
              )}
              {pending && !pending.approve ? (
                <button className="button quiet" type="button" disabled={busyID !== ""}
                  onClick={() => void decide(proposal, false)}>Confirm dismissal</button>
              ) : (
                <button className="button quiet" type="button" disabled={busyID !== "" || editingID === proposal.id}
                  onClick={() => { setError(""); setConfirming({ id: proposal.id, approve: false }); }}>Dismiss</button>
              )}
              {pending && (
                <button className="button quiet" type="button" disabled={busyID !== ""}
                  onClick={() => setConfirming(null)}>Keep reviewing</button>
              )}
            </div>
          </li>
          );
        })}
      </ul>

      {(pageIndex > 0 || page.next_cursor) && (
        <nav className="pagination" aria-label="Review pages">
          <button className="button quiet" type="button" disabled={pageIndex === 0}
            onClick={() => setPageIndex(pageIndex - 1)}>Previous</button>
          <button className="button quiet" type="button" disabled={!page.next_cursor}
            onClick={() => {
              const next = page.next_cursor;
              if (!next) return;
              setHistory((previous) => [...previous.slice(0, pageIndex + 1), next]);
              setPageIndex(pageIndex + 1);
            }}>Next</button>
        </nav>
      )}
    </section>
  );
}
