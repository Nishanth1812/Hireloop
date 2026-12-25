import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

// Keyboard and screen-reader guarantees for the tracker's presentational
// components. Phase 1 could not run a live screen-reader pass, so these tests
// pin the structural prerequisites: every control is a native focusable element
// with a programmatic name, labels are associated, and loading/error/empty
// states announce themselves through a live region.

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

mock.module("next/link", () => ({
  __esModule: true,
  default: ({ children, href }) => <a href={href}>{children}</a>,
}));

const { createRoot } = await import("react-dom/client");
const { ApplicationList } = await import("./ApplicationList");
const { ApplicationCaptureForm } = await import("./ApplicationCaptureForm");
const { ApplicationEditForm } = await import("./ApplicationEditForm");
const { ApplicationFilterBar } = await import("./ApplicationFilterBar");
const { NotificationControl } = await import("./NotificationControl");
const { TaskForm } = await import("./TaskForm");
const { TodayPanel } = await import("./TodayPanel");

let root;
let container;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

function render(node) {
  return act(async () => {
    root.render(node);
  });
}

const applications = () => [
  { id: "a1", company: "Acme", role: "Designer", status: "saved" },
  { id: "a2", company: "Globex", role: "Engineer", status: "applied" },
];

const noFilters = { q: "", status: "", channel: "" };

function pageOf(items, overrides = {}) {
  return {
    items,
    page_size: 25,
    total: items.length,
    counts: { saved: items.length, applied: 0 },
    next_cursor: null,
    ...overrides,
  };
}

function noop() {}

function listProps(overrides = {}) {
  const result = overrides.result ?? pageOf(applications());
  return {
    result,
    filters: noFilters,
    page: 1,
    hasPrevious: false,
    hasNext: result.next_cursor != null,
    loading: false,
    loadError: false,
    busyId: "",
    editingId: "",
    onStatusChange: noop,
    onEdit: noop,
    onRemove: noop,
    onPrevious: noop,
    onNext: noop,
    onClearFilters: noop,
    onRetry: noop,
    ...overrides,
  };
}

function filterProps(overrides = {}) {
  return { filters: noFilters, disabled: false, onApply: noop, onClear: noop, ...overrides };
}

function accessibleName(element) {
  const label = element.getAttribute("aria-label");
  if (label) return label.trim();
  if (element.id) {
    const associated = document.querySelector(`label[for="${element.id}"]`);
    if (associated) return associated.textContent.trim();
  }
  // Buttons and links take their accessible name from their text content.
  return (element.textContent || "").trim();
}

const focusableTags = new Set(["A", "BUTTON", "INPUT", "SELECT", "TEXTAREA", "SUMMARY"]);

function assertFocusableWithName(element) {
  expect(element.getAttribute("aria-hidden")).not.toBe("true");
  expect(focusableTags.has(element.tagName)).toBe(true);
  expect(Number(element.getAttribute("tabindex") ?? 0)).toBeGreaterThanOrEqual(0);
  expect(accessibleName(element).length).toBeGreaterThan(0);
}

test("each application row exposes a labelled status control and named edit and delete buttons", async () => {
  await render(<ApplicationList {...listProps()} />);
  const rows = [...container.querySelectorAll(".application-row")];
  expect(rows.length).toBe(2);
  for (const row of rows) {
    const initial = row.querySelector(".company-initial");
    expect(initial.getAttribute("aria-hidden")).toBe("true");

    const select = row.querySelector("select.status-select");
    assertFocusableWithName(select);
    expect(select.tagName).toBe("SELECT");

    const label = row.querySelector("label.visually-hidden");
    expect(label.getAttribute("for")).toBe(select.id);
    expect(label.textContent.trim().length).toBeGreaterThan(0);

    const remove = row.querySelector("button.delete-button");
    assertFocusableWithName(remove);
    expect(remove.tagName).toBe("BUTTON");
    expect(remove.getAttribute("aria-label")).toMatch(/^Delete .+ at .+$/);

    const edit = row.querySelector("button.edit-button");
    assertFocusableWithName(edit);
    expect(edit.tagName).toBe("BUTTON");
    expect(edit.getAttribute("aria-label")).toMatch(/^Edit .+ at .+$/);
  }
});

test("the list announces loading and marks the region busy while fetching", async () => {
  await render(<ApplicationList {...listProps({ loading: true, result: pageOf([]) })} />);
  const section = container.querySelector(".application-section");
  expect(section.getAttribute("aria-busy")).toBe("true");
  const status = container.querySelector('[role="status"]');
  expect(status).not.toBeNull();
  expect(status.textContent).toMatch(/Loading applications/);
});

test("the empty state is announced through a live region", async () => {
  await render(<ApplicationList {...listProps({ result: pageOf([]) })} />);
  const status = container.querySelector('.empty-state[role="status"]');
  expect(status).not.toBeNull();
  expect(status.textContent).toMatch(/next opportunity/i);
});

