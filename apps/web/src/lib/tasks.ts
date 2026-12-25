import type { Task, TaskCategory } from "./api";

// Date-only values are rendered from their parts in UTC so no local offset can
// shift the day or invent a time the user never gave.
export function formatDateOnly(value: string): string {
  const [year, month, day] = value.split("-").map(Number);
  if (!year || !month || !day) return value;
  const date = new Date(Date.UTC(year, month - 1, day));
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" });
}

// An exact deadline is displayed in its original IANA zone, never in the
// browser's zone and never as a bare UTC timestamp.
export function formatInstant(dueAt: string, zone: string): { when: string; zoneLabel: string } | null {
  const instant = new Date(dueAt);
  if (!dueAt || !zone || Number.isNaN(instant.getTime())) return null;
  let parts: Intl.DateTimeFormatPart[];
  try {
    parts = new Intl.DateTimeFormat("en-GB", {
      timeZone: zone,
      day: "numeric", month: "short", year: "numeric",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23",
      timeZoneName: "shortOffset",
    }).formatToParts(instant);
  } catch {
    return null;
  }
  const part = (type: Intl.DateTimeFormatPartTypes) => parts.find((item) => item.type === type)?.value ?? "";
  const when = `${part("day")} ${part("month")} ${part("year")}, ${part("hour")}:${part("minute")}`;
  const offset = part("timeZoneName").replace("GMT", "UTC");
  return { when, zoneLabel: offset ? `${zone} (${offset})` : zone };
}

// Today groups. Only review_needed and waiting_on_employer are stored on the
// task; must_do and upcoming are derived from the deadline on every render so
// they can never go stale as time passes or a deadline is rescheduled. `other`
// keeps uncategorized tasks with no deadline (or a date beyond the window)
// visible instead of silently dropping them. The server pages each group
// independently; these keys are the wire values of its `group` filter.
export type TodayGroup = "must_do" | "review_needed" | "upcoming" | "waiting_on_employer" | "other";
export type TodayView = "" | TodayGroup; // "" is the mixed, deadline-ordered feed

export const TODAY_GROUPS: { key: TodayGroup; label: string; hint: string }[] = [
  { key: "must_do", label: "Must-do", hint: "Hard deadlines with an exact time, soonest first. A hard deadline stays here even if you marked a category; the category is shown on the card." },
  { key: "review_needed", label: "Review needed", hint: "Actions you marked for review. A hard deadline moves the action to Must-do instead." },
  { key: "upcoming", label: "Upcoming (7 days)", hint: "Uncategorized date-only deadlines due within seven days, or already past. No cutoff time was recorded. A hard deadline moves the action to Must-do." },
  { key: "waiting_on_employer", label: "Waiting on employer", hint: "Actions you marked as waiting on an employer. A hard deadline moves the action to Must-do instead." },
  { key: "other", label: "Other actions", hint: "No deadline, or a date-only deadline more than seven days away." },
];

export function categoryLabel(category: TaskCategory): string {
  return category === "review_needed" ? "Review needed"
    : category === "waiting_on_employer" ? "Waiting on employer" : "";
}

const sevenDaysMs = 7 * 24 * 60 * 60 * 1000;

function utcDay(value: string): number | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) return null;
  const [year, month, day] = match.slice(1).map(Number);
  const parsed = Date.UTC(year, month - 1, day);
  const date = new Date(parsed);
  if (date.getUTCFullYear() !== year || date.getUTCMonth() !== month - 1 || date.getUTCDate() !== day) return null;
  return parsed;
}

// A date-only deadline is compared as a calendar day in UTC: both sides are
// day values with no time or zone, so no local offset can invent a cutoff.
export function taskGroup(task: Task, now: Date = new Date()): TodayGroup {
  if (task.today_group) return task.today_group;
  // A hard deadline is a commitment with an exact time: it always appears in
  // Must-do so it can never be hidden by a category. The category stays on the
  // task and is shown on its card. An explicit category still wins over a
  // date-only deadline, which has no cutoff time to compete with it.
  if (task.due_precision === "instant") return "must_do";
  if (task.category === "review_needed") return "review_needed";
  if (task.category === "waiting_on_employer") return "waiting_on_employer";
  if (task.due_precision === "date") {
    const due = utcDay(task.due_date);
    const today = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());
    // Past date-only deadlines stay in Upcoming: they still need attention and
    // must never disappear just because their day has passed.
    if (due !== null && due - today <= sevenDaysMs) return "upcoming";
  }
  return "other";
}

export function deadlineText(task: Task): { when: string; detail: string; reminder: string } {
  if (task.due_precision === "date") {
    return {
      when: formatDateOnly(task.due_date),
      detail: "Cutoff time unspecified — no time or zone was recorded.",
      // Kept separate from the deadline text: a nudge is not part of the
      // deadline and must never read like a guaranteed cutoff.
      reminder: task.reminder_zone
        ? "Approximate reminders the day before and on the morning of this date, in the browser zone saved with the task. They are not a guaranteed cutoff."
        : "No approximate reminders: this task has no saved browser zone.",
    };
  }
  if (task.due_precision === "instant") {
    const formatted = formatInstant(task.due_at, task.time_zone);
    if (!formatted) {
      return { when: "Deadline needs attention", detail: "The stored deadline could not be displayed.", reminder: "" };
    }
    return { when: formatted.when, detail: `Original zone: ${formatted.zoneLabel}.`, reminder: "" };
  }
  return { when: "No deadline", detail: "No cutoff date was recorded.", reminder: "" };
}

