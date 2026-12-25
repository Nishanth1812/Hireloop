"use client";

import type { Application, EmailIdentity, ReminderJobStatus, Task } from "@/lib/api";
import { categoryLabel, deadlineText, taskGroup, TODAY_GROUPS } from "@/lib/tasks";
import type { TodayView } from "@/lib/tasks";

function reminderTimingLabel(timing: string): string {
  switch (timing) {
    case "24h_before": return "24h reminder";
    case "2h_before": return "2h reminder";
    case "at_deadline": return "At-deadline reminder";
    case "day_before_approx": return "Approximate reminder (day before)";
    case "morning_of_approx": return "Approximate reminder (morning of)";
    default: return "Reminder";
  }
}

function reminderDeliveryLabel(status: ReminderJobStatus): string {
  switch (status.state) {
    case "scheduled": return "scheduled";
    case "leased": return "being sent";
    case "accepted": return "provider accepted the request; delivery not confirmed";
    case "delivered": return "delivered";
    case "uncertain": return "delivery unconfirmed; it may or may not have been sent";
    case "failed": return "send failed; retrying";
    case "exhausted":
    case "permanent_failed": return "not delivered";
    case "suppressed": {
      const reason = status.suppress_reason;
      const reasonLabel = reason === "completed" ? "completed"
        : reason === "cancelled" ? "cancelled"
          : reason === "deleted" ? "deleted"
            : reason === "rescheduled" ? "rescheduled"
              : reason === "deadline_passed" ? "deadline passed"
              : reason === "disabled" ? "reminders disabled" : "no longer needed";
      return `not sent; ${reasonLabel}`;
    }
    default: return "delivery status unavailable";
  }
}

function applicationEmailStatus(application: Application, identities: EmailIdentity[] | null | undefined): string {
  if (identities === undefined) return "verification status checking";
  if (identities === null) return "verification status unavailable";
  const verified = identities.some((identity) => identity.verified && identity.email_address.trim().toLowerCase() === application.application_email.trim().toLowerCase());
  return verified ? "verified; never used for notifications" : "unverified; never used for notifications";
}

function TaskCard({ task, application, emailIdentities, busy, reminderStatusAvailable, reminderStatuses, onEdit, onComplete, onCancel, onReopen, onExport }: {
  task: Task;
  application?: Application;
  emailIdentities: EmailIdentity[] | null | undefined;
  busy: boolean;
  reminderStatusAvailable: boolean;
  reminderStatuses?: ReminderJobStatus[];
  onEdit: (task: Task, application?: Application) => void;
  onComplete: (task: Task) => void;
  onCancel: (task: Task) => void;
  onReopen: (task: Task) => void;
  onExport: (task: Task) => void;
}) {
  const deadline = deadlineText(task);
  const category = categoryLabel(task.category);
  return (
    <li className={`task-row ${task.status}`}>
      <div className="task-copy">
        <strong>{task.title}</strong>
        {/* A hard deadline stays in Must-do, but the user's explicit category
            is never lost: it remains visible on the card in every group. */}
        {category && <span className="task-category">Category: {category}</span>}
        <span>{application ? `${application.role} at ${application.company}` : "Linked application"}</span>
        {application?.source && <span className="task-detail">Source: {application.source}</span>}
        {application?.address && <span className="task-detail">Address used: {application.address}</span>}
        {application?.application_email && (
          <span className="task-detail">
            Application email: {application.application_email} ({applicationEmailStatus(application, emailIdentities)})
          </span>
        )}
        <span className="task-deadline">{deadline.when}</span>
        <span className="task-detail">{deadline.detail}</span>
        {deadline.reminder && <span className="task-detail">{deadline.reminder}</span>}
        <span className="task-detail" role="status">
          {!reminderStatusAvailable ? "Reminder delivery status unavailable"
            : reminderStatuses?.length
              ? reminderStatuses.map((status) => `${reminderTimingLabel(status.timing)}: ${reminderDeliveryLabel(status)}`).join(" · ")
              : "No reminder scheduled"}
        </span>
        <button className="task-export-button" type="button" disabled={busy}
          onClick={() => onExport(task)} aria-label={`Export ${task.title} calendar entry`}>Export ICS</button>
        {task.status !== "open" && <span className="task-status">Status: {task.status}</span>}
      </div>
      {task.status !== "open" && (
        <div className="task-actions">
          <button className="button quiet" type="button" disabled={busy}
            onClick={() => onReopen(task)} aria-label={`Reopen ${task.title}`}>Reopen</button>
        </div>
      )}
      {task.status === "open" && (
        <div className="task-actions">
          <button className="button quiet" type="button" disabled={busy}
            onClick={() => onEdit(task, application)} aria-label={`Edit task ${task.title}`}>Edit</button>
          <button className="button complete-button" type="button" disabled={busy}
            onClick={() => onComplete(task)} aria-label={`Mark ${task.title} complete`}>Complete</button>
          <button className="button delete-button" type="button" disabled={busy}
            onClick={() => onCancel(task)} aria-label={`Cancel ${task.title}`}>Cancel</button>
        </div>
      )}
    </li>
  );
}