test("a filtered-out list offers a clear action instead of an empty pipeline", async () => {
  await render(<ApplicationList {...listProps({ result: pageOf([]), filters: { q: "acme", status: "", channel: "" } })} />);
  const status = container.querySelector('.empty-state[role="status"]');
  expect(status).not.toBeNull();
  expect(status.textContent).toMatch(/nothing matches/i);
  const clear = [...container.querySelectorAll("button")].find((button) => button.textContent.trim() === "Clear filters");
  assertFocusableWithName(clear);
});

test("a load failure is announced and does not render stale rows", async () => {
  let retries = 0;
  await render(<ApplicationList {...listProps({ loadError: true, result: pageOf([]), onRetry: () => { retries++; } })} />);
  expect(container.querySelectorAll(".application-row").length).toBe(0);
  const status = container.querySelector('[role="status"]');
  expect(status).not.toBeNull();
  expect(status.textContent).toMatch(/could not be loaded/i);
  const retry = [...container.querySelectorAll("button")].find((button) => button.textContent.trim() === "Try again");
  assertFocusableWithName(retry);
  await act(async () => retry.click());
  expect(retries).toBe(1);
});

test("the result summary reports the honest total, not the page size", async () => {
  await render(<ApplicationList {...listProps({ result: pageOf(applications(), { total: 42, counts: { saved: 40, applied: 2 } }) })} />);
  const summary = container.querySelector(".results-summary");
  expect(summary.getAttribute("role")).toBe("status");
  expect(summary.textContent).toMatch(/Showing 2 on this page · 42 total/);
});

test("pagination is native, named, and bounded at both ends", async () => {
  await render(<ApplicationList {...listProps({ result: pageOf(applications(), { total: 42, next_cursor: "cursor-1" }) })} />);
  let nav = container.querySelector("nav.pagination");
  expect(nav).not.toBeNull();
  expect(nav.getAttribute("aria-label")).toMatch(/pages/i);
  expect(nav.textContent).toMatch(/Page 1/);
  const buttons = [...nav.querySelectorAll("button")];
  expect(buttons.map((button) => button.textContent.trim())).toEqual(["Previous", "Next"]);
  for (const button of buttons) assertFocusableWithName(button);
  expect(buttons[0].disabled).toBe(true);
  expect(buttons[1].disabled).toBe(false);

  await render(<ApplicationList {...listProps({ page: 2, hasPrevious: true, result: pageOf(applications(), { total: 42, next_cursor: null }) })} />);
  nav = container.querySelector("nav.pagination");
  expect(nav.textContent).toMatch(/Page 2/);
  const lastButtons = [...nav.querySelectorAll("button")];
  expect(lastButtons[0].disabled).toBe(false);
  expect(lastButtons[1].disabled).toBe(true);
});

test("a single page of results does not render dead pagination controls", async () => {
  await render(<ApplicationList {...listProps({ result: pageOf(applications()) })} />);
  expect(container.querySelector("nav.pagination")).toBeNull();
});

test("a row being updated disables only its own controls", async () => {
  await render(<ApplicationList {...listProps({ busyId: "a1" })} />);
  const rows = [...container.querySelectorAll(".application-row")];
  expect(rows[0].querySelector("select").disabled).toBe(true);
  expect(rows[0].querySelector("button.delete-button").disabled).toBe(true);
  expect(rows[1].querySelector("select").disabled).toBe(false);
  expect(rows[1].querySelector("button.delete-button").disabled).toBe(false);
});

test("editing prevents conflicting row changes and saving locks row actions", async () => {
  await render(<ApplicationList {...listProps({ editingId: "a1" })} />);
  let rows = [...container.querySelectorAll(".application-row")];
  expect(rows[0].querySelector("select").disabled).toBe(true);
  expect(rows[0].querySelector(".delete-button").disabled).toBe(true);
  expect(rows[1].querySelector("select").disabled).toBe(false);
  await render(<ApplicationList {...listProps({ editingId: "a1", saving: true })} />);
  rows = [...container.querySelectorAll(".application-row")];
  for (const row of rows) {
    for (const control of row.querySelectorAll("select, button")) expect(control.disabled).toBe(true);
  }
});

test("the filter bar labels every control and applies on submit or change", async () => {
  const applied = [];
  await render(<ApplicationFilterBar {...filterProps({ onApply: (filters) => applied.push(filters) })} />);
  for (const id of ["filter-q", "filter-status", "filter-channel"]) {
    const field = container.querySelector(`#${id}`);
    expect(field).not.toBeNull();
    assertFocusableWithName(field);
    const label = container.querySelector(`label[for="${id}"]`);
    expect(label).not.toBeNull();
    expect(label.textContent.trim().length).toBeGreaterThan(0);
    expect(field.hasAttribute("required")).toBe(false);
  }
  const submit = container.querySelector('button[type="submit"]');
  assertFocusableWithName(submit);

  const search = container.querySelector("#filter-q");
  const setValue = Object.getOwnPropertyDescriptor(browser.HTMLInputElement.prototype, "value").set;
  await act(async () => {
    setValue.call(search, "acme");
    search.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
  await act(async () => {
    container.querySelector("form").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true }));
  });
  expect(applied.at(-1)).toEqual({ q: "acme", status: "", channel: "" });
});

