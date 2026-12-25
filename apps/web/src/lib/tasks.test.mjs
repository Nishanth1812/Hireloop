import assert from "node:assert/strict";
import { test } from "node:test";

const tasks = await import("./tasks.ts").catch(() => null);

const task = (overrides = {}) => ({
  id: "t1",
  application_id: "a1",
  title: "Submit assessment",
  status: "open",
  category: "",
  due_precision: "date",
  due_date: "2026-11-12",
  due_local: "",
  due_at: "",
  time_zone: "",
  created_at: "2026-11-01T09:00:00Z",
  ...overrides,
});

test("date-only deadlines show a day and say the cutoff time is unspecified", () => {
  assert.ok(tasks, "task display helpers are missing");
  const result = tasks.deadlineText(task());
  assert.equal(result.when, "12 Nov 2026");
  assert.match(result.detail, /cutoff time unspecified/i);
  // No invented time or zone anywhere in the rendered text.
  assert.doesNotMatch(result.when, /\d{1,2}:\d{2}/);
  assert.doesNotMatch(result.detail, /Asia\/|UTC|GMT/);
});

test("date-only reminders are described as approximate, separately from the deadline", () => {
  assert.match(tasks.deadlineText(task({ reminder_zone: "Asia/Kolkata" })).reminder, /approximate/i);
  assert.match(tasks.deadlineText(task({ reminder_zone: "Asia/Kolkata" })).reminder, /not a guaranteed cutoff/i);
  assert.match(tasks.deadlineText(task()).reminder, /no approximate reminders/i);
  // The cutoff wording stays unchanged: a nudge is not part of the deadline.
  assert.equal(tasks.deadlineText(task({ reminder_zone: "Asia/Kolkata" })).detail, "Cutoff time unspecified — no time or zone was recorded.");
});

test("browser zone is used only when it is a usable IANA name", () => {
  const originalIntl = globalThis.Intl;
  try {
    globalThis.Intl = { DateTimeFormat: class {
      resolvedOptions() { return { timeZone: "Asia/Kolkata" }; }
      constructor(options) { if (options?.timeZone === "Bad/Zone") throw new Error("unknown"); }
    } };
    assert.equal(tasks.browserTimeZone(), "Asia/Kolkata");
    globalThis.Intl = { DateTimeFormat: class {
      resolvedOptions() { return { timeZone: "Not/AZone" }; }
      constructor() { throw new Error("unknown"); }
    } };
    assert.equal(tasks.browserTimeZone(), "");
    globalThis.Intl = undefined;
    assert.equal(tasks.browserTimeZone(), "");
  } finally {
    globalThis.Intl = originalIntl;
  }
});

test("date-only formatting never shifts the day with the machine's timezone", () => {
  assert.equal(tasks.formatDateOnly("2026-01-01"), "1 Jan 2026");
  assert.equal(tasks.formatDateOnly("2026-12-31"), "31 Dec 2026");
  assert.equal(tasks.formatDateOnly(""), "");
});

test("exact deadlines render the stored instant in its original zone", () => {
  const instant = task({
    due_precision: "instant",
    due_at: "2026-11-12T12:30:00Z",
    due_local: "2026-11-12T18:00",
    time_zone: "Asia/Kolkata",
  });
  const result = tasks.deadlineText(instant);
  assert.equal(result.when, "12 Nov 2026, 18:00");
  assert.match(result.detail, /Asia\/Kolkata/);
  assert.match(result.detail, /5:30/);
});

test("exact deadlines respect the zone across a daylight-saving boundary", () => {
  // The same UTC instant before and after the New York fall-back has two
  // different local clock times; each is shown with its own offset.
  const before = tasks.formatInstant("2026-11-01T05:30:00Z", "America/New_York");
  const after = tasks.formatInstant("2026-11-01T06:30:00Z", "America/New_York");
  assert.equal(before.when, "1 Nov 2026, 01:30");
  assert.equal(after.when, "1 Nov 2026, 01:30");
  assert.match(before.zoneLabel, /UTC-4/);
  assert.match(after.zoneLabel, /UTC-5/);
});

test("a task with no deadline says so instead of inventing a date", () => {
  const result = tasks.deadlineText(task({ due_precision: "none", due_date: "", due_at: "", time_zone: "" }));
  assert.equal(result.when, "No deadline");
  assert.match(result.detail, /no cutoff date/i);
});

test("an invalid instant is reported rather than shown as a wrong time", () => {
  const result = tasks.deadlineText(task({ due_precision: "instant", due_at: "not-a-date", time_zone: "UTC" }));
  assert.match(result.when, /needs attention/i);
});

test("ambiguous fall-back and nonexistent spring-forward local times are caught", () => {
  assert.ok(tasks, "task display helpers are missing");
  assert.equal(tasks.localDeadlineIssue("2026-11-01T01:30", "America/New_York"), "ambiguous");
  assert.equal(tasks.localDeadlineIssue("2026-03-08T02:30", "America/New_York"), "gap");
  // Lord Howe changes by 30 minutes, so neither boundary is on the hour.
  assert.equal(tasks.localDeadlineIssue("2026-04-05T01:45", "Australia/Lord_Howe"), "ambiguous");
  assert.equal(tasks.localDeadlineIssue("2026-10-04T02:15", "Australia/Lord_Howe"), "gap");
});

test("valid wall times are not flagged, including non-hour zones and date-only deadlines", () => {
  assert.ok(tasks, "task display helpers are missing");
  assert.equal(tasks.localDeadlineIssue("2026-11-01T00:30", "America/New_York"), null);
  assert.equal(tasks.localDeadlineIssue("2026-11-01T02:30", "America/New_York"), null);
  assert.equal(tasks.localDeadlineIssue("2026-04-05T01:15", "Australia/Lord_Howe"), null);
  assert.equal(tasks.localDeadlineIssue("2026-11-12T18:00", "Asia/Kolkata"), null);
  assert.equal(tasks.localDeadlineIssue("2026-11-12", ""), null);
});