export function TodayPanel({ tasks, applications, emailIdentities, total, page, hasPrevious, hasNext, loading, loadError, showAll, group, groupCounts, busyId, reminderStatus, reminderStatusAvailable, onToggleFinished, onGroupChange, onPrevious, onNext, onEdit, onComplete, onCancel, onReopen, onExport, onRetry }: {
  tasks: Task[];
  applications: Application[];
  emailIdentities: EmailIdentity[] | null | undefined;
  total: number;
  page: number;
  hasPrevious: boolean;
  hasNext: boolean;
  loading: boolean;
  loadError: boolean;
  showAll: boolean;
  group: TodayView;
  groupCounts: Record<string, number>;
  busyId: string;
  reminderStatus?: Record<string, ReminderJobStatus[]>;
  reminderStatusAvailable: boolean;
  onToggleFinished: () => void;
  onGroupChange: (group: TodayView) => void;
  onPrevious: () => void;
  onNext: () => void;
  onEdit: (task: Task, application?: Application) => void;
  onComplete: (task: Task) => void;
  onCancel: (task: Task) => void;
  onReopen: (task: Task) => void;
  onExport: (task: Task) => void;
  onRetry: () => void;
}) {
  const open = tasks.filter((task) => task.status === "open");
  const finished = tasks.filter((task) => task.status !== "open");
  const applicationsByID = new Map(applications.map((application) => [application.id, application]));
  // The API's total counts every matching row, not just this page. A bounded
  // page is always labelled as such instead of hiding the remaining tasks.
  const shown = open.length + finished.length;
  const counts = groupCounts ?? {};
  // Every group is reachable regardless of which page holds its rows: the
  // server sends counts for all of them, and each group has its own cursor
  // trail, so a category with no rows on this page is never undiscoverable.
  const allCount = TODAY_GROUPS.reduce((sum, item) => sum + (counts[item.key] ?? 0), 0);
  const groupViews: { key: TodayView; label: string }[] = [
    { key: "", label: "All actions" },
    ...TODAY_GROUPS.map((item) => ({ key: item.key as TodayView, label: item.label })),
  ];
  // The mixed feed groups the page the API picked without refetching or
  // reordering its keyset: relative order is the order the API already chose.
  // A named group is already filtered server-side, so all its open rows belong
  // in that one section.
  const groups = group === ""
    ? TODAY_GROUPS
      .map((item) => ({ ...item, tasks: open.filter((task) => taskGroup(task) === item.key) }))
      .filter((item) => item.tasks.length > 0)
    : TODAY_GROUPS
      .filter((item) => item.key === group && open.length > 0)
      .map((item) => ({ ...item, tasks: open }));

  return (
    <section className="today-panel" aria-labelledby="today-title" aria-busy={loading}>
      <div className="section-heading">
        <div>
          <p className="eyebrow">What needs attention</p>
          <h2 id="today-title">Today {!showAll && <span className="count">{allCount || total}</span>}</h2>
        </div>
        <button className="button quiet" type="button" aria-pressed={showAll} onClick={onToggleFinished}>
          {showAll ? "Hide finished" : "Show finished"}
        </button>
      </div>
      {!loading && !loadError && (
        <nav className="group-nav" aria-label="Today groups">
          {groupViews.map((view) => {
            const count = view.key === "" ? (allCount || total) : (counts[view.key] ?? 0);
            return (
              <button key={view.key} type="button" className="button quiet group-tab"
                aria-pressed={group === view.key} onClick={() => onGroupChange(view.key)}>
                {view.label} <span className="count">{count}</span>
              </button>
            );
          })}
        </nav>
      )}
      <p className="results-summary" role="status">
        {loading
          ? "Loading actions…"
          : loadError
            ? "Your actions could not be loaded."
            : total === 0
              ? showAll
                ? "No actions recorded yet. Add one from any application."
                : group !== ""
                  ? `Nothing in ${TODAY_GROUPS.find((item) => item.key === group)?.label ?? "this group"} right now. Choose another group above.`
                  : "Nothing open right now. Add a task from any application."
              : `Showing ${shown} on this page · ${total} total`}
      </p>
      {!loading && loadError && (
        <button className="button quiet" type="button" onClick={onRetry}>Try again</button>
      )}
      {!loading && !loadError && groups.map((group) => (
        <section className="today-group" key={group.key} aria-labelledby={`today-group-${group.key}`}>
          <div className="group-heading">
            <h3 id={`today-group-${group.key}`}>{group.label}</h3>
            <p className="group-hint">{group.hint}</p>
          </div>
          <ul className="task-list">
            {group.tasks.map((task) => (
              <TaskCard key={task.id} task={task} application={applicationsByID.get(task.application_id)} emailIdentities={emailIdentities}
                reminderStatusAvailable={reminderStatusAvailable} reminderStatuses={reminderStatus?.[task.id]}
                busy={busyId === task.id} onEdit={onEdit} onComplete={onComplete} onCancel={onCancel} onReopen={onReopen} onExport={onExport} />
            ))}
          </ul>
        </section>
      ))}
      {showAll && !loading && !loadError && (
        <div className="finished-tasks">
          <h3>Finished</h3>
          {finished.length === 0 ? (
            <p className="muted">No completed or cancelled actions yet.</p>
          ) : (
            <ul className="task-list">
              {finished.map((task) => (
                <TaskCard key={task.id} task={task} application={applicationsByID.get(task.application_id)} emailIdentities={emailIdentities}
                  reminderStatusAvailable={reminderStatusAvailable} reminderStatuses={reminderStatus?.[task.id]}
                  busy={busyId === task.id} onEdit={onEdit} onComplete={onComplete} onCancel={onCancel} onReopen={onReopen} onExport={onExport} />
              ))}
            </ul>
          )}
        </div>
      )}
      {!loading && !loadError && (hasPrevious || hasNext) && (
        <nav className="pagination today-pagination" aria-label="Today pages">
          <button className="button quiet" type="button" onClick={onPrevious} disabled={!hasPrevious}>Previous</button>
          <span className="page-indicator">Page {page}</span>
          <button className="button quiet" type="button" onClick={onNext} disabled={!hasNext}>Next</button>
        </nav>
      )}
    </section>
  );
}