test("changing a filter select applies immediately", async () => {
  const applied = [];
  await render(<ApplicationFilterBar {...filterProps({ onApply: (filters) => applied.push(filters) })} />);
  const status = container.querySelector("#filter-status");
  await act(async () => {
    status.value = "applied";
    status.dispatchEvent(new browser.Event("change", { bubbles: true }));
  });
  expect(applied.at(-1).status).toBe("applied");
});

test("the filter bar is disabled while the list is loading or saving", async () => {
  await render(<ApplicationFilterBar {...filterProps({ disabled: true })} />);
  for (const id of ["filter-q", "filter-status", "filter-channel"]) {
    expect(container.querySelector(`#${id}`).disabled).toBe(true);
  }
  expect(container.querySelector('button[type="submit"]').disabled).toBe(true);
});

test("the capture panel is hidden while an edit is open without unmounting the form", async () => {
  await render(<ApplicationCaptureForm saving={false} hidden onSubmit={noop} />);
  const panel = container.querySelector(".capture-panel");
  expect(panel.hasAttribute("hidden")).toBe(true);
  // The form itself is still mounted, so half-typed capture is not lost.
  expect(container.querySelector("#company")).not.toBeNull();
});

test("capture form labels every field and marks company and role required", async () => {
  await render(<ApplicationCaptureForm saving={false} onSubmit={noop} />);
  for (const id of ["company", "role", "status", "url", "source", "channel", "job_id", "applied_on", "address", "application_email", "notes"]) {
    const field = container.querySelector(`#${id}`);
    expect(field).not.toBeNull();
    assertFocusableWithName(field);
    const label = container.querySelector(`label[for="${id}"]`);
    expect(label).not.toBeNull();
    expect(label.textContent.trim().length).toBeGreaterThan(0);
  }
  expect(container.querySelector("#company").hasAttribute("required")).toBe(true);
  expect(container.querySelector("#role").hasAttribute("required")).toBe(true);
  for (const id of ["status", "url", "source", "channel", "job_id", "applied_on", "address", "application_email", "notes"]) {
    expect(container.querySelector(`#${id}`).hasAttribute("required")).toBe(false);
  }
  expect(container.querySelector("#status").tagName).toBe("SELECT");
  expect(container.querySelector("#channel").tagName).toBe("SELECT");
  // The date field is date-only: no time can be recorded here.
  expect(container.querySelector("#applied_on").getAttribute("type")).toBe("date");
  // The recorded address explains how to verify address control, without
  // implying that Hireloop connects an inbox or uses it for notifications.
  const captureEmail = container.querySelector("#application_email");
  expect(captureEmail.getAttribute("type")).toBe("email");
  expect(captureEmail.getAttribute("aria-describedby")).toBe("application_email-help");
  const captureHelp = container.querySelector("#application_email-help");
  expect(captureHelp).not.toBeNull();
  expect(captureHelp.textContent).toMatch(/verify address control/i);
  expect(captureHelp.textContent).toMatch(/does not.*notifications/i);
});

test("the submit button is a native button that reflects the saving state", async () => {
  await render(<ApplicationCaptureForm saving={false} onSubmit={noop} />);
  let button = container.querySelector('button[type="submit"]');
  assertFocusableWithName(button);
  expect(button.disabled).toBe(false);
  expect(button.textContent).toBe("Add application");

  await render(<ApplicationCaptureForm saving={true} onSubmit={noop} />);
  button = container.querySelector('button[type="submit"]');
  expect(button.disabled).toBe(true);
  expect(button.textContent).toBe("Adding…");
});

const taskApplication = { id: "a1", company: "Acme", role: "Engineer", status: "saved" };

const dateTask = {
  id: "t1", application_id: "a1", title: "Submit form", status: "open",
  due_precision: "date", due_date: "2026-11-12", due_local: "", due_at: "", time_zone: "",
  created_at: "2026-11-01T09:00:00Z",
};

function taskFormProps(overrides = {}) {
  return {
    application: taskApplication,
    task: null,
    applications: [taskApplication],
    saving: false,
    onSave: noop,
    onCancel: noop,
    ...overrides,
  };
}

function todayProps(overrides = {}) {
  const tasks = overrides.tasks ?? [dateTask];
  return {
    tasks,
    applications: [taskApplication],
    emailIdentities: [],
    total: overrides.total ?? tasks.length,
    page: 1,
    hasPrevious: false,
    hasNext: false,
    loading: false,
    loadError: false,
    showAll: false,
    group: "",
    groupCounts: {},
    busyId: "",
    reminderStatusAvailable: false,
    reminderStatus: undefined,
    onToggleFinished: noop,
    onGroupChange: noop,
    onPrevious: noop,
    onNext: noop,
    onEdit: noop,
    onComplete: noop,
    onCancel: noop,
    onExport: noop,
    onRetry: noop,
    ...overrides,
  };
}

