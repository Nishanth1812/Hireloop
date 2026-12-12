import type { Application, ApplicationStatus, Task } from "./api";

// Next-step suggestions are computed in the browser from applications the
// owner has already loaded. They are deterministic, need no provider and send
// nothing anywhere, so they cannot leak a résumé or a company list.

export type RecommendationPriority = "high" | "medium" | "low";

export type Recommendation = {
  id: string;
  priority: RecommendationPriority;
  applicationId: string | null;
  title: string;
  reason: string;
  // A task the owner can add with one click; null when none is suggested.
  task: SuggestedTask | null;
};

export type SuggestedTask = { title: string; dueInDays: number };

const DAY_MS = 24 * 60 * 60 * 1000;
const FOLLOW_UP_AFTER_DAYS = 14;

// daysSince counts whole calendar days between a date-only "YYYY-MM-DD" value
// and the owner's local today, the same calendar dueDateAfter uses. Both dates
// are placed at UTC midnight only for the arithmetic, so DST changes cannot
// shift the count. Invalid or future dates return null.
export function daysSince(dateOnly: string, now: Date): number | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateOnly);
  if (!match) return null;
  const then = Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
  const today = Date.UTC(now.getFullYear(), now.getMonth(), now.getDate());
  if (Number.isNaN(then) || then > today) return null;
  return Math.round((today - then) / DAY_MS);
}

// normalizeCompany folds case and spacing so "Acme  Ltd" and "acme ltd" match.
export function normalizeCompany(company: string): string {
  return company.trim().replace(/\s+/g, " ").toLowerCase();
}

export type CompanyGroup = {
  company: string;
  applications: Application[];
  // Records still open (saved, applied, interviewing or offer).
  activeCount: number;
};

const ACTIVE_STATUSES: ApplicationStatus[] = ["saved", "applied", "interviewing", "offer"];

// groupByCompany collects every application sent to the same employer, however
// it was captured (manual, CSV or forwarded email), so one company's history
// is visible in one place.
export function groupByCompany(applications: Application[]): CompanyGroup[] {
  const groups = new Map<string, CompanyGroup>();
  for (const application of applications) {
    const key = normalizeCompany(application.company);
    if (!key) continue;
    const group = groups.get(key) ?? { company: application.company.trim(), applications: [], activeCount: 0 };
    group.applications.push(application);
    if (ACTIVE_STATUSES.includes(application.status)) group.activeCount += 1;
    groups.set(key, group);
  }
  return [...groups.values()].sort((a, b) => b.applications.length - a.applications.length || a.company.localeCompare(b.company));
}

// dueDateAfter returns the local calendar date `days` days after `now` as a
// date-only "YYYY-MM-DD" value, matching how date-only deadlines are stored.
export function dueDateAfter(now: Date, days: number): string {
  const date = new Date(now.getFullYear(), now.getMonth(), now.getDate() + days);
  const pad = (value: number) => String(value).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

const PRIORITY_RANK: Record<RecommendationPriority, number> = { high: 0, medium: 1, low: 2 };

// recommendNextSteps returns the actions most worth taking now, highest
// priority first. Each rule explains its reason so the owner can judge it.
// openTasks lets a suggestion step aside once its task already exists: a
// suggestion is dropped when an open task on the same application carries the
// title it would create, so pressing "Add task" twice cannot duplicate work.
export function recommendNextSteps(applications: Application[], now: Date = new Date(), openTasks: Task[] = []): Recommendation[] {
  const scheduled = new Set(
    openTasks.filter((task) => task.status === "open").map((task) => `${task.application_id}|${task.title.trim().toLowerCase()}`),
  );
  const out: Recommendation[] = [];

  for (const application of applications) {
    const label = `${application.role} at ${application.company}`;

    if (application.status === "offer") {
      out.push({
        id: `offer:${application.id}`,
        priority: "high",
        applicationId: application.id,
        title: `Decide on the offer for ${label}`,
        reason: "An open offer is time-sensitive. Record the deadline as a task so it is not missed.",
        task: { title: `Decide on the offer: ${label}`, dueInDays: 3 },
      });
    }

    if (application.status === "interviewing") {
      out.push({
        id: `prep:${application.id}`,
        priority: "high",
        applicationId: application.id,
        title: `Prepare for ${label}`,
        reason: "You are interviewing here. Tailor the résumé for this role and add the interview date as a task.",
        task: { title: `Prepare for the interview: ${label}`, dueInDays: 2 },
      });
    }

    if (application.status === "applied") {
      if (!application.applied_on) {
        out.push({
          id: `date:${application.id}`,
          priority: "medium",
          applicationId: application.id,
          title: `Add the application date for ${label}`,
          reason: "Without a date the follow-up reminder cannot be scheduled.",
          task: null,
        });
      } else {
        const days = daysSince(application.applied_on, now);
        if (days !== null && days >= FOLLOW_UP_AFTER_DAYS) {
          out.push({
            id: `follow-up:${application.id}`,
            priority: "medium",
            applicationId: application.id,
            title: `Follow up on ${label}`,
            reason: `Applied ${days} days ago with no recorded response.`,
            task: { title: `Follow up: ${label}`, dueInDays: 2 },
          });
        }
      }
    }

    if (application.status === "saved" && !application.url && !application.job_id) {
      out.push({
        id: `link:${application.id}`,
        priority: "low",
        applicationId: application.id,
        title: `Save the posting link for ${label}`,
        reason: "A saved role without a link or job ID is hard to find again.",
        task: null,
      });
    }

    if (application.status === "applied" || application.status === "interviewing") {
      if (!application.url && !application.job_id) {
        out.push({
          id: `source:${application.id}`,
          priority: "low",
          applicationId: application.id,
          title: `Record the posting for ${label}`,
          reason: "Keeping the link or job ID lets you check the listing later.",
          task: null,
        });
      }
    }
  }

  // Companies with several open records are a common duplicate. Flag them
  // once so the owner can merge or confirm they are separate roles.
  for (const group of groupByCompany(applications)) {
    const open = group.applications.filter((a) => ACTIVE_STATUSES.includes(a.status));
    const roles = new Set(open.map((a) => normalizeCompany(a.role)));
    if (open.length > 1 && roles.size < open.length) {
      out.push({
        id: `duplicate:${normalizeCompany(group.company)}`,
        priority: "low",
        applicationId: null,
        title: `Check for duplicate applications at ${group.company}`,
        reason: `${open.length} open records share the same role name. Merge them or confirm they are separate.`,
        task: null,
      });
    }
  }

  return out
    .filter((item) => !(item.task && item.applicationId && scheduled.has(`${item.applicationId}|${item.task.title.trim().toLowerCase()}`)))
    .sort((a, b) => PRIORITY_RANK[a.priority] - PRIORITY_RANK[b.priority] || a.title.localeCompare(b.title));
}