test("an edited task's zone stays available in the choice list", () => {
  assert.ok(tasks.TIME_ZONE_CHOICES.includes("Asia/Kolkata"));
  assert.deepEqual(tasks.zoneChoices("US/Pacific").slice(0, 1), ["US/Pacific"]);
  assert.deepEqual(tasks.zoneChoices("UTC"), tasks.TIME_ZONE_CHOICES);
});

test("the server's group takes precedence over a skewed browser clock", () => {
  const record = task({ due_date: "2026-12-05", today_group: "other" });
  assert.equal(tasks.taskGroup(record, new Date("2026-11-28T12:00:00Z")), "other");
});

test("a hard deadline wins over a category; a category wins over a date-only deadline", () => {
  const now = new Date("2026-11-28T12:00:00Z");
  const hard = { ...task(), due_precision: "instant", due_at: "2026-11-29T09:00:00Z", time_zone: "UTC" };
  // An exact time is a commitment: it is always discoverable in Must-do, even
  // when the user also marked a category. The category stays on the task and
  // is rendered separately on the card.
  assert.equal(tasks.taskGroup(hard, now), "must_do");
  assert.equal(tasks.taskGroup({ ...hard, category: "review_needed" }, now), "must_do");
  assert.equal(tasks.taskGroup({ ...hard, category: "waiting_on_employer" }, now), "must_do");
  // A date-only deadline has no cutoff time, so an explicit category still
  // decides the group; this holds for legacy rows with no stored category too.
  assert.equal(tasks.taskGroup({ ...task(), category: "review_needed" }, now), "review_needed");
  assert.equal(tasks.taskGroup({ ...task(), category: "waiting_on_employer" }, now), "waiting_on_employer");
  assert.equal(tasks.taskGroup({ ...task(), due_precision: "none", due_date: "", category: "review_needed" }, now), "review_needed");
  assert.equal(tasks.categoryLabel("review_needed"), "Review needed");
  assert.equal(tasks.categoryLabel("waiting_on_employer"), "Waiting on employer");
  assert.equal(tasks.categoryLabel(""), "");
});

test("date precision decides the derived group; malformed and legacy deadlines stay visible", () => {
  const now = new Date("2026-11-28T12:00:00Z");
  // Only a real YYYY-MM-DD enters the seven-day window; a date-looking string
  // with a time is malformed and falls through to Other, never Must-do.
  assert.equal(tasks.taskGroup(task({ due_precision: "date", due_date: "2026-12-01T09:00" }), now), "other");
  assert.equal(tasks.taskGroup(task({ due_precision: "date", due_date: "2026-12-01" }), now), "upcoming");
  assert.equal(tasks.taskGroup(task({ due_precision: "date", due_date: "2026-12-06" }), now), "other");
  assert.equal(tasks.taskGroup(task({ due_precision: "none", due_date: "2026-12-01" }), now), "other");
  // Preexisting data has no category column value: "" behaves like absent.
  assert.equal(tasks.taskGroup({ id: "legacy", due_precision: "date", due_date: "2026-12-01" }, now), "upcoming");
});

test("Must-do and Upcoming (7 days) are derived from the deadline, not stored", () => {
  const now = new Date("2026-11-28T12:00:00Z");
  assert.equal(tasks.taskGroup(task({ due_date: "2026-12-01" }), now), "upcoming");
  assert.equal(tasks.taskGroup(task({ due_date: "2026-12-05" }), now), "upcoming"); // inclusive 7-day edge
  assert.equal(tasks.taskGroup(task({ due_date: "2026-11-01" }), now), "upcoming"); // past still needs attention
  assert.equal(tasks.taskGroup(task({ due_date: "2026-12-06" }), now), "other");
  assert.equal(tasks.taskGroup(task({ due_precision: "none", due_date: "" }), now), "other");
  // Derivation is relative to the supplied clock, never a built-in instant.
  assert.equal(tasks.taskGroup(task({ due_date: "2026-12-06" }), new Date("2026-12-01T00:00:00Z")), "upcoming");
});

test("Today groups cover every task exactly once with honest labels", () => {
  assert.deepEqual(tasks.TODAY_GROUPS.map((group) => group.key), [
    "must_do", "review_needed", "upcoming", "waiting_on_employer", "other",
  ]);
  assert.match(tasks.TODAY_GROUPS.find((group) => group.key === "must_do").hint, /exact time/i);
  assert.match(tasks.TODAY_GROUPS.find((group) => group.key === "upcoming").label, /7 days/i);
  assert.match(tasks.TODAY_GROUPS.find((group) => group.key === "other").hint, /no deadline/i);
});

test("an offset with seconds counts them as seconds, not minutes", () => {
  // Before 1906 India used local mean time, UTC+05:53:28.
  assert.equal(tasks.localDeadlineIssue("1800-06-01T12:00", "Asia/Kolkata"), null);
});

test("every browser zone is offered once, common ones first", () => {
  assert.equal(tasks.TIME_ZONE_CHOICES[0], "Asia/Kolkata");
  assert.ok(tasks.TIME_ZONE_CHOICES.includes("America/Chicago"));
  assert.ok(tasks.TIME_ZONE_CHOICES.includes("Asia/Dubai"));
  assert.equal(new Set(tasks.TIME_ZONE_CHOICES).size, tasks.TIME_ZONE_CHOICES.length);
});