test("Today load failure offers a named retry action", async () => {
  let retries = 0;
  await render(<TodayPanel {...todayProps({ loadError: true, onRetry: () => { retries++; } })} />);
  const retry = [...container.querySelectorAll("button")].find((button) => button.textContent.trim() === "Try again");
  assertFocusableWithName(retry);
  await act(async () => retry.click());
  expect(retries).toBe(1);
});

test("task form labels every base control and starts with no deadline", async () => {
  await render(<TaskForm {...taskFormProps()} />);
  for (const id of ["task-application", "task-title-input", "task-precision"]) {
    const field = container.querySelector(`#${id}`);
    expect(field).not.toBeNull();
    assertFocusableWithName(field);
    const label = container.querySelector(`label[for="${id}"]`);
    expect(label).not.toBeNull();
    expect(label.textContent.trim().length).toBeGreaterThan(0);
  }
  expect(container.querySelector("#task-title-input").hasAttribute("required")).toBe(true);
  expect(container.querySelector("#task-precision").value).toBe("none");
  // No date, time or zone control exists until a deadline precision is chosen.
  expect(container.querySelector("#task-due-date")).toBeNull();
  expect(container.querySelector("#task-due-local")).toBeNull();
  expect(container.querySelector("#task-time-zone")).toBeNull();
  const submit = container.querySelector('button[type="submit"]');
  assertFocusableWithName(submit);
  const cancel = [...container.querySelectorAll("button")].find((b) => b.textContent.trim() === "Cancel");
  assertFocusableWithName(cancel);
});

test("date-only and exact deadline controls are distinct and labelled", async () => {
  await render(<TaskForm key="date-task" {...taskFormProps({ task: { ...dateTask, due_precision: "date" } })} />);
  const date = container.querySelector("#task-due-date");
  expect(date).not.toBeNull();
  expect(date.getAttribute("type")).toBe("date");
  assertFocusableWithName(date);
  const dateLabel = container.querySelector('label[for="task-due-date"]');
  expect(dateLabel).not.toBeNull();
  expect(dateLabel.textContent.trim()).toMatch(/due date/i);
  expect(container.querySelector("#task-time-zone")).toBeNull();
  expect(container.textContent).toMatch(/never implies a time/i);
  expect(container.textContent).toMatch(/approximate reminders/i);
  expect(container.textContent).toMatch(/not a guaranteed cutoff/i);

  await render(<TaskForm key="instant-task" {...taskFormProps({ task: {
    ...dateTask, id: "t2", due_precision: "instant", due_local: "2026-11-12T18:00", time_zone: "Asia/Kolkata",
  } })} />);
  const local = container.querySelector("#task-due-local");
  expect(local).not.toBeNull();
  expect(local.getAttribute("type")).toBe("datetime-local");
  assertFocusableWithName(local);
  const zone = container.querySelector("#task-time-zone");
  assertFocusableWithName(zone);
  expect(zone.value).toBe("Asia/Kolkata");
  expect(zone.hasAttribute("required")).toBe(true);
  expect([...zone.options].some((option) => option.value === "")).toBe(true);
  expect(container.querySelector("#task-due-date")).toBeNull();
});

test("task form offers only the two stored categories and pre-fills an edit", async () => {
  await render(<TaskForm {...taskFormProps({ task: { ...dateTask, category: "review_needed" } })} />);
  const select = container.querySelector("#task-category");
  expect(select).not.toBeNull();
  assertFocusableWithName(select);
  expect(container.querySelector('label[for="task-category"]')).not.toBeNull();
  expect([...select.options].map((option) => option.value)).toEqual(["", "review_needed", "waiting_on_employer"]);
  expect(select.value).toBe("review_needed");
  expect(container.textContent).toMatch(/derived from the deadline/i);
  expect(container.textContent).toMatch(/exact-time deadline always appears in Must-do/i);
});

