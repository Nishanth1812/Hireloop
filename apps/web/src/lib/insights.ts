import type { Application } from "./api";

// Summaries of the whole application list for the Companies page. They count
// only what was recorded: a rejected application does not reveal whether an
// interview happened first, so no response or conversion rate is claimed.

// daysAgo counts whole calendar days from a "YYYY-MM-DD" date to the owner's
// local today, or null for an invalid or future date. Both dates are placed at
// UTC midnight only for the arithmetic, so DST changes cannot shift the count. (Libraries here avoid importing each
// other at runtime, so the small helper is kept local.)
function daysAgo(dateOnly: string, now: Date): number | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateOnly);
  if (!match) return null;
  const then = Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
  const today = Date.UTC(now.getFullYear(), now.getMonth(), now.getDate());
  if (Number.isNaN(then) || then > today) return null;
  return Math.round((today - then) / 86_400_000);
}

export const NO_SOURCE = "Not recorded";

export type SourceRow = {
  source: string;
  total: number;
  open: number;
  interviewing: number;
  offers: number;
  closed: number;
};

const OPEN = new Set<Application["status"]>(["saved", "applied", "interviewing", "offer"]);

function sourceKey(source: string): string {
  return source.trim().replace(/\s+/g, " ");
}

// sourceBreakdown groups applications by where they were found or sent, with
// case-insensitive matching, largest source first.
export function sourceBreakdown(applications: Application[]): SourceRow[] {
  const rows = new Map<string, SourceRow>();
  for (const application of applications) {
    const label = sourceKey(application.source) || NO_SOURCE;
    const key = label.toLowerCase();
    const row = rows.get(key) ?? { source: label, total: 0, open: 0, interviewing: 0, offers: 0, closed: 0 };
    row.total += 1;
    if (OPEN.has(application.status)) row.open += 1;
    if (application.status === "interviewing") row.interviewing += 1;
    if (application.status === "offer" || application.status === "accepted") row.offers += 1;
    if (application.status === "rejected" || application.status === "withdrawn") row.closed += 1;
    rows.set(key, row);
  }
  return [...rows.values()].sort((a, b) => b.total - a.total || a.source.localeCompare(b.source));
}

// applicationsPerWeek counts applications by their recorded applied-on date for
// the last `weeks` weeks, oldest first; the last entry is the week ending today.
// Applications without a usable date are not counted.
export function applicationsPerWeek(applications: Application[], now: Date, weeks = 8): number[] {
  const counts = new Array<number>(weeks).fill(0);
  for (const application of applications) {
    if (!application.applied_on) continue;
    const days = daysAgo(application.applied_on, now);
    if (days === null) continue;
    const week = Math.floor(days / 7);
    if (week < weeks) counts[weeks - 1 - week] += 1;
  }
  return counts;
}