const ianaZone = /^[A-Za-z_][A-Za-z0-9_+-]*(?:\/[A-Za-z0-9_+-]+)+$/;

// browserTimeZone reads the browser's IANA zone at task creation. If the
// platform cannot supply one, or it is not a usable IANA name, this returns
// "" and the caller omits the field: no zone is invented and no approximate
// reminder is scheduled. No abbreviations or server-local guesses are used.
export function browserTimeZone(): string {
  try {
    if (typeof Intl === "undefined" || !Intl.DateTimeFormat) return "";
    const zone = new Intl.DateTimeFormat().resolvedOptions().timeZone ?? "";
    if (zone !== "UTC" && (!ianaZone.test(zone) || zone.length > 64)) return "";
    // Confirm this platform can actually format in the reported zone.
    new Intl.DateTimeFormat("en-GB", { timeZone: zone });
    return zone;
  } catch {
    return "";
  }
}

// Common zones first, then every other zone the browser knows. An existing
// task's zone is prepended so editing never silently changes it.
const COMMON_ZONES = [
  "Asia/Kolkata",
  "UTC",
  "Europe/London",
  "Europe/Berlin",
  "America/New_York",
  "America/Los_Angeles",
  "Asia/Singapore",
  "Asia/Tokyo",
  "Australia/Sydney",
];

export const TIME_ZONE_CHOICES = [
  ...COMMON_ZONES,
  ...Intl.supportedValuesOf("timeZone").filter((zone) => !COMMON_ZONES.includes(zone)),
];

export function zoneChoices(current?: string): string[] {
  return current && current !== "" && !TIME_ZONE_CHOICES.includes(current)
    ? [current, ...TIME_ZONE_CHOICES]
    : TIME_ZONE_CHOICES;
}

// offsetMinutes reads the IANA zone's offset at an instant from the platform's
// own tzdata. "longOffset" gives values such as GMT+05:30 or GMT-04:00.
function offsetMinutes(instant: Date, zone: string): number | null {
  try {
    const parts = new Intl.DateTimeFormat("en-GB", { timeZone: zone, timeZoneName: "longOffset" })
      .formatToParts(instant);
    const name = parts.find((part) => part.type === "timeZoneName")?.value ?? "";
    if (name === "GMT") return 0;
    const match = /^GMT([+-])(\d{2}):(\d{2})(?::(\d{2}))?$/.exec(name);
    if (!match) return null;
    const minutes = Number(match[2]) * 60 + Number(match[3]) + Number(match[4] ?? 0) / 60;
    return match[1] === "-" ? -minutes : minutes;
  } catch {
    return null;
  }
}

function localParts(instant: Date, zone: string): string | null {
  try {
    const parts = new Intl.DateTimeFormat("en-GB", {
      timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23",
    }).formatToParts(instant);
    const part = (type: Intl.DateTimeFormatPartTypes) => parts.find((item) => item.type === type)?.value ?? "";
    return `${part("year")}-${part("month")}-${part("day")}T${part("hour")}:${part("minute")}`;
  } catch {
    return null;
  }
}

// localDeadlineIssue mirrors the API's wall-time resolution so the form can
// reject a nonexistent (spring-forward gap) or twice-existing (fall-back
// overlap) local time before sending it. The API remains authoritative; this
// only turns its 400 into an early, specific, accessible message. Offsets are
// probed a day on either side, which covers non-hour shifts like Lord Howe's.
export function localDeadlineIssue(dueLocal: string, zone: string): "gap" | "ambiguous" | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(dueLocal.trim());
  if (!match) return null; // shape and calendar checks belong to the API
  const [year, month, day, hour, minute] = match.slice(1).map(Number);
  const naive = Date.UTC(year, month - 1, day, hour, minute);
  const probe = new Date(naive);
  if (probe.getUTCFullYear() !== year || probe.getUTCMonth() !== month - 1 ||
      probe.getUTCDate() !== day || probe.getUTCHours() !== hour || probe.getUTCMinutes() !== minute) {
    return null;
  }
  const center = offsetMinutes(probe, zone);
  if (center === null) return null; // an unknown zone is rejected by the API
  const offsets = new Set<number>([center]);
  for (const delta of [-24 * 60 * 60 * 1000, 24 * 60 * 60 * 1000]) {
    const other = offsetMinutes(new Date(naive + delta), zone);
    if (other !== null) offsets.add(other);
  }
  const instants = new Set<string>();
  for (const offset of offsets) {
    const candidate = new Date(naive - offset * 60 * 1000);
    if (localParts(candidate, zone) === dueLocal.trim()) instants.add(candidate.toISOString());
  }
  if (instants.size === 0) return "gap";
  if (instants.size > 1) return "ambiguous";
  return null;
}