test("Today groups each open action under its explicit or derived category", async () => {
  const day = (offset) => new Date(Date.now() + offset * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
  const tasks = [
    { ...dateTask, id: "m1", title: "Hard deadline", due_precision: "instant",
      due_at: `${day(2)}T09:00:00Z`, due_local: "", time_zone: "UTC" },
    { ...dateTask, id: "m2", title: "Categorised hard deadline", category: "review_needed",
      due_precision: "instant", due_at: `${day(3)}T09:00:00Z`, due_local: "", time_zone: "UTC" },
    { ...dateTask, id: "r1", title: "Needs review", category: "review_needed" },
    { ...dateTask, id: "u1", title: "Due soon", due_date: day(4) },
    { ...dateTask, id: "w1", title: "Awaiting employer", category: "waiting_on_employer" },
    { ...dateTask, id: "o1", title: "No deadline", due_precision: "none", due_date: "" },
  ];
  await render(<TodayPanel {...todayProps({ tasks })} />);
  const sections = [...container.querySelectorAll(".today-group")];
  const names = sections.map((section) => section.querySelector("h3").textContent.trim());
  expect(names).toEqual(["Must-do", "Review needed", "Upcoming (7 days)", "Waiting on employer", "Other actions"]);
  for (const section of sections) {
    const heading = section.querySelector("h3");
    expect(section.getAttribute("aria-labelledby")).toBe(heading.id);
  }
  const expectedBySection = {
    "Must-do": ["Hard deadline", "Categorised hard deadline"],
    "Review needed": ["Needs review"],
    "Upcoming (7 days)": ["Due soon"],
    "Waiting on employer": ["Awaiting employer"],
    "Other actions": ["No deadline"],
  };
  for (const section of sections) {
    const name = section.querySelector("h3").textContent.trim();
    for (const title of expectedBySection[name]) expect(section.textContent).toContain(title);
  }
  // A hard deadline with a category stays in Must-do, but its category is not
  // lost: it is visible on the card so the user's decision is still honoured.
  const categorised = [...container.querySelectorAll(".task-row")]
    .find((row) => row.textContent.includes("Categorised hard deadline"));
  expect(categorised.textContent).toMatch(/Category: Review needed/);
  const plain = [...container.querySelectorAll(".task-row")]
    .find((row) => row.textContent.includes("Hard deadline") && !row.textContent.includes("Categorised"));
  expect(plain.textContent).not.toMatch(/Category:/);
  // Every open task is still rendered exactly once, with its honest deadline.
  expect(container.querySelectorAll(".task-row")).toHaveLength(tasks.length);
  expect(container.textContent).toMatch(/cutoff time unspecified/i);
});

test("Today exposes every group with server counts, even groups absent from this page", async () => {
  let selected = "";
  const groupCounts = { must_do: 1, review_needed: 3, upcoming: 0, waiting_on_employer: 2, other: 0 };
  await render(<TodayPanel {...todayProps({
    groupCounts, onGroupChange: (group) => { selected = group; },
  })} />);
  const nav = container.querySelector("nav.group-nav");
  expect(nav).not.toBeNull();
  expect(nav.getAttribute("aria-label")).toMatch(/today groups/i);
  const tabs = [...nav.querySelectorAll("button")];
  expect(tabs.map((tab) => tab.textContent.trim())).toEqual([
    "All actions 6", "Must-do 1", "Review needed 3", "Upcoming (7 days) 0", "Waiting on employer 2", "Other actions 0",
  ]);
  for (const tab of tabs) assertFocusableWithName(tab);
  expect(tabs[0].getAttribute("aria-pressed")).toBe("true");
  // A category with no row on this page is still discoverable and clickable.
  await act(async () => tabs[2].click());
  expect(selected).toBe("review_needed");
});

test("a selected group renders only that server-filtered group's bounded page", async () => {
  const review = { ...dateTask, id: "r1", title: "Needs review", category: "review_needed" };
  const hard = { ...dateTask, id: "m1", title: "Hard deadline", due_precision: "instant",
    due_at: "2026-12-01T09:00:00Z", time_zone: "UTC" };
  // A grouped response is already server-filtered: its page holds only that
  // group's rows (the hard deadline lives on a different group's page).
  await render(<TodayPanel {...todayProps({
    tasks: [review], group: "review_needed", total: 1,
    groupCounts: { must_do: 1, review_needed: 1, upcoming: 0, waiting_on_employer: 0, other: 0 },
  })} />);
  const sections = [...container.querySelectorAll(".today-group")];
  expect(sections.map((section) => section.querySelector("h3").textContent.trim())).toEqual(["Review needed"]);
  expect(sections[0].textContent).toContain("Needs review");
  expect([...container.querySelectorAll(".task-row")]
    .some((row) => row.textContent.includes(hard.title))).toBe(false);
  expect(container.querySelector("nav.group-nav button[aria-pressed='true']").textContent).toMatch(/Review needed/);
});

test("Today cards name every action control and state the date-only precision", async () => {
  await render(<TodayPanel {...todayProps()} />);
  const section = container.querySelector(".today-panel");
  expect(section.getAttribute("aria-labelledby")).toBe("today-title");
  const row = container.querySelector(".task-row");
  expect(row).not.toBeNull();
  expect(row.textContent).toContain("Submit form");
  expect(row.textContent).toContain("12 Nov 2026");
  expect(row.textContent).toMatch(/cutoff time unspecified/i);
  for (const label of [/Edit task Submit form/, /Mark Submit form complete/, /Cancel Submit form/]) {
    const button = [...row.querySelectorAll("button")].find((b) => label.test(b.getAttribute("aria-label") || ""));
    expect(button).not.toBeNull();
    assertFocusableWithName(button);
  }
  const toggle = [...section.querySelectorAll("button")].find((b) => /Show finished/.test(b.textContent));
  assertFocusableWithName(toggle);
  expect(toggle.getAttribute("aria-pressed")).toBe("false");
});

test("Today cards show the linked application source and identity verification status", async () => {
  const application = {
    ...taskApplication,
    source: "Campus career portal",
    address: "recruiting@example.com",
    application_email: "apply@example.com",
  };
  await render(<TodayPanel {...todayProps({ applications: [application] })} />);
  const row = container.querySelector(".task-row");
  expect(row.textContent).toContain("Source: Campus career portal");
  expect(row.textContent).toContain("Address used: recruiting@example.com");
  expect(row.textContent).toContain("Application email: apply@example.com (unverified; never used for notifications)");
  await render(<TodayPanel {...todayProps({ applications: [application], emailIdentities: [{ id: "id-1", email_address: "APPLY@example.com", label: "Work", verified: true }] })} />);
  expect(container.querySelector(".task-row").textContent).toContain("Application email: apply@example.com (verified; never used for notifications)");
});

test("Today keeps provider acceptance distinct from confirmed delivery", async () => {
  await render(<TodayPanel {...todayProps({
    reminderStatusAvailable: true,
    reminderStatus: { t1: [{ timing: "24h_before", state: "accepted" }] },
  })} />);
  const statuses = [...container.querySelectorAll('.task-row [role="status"]')];
  expect(statuses).toHaveLength(1);
  expect(statuses[0].textContent).toMatch(/provider accepted the request/i);
  expect(statuses[0].textContent).toMatch(/delivery not confirmed/i);
  expect(statuses[0].textContent).not.toMatch(/delivered/i);
});

test("Today labels date-only reminder delivery as approximate without inventing a time", async () => {
  await render(<TodayPanel {...todayProps({
    reminderStatusAvailable: true,
    reminderStatus: { t1: [{ timing: "morning_of_approx", state: "delivered" }] },
  })} />);
  const status = container.querySelector('.task-row [role="status"]');
  expect(status.textContent).toMatch(/approximate reminder \(morning of\): delivered/i);
  expect(status.textContent).not.toMatch(/\b09:00\b|\b9:00\b/);
});

test("Today distinguishes unavailable status from no scheduled reminders and explains suppression", async () => {
  await render(<TodayPanel {...todayProps({ reminderStatusAvailable: false })} />);
  expect(container.querySelector('.task-row [role="status"]').textContent).toMatch(/status unavailable/i);

  await render(<TodayPanel {...todayProps({ reminderStatusAvailable: true, reminderStatus: { t1: [] } })} />);
  expect(container.querySelector('.task-row [role="status"]').textContent).toMatch(/no reminder scheduled/i);

  await render(<TodayPanel {...todayProps({
    reminderStatusAvailable: true,
    reminderStatus: { t1: [{ timing: "2h_before", state: "suppressed", suppress_reason: "completed" }] },
  })} />);
  expect(container.querySelector('.task-row [role="status"]').textContent).toMatch(/not sent.*completed/i);

  await render(<TodayPanel {...todayProps({
    reminderStatusAvailable: true,
    reminderStatus: { t1: [{ timing: "2h_before", state: "suppressed", suppress_reason: "deadline_passed" }] },
  })} />);
  expect(container.querySelector('.task-row [role="status"]').textContent).toMatch(/not sent.*deadline passed/i);
});

test("Today uses cautious labels for every reminder state", async () => {
  const states = [
    ["scheduled", /scheduled/i],
    ["leased", /being sent/i],
    ["uncertain", /may or may not have been sent/i],
    ["failed", /send failed; retrying/i],
    ["exhausted", /not delivered/i],
    ["permanent_failed", /not delivered/i],
    ["future_state", /delivery status unavailable/i],
  ];
  for (const [state, expected] of states) {
    await render(<TodayPanel {...todayProps({
      reminderStatusAvailable: true,
      reminderStatus: { t1: [{ timing: "2h_before", state }] },
    })} />);
    const status = container.querySelector('.task-row [role="status"]');
    expect(status.textContent).toMatch(expected);
    if (state !== "scheduled" && state !== "leased") expect(status.textContent).not.toBe("2h reminder: delivered");
  }
});

test("Today cards show a focusable calendar export control", async () => {
  const exported = [];
  await render(<TodayPanel {...todayProps({ onExport: (task) => exported.push(task) })} />);
  const row = container.querySelector(".task-row");
  for (const label of [/Edit task Submit form/, /Mark Submit form complete/, /Cancel Submit form/]) {
    const button = [...row.querySelectorAll("button")].find((b) => label.test(b.getAttribute("aria-label") || ""));
    expect(button).not.toBeNull();
    assertFocusableWithName(button);
  }
  const exportButton = [...row.querySelectorAll("button")]
    .find((b) => (b.getAttribute("aria-label") || "").trim() === "Export Submit form calendar entry");
  expect(exportButton).not.toBeNull();
  assertFocusableWithName(exportButton);
  await act(async () => exportButton.click());
  expect(exported).toEqual([dateTask]);

  // Finished rows keep their export control.
  await render(<TodayPanel {...todayProps({ tasks: [{ ...dateTask, id: "t2", title: "Done task", status: "done" }], showAll: true })} />);
  const finishedRow = container.querySelector(".task-row");
  expect([...finishedRow.querySelectorAll("button")].some((b) => /Export Done task calendar entry/.test(b.getAttribute("aria-label") || ""))).toBe(true);
});

test("Today announces loading, empty and failed states and shows finished only on request", async () => {
  await render(<TodayPanel {...todayProps({ loading: true, tasks: [] })} />);
  expect(container.querySelector(".today-panel").getAttribute("aria-busy")).toBe("true");
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Loading actions/);

  await render(<TodayPanel {...todayProps({ tasks: [], loadError: true })} />);
  expect(container.querySelector('[role="status"]').textContent).toMatch(/could not be loaded/i);

  await render(<TodayPanel {...todayProps({ tasks: [] })} />);
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Nothing open/);
  expect(container.querySelectorAll(".task-row").length).toBe(0);

  const finished = { ...dateTask, id: "t2", title: "Done task", status: "done" };
  await render(<TodayPanel {...todayProps({ tasks: [finished] })} />);
  expect(container.querySelectorAll(".task-row").length).toBe(0);
  await render(<TodayPanel {...todayProps({ tasks: [finished], showAll: true })} />);
  expect(container.querySelectorAll(".task-row").length).toBe(1);
  expect(container.textContent).toMatch(/Status: done/i);
});

test("Today names its page controls, disables them at the bounds and reports the honest total", async () => {
  await render(<TodayPanel {...todayProps({ total: 42, hasNext: true })} />);
  const summary = container.querySelector(".today-panel .results-summary");
  expect(summary.getAttribute("role")).toBe("status");
  expect(summary.textContent).toMatch(/Showing 1 on this page · 42 total/);
  let nav = container.querySelector("nav.today-pagination");
  expect(nav).not.toBeNull();
  expect(nav.getAttribute("aria-label")).toMatch(/today pages/i);
  let buttons = [...nav.querySelectorAll("button")];
  expect(buttons.map((button) => button.textContent.trim())).toEqual(["Previous", "Next"]);
  for (const button of buttons) assertFocusableWithName(button);
  expect(buttons[0].disabled).toBe(true);
  expect(buttons[1].disabled).toBe(false);

  await render(<TodayPanel {...todayProps({
    total: 42, page: 2, hasPrevious: true, hasNext: false,
    tasks: [{ ...dateTask, id: "t2", title: "Second" }],
  })} />);
  nav = container.querySelector("nav.today-pagination");
  expect(nav.textContent).toMatch(/Page 2/);
  buttons = [...nav.querySelectorAll("button")];
  expect(buttons[0].disabled).toBe(false);
  expect(buttons[1].disabled).toBe(true);

  await render(<TodayPanel {...todayProps({ total: 1 })} />);
  expect(container.querySelector("nav.today-pagination")).toBeNull();
});

test("a busy task disables only its own action buttons", async () => {
  const other = { ...dateTask, id: "t2", title: "Other" };
  await render(<TodayPanel {...todayProps({ tasks: [dateTask, other], busyId: "t1" })} />);
  const rows = [...container.querySelectorAll(".task-row")];
  for (const button of rows[0].querySelectorAll("button")) expect(button.disabled).toBe(true);
  for (const button of rows[1].querySelectorAll("button")) expect(button.disabled).toBe(false);
});

test("the edit form labels every field, pre-fills values, and offers save and cancel", async () => {
  const application = {
    id: "a1",
    company: "Acme",
    role: "Designer",
    status: "applied",
    source: "Referral",
    address: "me@example.com",
    url: "https://jobs.example.com/42",
    channel: "campus",
    job_id: "REQ-42",
    applied_on: "2026-11-02",
    application_email: "me@example.com",
    notes: "Placement cell notice.",
  };
  await render(<ApplicationEditForm application={application} saving={false} onSave={noop} onCancel={noop} />);
  for (const id of ["edit-company", "edit-role", "edit-status", "edit-url", "edit-source", "edit-channel", "edit-job_id", "edit-applied_on", "edit-address", "edit-application_email", "edit-notes"]) {
    const field = container.querySelector(`#${id}`);
    expect(field).not.toBeNull();
    assertFocusableWithName(field);
    const label = container.querySelector(`label[for="${id}"]`);
    expect(label).not.toBeNull();
    expect(label.textContent.trim().length).toBeGreaterThan(0);
  }
  expect(container.querySelector("#edit-company").value).toBe("Acme");
  expect(container.querySelector("#edit-source").value).toBe("Referral");
  expect(container.querySelector("#edit-address").value).toBe("me@example.com");
  expect(container.querySelector("#edit-application_email").value).toBe("me@example.com");
  const editEmail = container.querySelector("#edit-application_email");
  expect(editEmail.getAttribute("type")).toBe("email");
  expect(editEmail.getAttribute("aria-describedby")).toBe("edit-application_email-help");
  const editHelp = container.querySelector("#edit-application_email-help");
  expect(editHelp).not.toBeNull();
  expect(editHelp.textContent).toMatch(/verify address control/i);
  expect(editHelp.textContent).toMatch(/does not.*notifications/i);
  expect(container.querySelector("#edit-url").value).toBe("https://jobs.example.com/42");
  expect(container.querySelector("#edit-channel").value).toBe("campus");
  expect(container.querySelector("#edit-job_id").value).toBe("REQ-42");
  expect(container.querySelector("#edit-applied_on").value).toBe("2026-11-02");
  expect(container.querySelector("#edit-notes").value).toBe("Placement cell notice.");
  const submit = container.querySelector('button[type="submit"]');
  assertFocusableWithName(submit);
  const cancel = [...container.querySelectorAll("button")].find((b) => b.textContent.trim() === "Cancel");
  assertFocusableWithName(cancel);
});

function notificationProps(overrides = {}) {
  return {
    enabled: true,
    loading: false,
    saving: false,
    error: "",
    notice: "",
    onChange: noop,
    ...overrides,
  };
}

test("the notification control is a labelled native checkbox with truthful wording", async () => {
  await render(<NotificationControl {...notificationProps()} />);
  const section = container.querySelector(".notification-control");
  expect(section.getAttribute("aria-labelledby")).toBe("notifications-title");

  const checkbox = container.querySelector("#notifications-enabled");
  assertFocusableWithName(checkbox);
  expect(checkbox.tagName).toBe("INPUT");
  expect(checkbox.type).toBe("checkbox");
  expect(checkbox.checked).toBe(true);
  expect(checkbox.hasAttribute("disabled")).toBe(false);

  const label = container.querySelector('label[for="notifications-enabled"]');
  expect(label).not.toBeNull();
  expect(label.textContent.trim()).toMatch(/reminders/i);

  const describedBy = (checkbox.getAttribute("aria-describedby") || "").split(/\s+/);
  expect(describedBy).toContain("notifications-state");
  expect(describedBy).toContain("notifications-detail");

  const detail = container.querySelector("#notifications-detail").textContent;
  expect(detail).toMatch(/does not guarantee/i);
  expect(detail).toMatch(/does not activate the reminder worker/i);
  expect(container.querySelector(".notification-state").textContent).toMatch(/preference is on/i);
});

test("the notification control marks itself busy and disables the checkbox while loading or saving", async () => {
  await render(<NotificationControl {...notificationProps({ enabled: null, loading: true })} />);
  let section = container.querySelector(".notification-control");
  expect(section.getAttribute("aria-busy")).toBe("true");
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Loading notification settings/i);
  expect(container.querySelector("#notifications-enabled").disabled).toBe(true);

  await render(<NotificationControl {...notificationProps({ saving: true })} />);
  section = container.querySelector(".notification-control");
  expect(section.getAttribute("aria-busy")).toBe("true");
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Saving your preference/i);
  expect(container.querySelector("#notifications-enabled").disabled).toBe(true);

  await render(<NotificationControl {...notificationProps()} />);
  section = container.querySelector(".notification-control");
  expect(section.getAttribute("aria-busy")).toBe("false");
  expect(container.querySelector("#notifications-enabled").disabled).toBe(false);
});

test("the notification control announces load errors and saved confirmations", async () => {
  await render(<NotificationControl {...notificationProps({ enabled: null, error: "Settings unavailable." })} />);
  expect(container.querySelector('[role="alert"]').textContent).toBe("Settings unavailable.");
  expect(container.querySelector(".notification-state").textContent).toBe("Your reminder preference is unknown.");
  expect(container.querySelector(".notification-control").getAttribute("aria-busy")).toBe("false");
  expect(container.querySelector("#notifications-enabled").disabled).toBe(true);

  await render(<NotificationControl {...notificationProps({ notice: "Reminders turned off." })} />);
  const confirmation = container.querySelector(".success-message");
  expect(confirmation.getAttribute("role")).toBe("status");
  expect(confirmation.textContent).toMatch(/turned off/i);
});

test("the notification checkbox follows the confirmed value and reports changes", async () => {
  const changes = [];
  await render(<NotificationControl {...notificationProps({ enabled: false, onChange: (value) => changes.push(value) })} />);
  const checkbox = container.querySelector("#notifications-enabled");
  expect(checkbox.checked).toBe(false);
  expect(container.querySelector(".notification-state").textContent).toMatch(/preference is off/i);

  await act(async () => { checkbox.click(); });
  expect(changes).toEqual([true]);
});

test("the status filter offers every stage", async () => {
  await render(<ApplicationFilterBar {...filterProps()} />);
  const values = [...container.querySelectorAll("#filter-status option")].map((option) => option.value);
  expect(values).toEqual(["", "saved", "applied", "interviewing", "offer", "accepted", "rejected", "withdrawn"]);
});

test("rows stay in place while the list reloads, so focus is not lost", async () => {
  await render(<ApplicationList {...listProps({ loading: true })} />);
  expect(container.querySelector("button.edit-button")).not.toBeNull();
  expect(container.querySelector(".loading")).toBeNull();
});
