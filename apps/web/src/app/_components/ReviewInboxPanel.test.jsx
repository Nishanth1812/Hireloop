import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.HTMLInputElement = browser.HTMLInputElement;
globalThis.HTMLTextAreaElement = browser.HTMLTextAreaElement;
globalThis.HTMLSelectElement = browser.HTMLSelectElement;
globalThis.Event = browser.Event;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

const { createRoot } = await import("react-dom/client");
const { ReviewInboxPanel } = await import("./ReviewInboxPanel");

let root;
let container;
let calls;

const applications = [
  { id: "a1", company: "Acme", role: "Engineer" },
  { id: "a2", company: "Beta", role: "Designer" },
];

const proposal = {
  id: "p1",
  evidence_id: "e1",
  evidence_subject: "Interview",
  evidence_excerpt: "Please confirm <img src=x> the interview.",
  status: "proposed",
  kind: "match",
  confidence: "high",
  reason: "Requisition REQ-1 matched one application.",
  event_type: "interview",
  title: "Review interview update",
  application_id: "a1",
  matches: [{ application_id: "a1", signals: [{ name: "requisition_id", detail: "REQ-1" }] }],
  new_company: "",
  new_role: "",
  deadline: { due_precision: "none", due_date: "", due_local: "", time_zone: "", reminder_zone: "" },
  created_at: "2026-11-28T09:30:00Z",
};

const evidence = (id, status) => ({
  id,
  source_type: "paste",
  subject: "",
  from_address: "",
  date_header: "",
  message_id: "",
  excerpt: "Raw captured text.",
  content_hash: "a".repeat(64),
  metadata: { source_kind: "text", file_name: "", attachments_ignored: false },
  retention_until: "2026-12-05T09:30:00Z",
  created_at: "2026-11-28T09:30:00Z",
  review_status: status,
});

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  calls = { prepare: [], edit: [], approve: [], dismiss: [], committed: 0 };
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

async function render(overrides = {}) {
  const props = {
    applications,
    onListEvidence: async () => [evidence("e1", "CAPTURED"), evidence("e2", "CAPTURED")],
    onListProposals: async () => ({ items: [proposal], page_size: 25, next_cursor: null }),
    onPrepare: async (id) => { calls.prepare.push(id); return proposal; },
    onEdit: async (id, patch) => { calls.edit.push([id, patch]); return proposal; },
    onApprove: async (id) => { calls.approve.push(id); return { ...proposal, status: "approved" }; },
    onDismiss: async (id) => { calls.dismiss.push(id); return { ...proposal, status: "dismissed" }; },
    onCommitted: () => { calls.committed++; },
    ...overrides,
  };
  await act(async () => root.render(<ReviewInboxPanel {...props} />));
}

function button(label) {
  return [...container.querySelectorAll("button")].find((item) => item.textContent.includes(label));
}

async function click(label) {
  const target = button(label);
  if (!target) throw new Error(`button not found: ${label}`);
  await act(async () => target.click());
}

async function setSelect(id, value) {
  const element = container.querySelector(id);
  await act(async () => {
    Object.getOwnPropertyDescriptor(browser.HTMLSelectElement.prototype, "value").set.call(element, value);
    element.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

async function setInput(id, value) {
  const element = container.querySelector(id);
  await act(async () => {
    Object.getOwnPropertyDescriptor(browser.HTMLInputElement.prototype, "value").set.call(element, value);
    element.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

test("proposals show the bounded excerpt as text and never as markup", async () => {
  await render();
  expect(container.textContent).toContain("high confidence");
  expect(container.textContent).toContain("Requisition REQ-1 matched");
  expect(container.textContent).toMatch(/no deadline proposed/i);
  const excerpt = [...container.querySelectorAll(".intake-excerpt")]
    .find((item) => item.textContent.includes("Please confirm"));
  expect(excerpt?.textContent).toContain("Please confirm");
  expect(excerpt.querySelector("img")).toBeNull();
});

test("reschedule and cancellation proposals explain what approval will change", async () => {
  const reschedule = {
    ...proposal,
    id: "p2",
    event_type: "reschedule",
    supersedes_event_id: "ev-1",
    task_id: "t1",
    task_title: "Phone screen",
    task_due: "2026-12-01",
    reason: "Move from 2026-12-01 (existing deadline) to 2026-12-15 (this update).",
  };
  const cancellation = {
    ...proposal,
    id: "p3",
    event_type: "cancellation",
    supersedes_event_id: "ev-2",
    reason: "Cancel the task with deadline 2026-12-01.",
  };
  await render({
    onListEvidence: async () => [],
    onListProposals: async () => ({ items: [reschedule, cancellation], page_size: 25, next_cursor: null }),
  });
  const text = container.textContent;
  expect(text).toContain("Move from 2026-12-01");
  expect(text).toContain("Reschedule: approval moves “Phone screen” (now due 2026-12-01)");
  expect(text).toContain("Cancellation: approval marks the existing task CANCELLED");
  expect(text).toContain("No new deadline is created");
});

const task = (id, title, status = "open") => ({
  id, title, status, due_precision: "date", due_date: "2026-12-10", due_at: "", time_zone: "", reminder_zone: "",
});

test("a cancellation without a task says so and lets the reviewer choose one", async () => {
  const cancellation = { ...proposal, event_type: "cancellation" };
  const asked = [];
  await render({
    onListProposals: async () => ({ items: [cancellation], page_size: 25, next_cursor: null }),
    onListTasks: async (id) => { asked.push(id); return [task("t1", "Phone screen"), task("t2", "Old call", "done")]; },
  });
  expect(container.textContent).toContain("cannot be approved yet");
  expect(button("Approve").disabled).toBe(true);
  await click("Edit");
  expect(asked).toEqual(["a1"]);
  const options = [...container.querySelectorAll("#review-task-p1 option")].map((option) => option.textContent);
  expect(options[0]).toBe("No task chosen");
  expect(options[1]).toContain("Phone screen");
  expect(options[2]).toContain("done");
  await setSelect("#review-task-p1", "t1");
  await saveForm();
  expect(calls.edit).toEqual([["p1", { task_id: "t1" }]]);
});

test("the task choice follows the application and stays automatic until it is changed", async () => {
  const reschedule = { ...proposal, event_type: "reschedule", task_id: "t1" };
  const asked = [];
  await render({
    onListProposals: async () => ({ items: [reschedule], page_size: 25, next_cursor: null }),
    onListTasks: async (id) => { asked.push(id); return id === "a1" ? [task("t1", "Phone screen")] : [task("t9", "Portfolio")]; },
  });
  await click("Edit");
  expect(container.querySelector("#review-task-p1").value).toBe("t1");
  await setSelect("#review-app-p1", "a2");
  expect(asked).toEqual(["a1", "a2"]);
  expect(container.querySelector("#review-task-p1").value).toBe("auto");
  expect(container.querySelector("#review-task-p1").textContent).not.toContain("Phone screen");
  await saveForm();
  expect(calls.edit[0][1]).toEqual({ application_id: "a2" });

  await click("Edit");
  await setSelect("#review-app-p1", "a2");
  await setSelect("#review-task-p1", "");
  await saveForm();
  expect(calls.edit[1][1]).toEqual({ application_id: "a2", task_id: "" });
});

test("a failed task read can be retried and other event types ask for no task", async () => {
  let attempts = 0;
  await render({ onListTasks: async () => { attempts += 1; if (attempts === 1) throw new Error("Tasks are down."); return []; } });
  await click("Edit");
  expect(container.querySelector("#review-task-p1")).toBeNull();
  await setSelect("#review-event-p1", "cancellation");
  expect(container.textContent).toContain("Tasks are down.");
  await click("Retry");
  expect(container.textContent).not.toContain("Tasks are down.");
  expect(container.textContent).toContain("no task to cancel");
});

test("captured evidence without a proposal can be prepared for review", async () => {
  await render();
  const prepareButtons = [...container.querySelectorAll("button")].filter((item) => item.textContent.includes("Prepare review"));
  expect(prepareButtons.length).toBe(1);
  await act(async () => prepareButtons[0].click());
  expect(calls.prepare).toEqual(["e2"]);
});

test("approval needs a second explicit confirmation", async () => {
  await render();
  await click("Approve");
  expect(calls.approve.length).toBe(0);
  await click("Confirm approval");
  expect(calls.approve).toEqual(["p1"]);
  expect(calls.committed).toBe(1);
});

test("dismissal needs a second explicit confirmation and commits nothing", async () => {
  await render();
  await click("Dismiss");
  expect(calls.dismiss.length).toBe(0);
  await click("Confirm dismissal");
  expect(calls.dismiss).toEqual(["p1"]);
  expect(calls.approve.length).toBe(0);
  expect(calls.committed).toBe(0);
});

test("editing sends only the fields the reviewer changed", async () => {
  await render();
  await click("Edit");
  await setInput("#review-title-p1", "Confirm the REQ-1 interview");
  await setSelect("#review-app-p1", "a2");
  await act(async () => {
    [...container.querySelectorAll("form button[type=submit]")][0].click();
  });
  expect(calls.edit.length).toBe(1);
  expect(calls.edit[0][0]).toBe("p1");
  expect(calls.edit[0][1]).toEqual({ title: "Confirm the REQ-1 interview", application_id: "a2" });
  expect(calls.approve.length).toBe(0);
});

async function saveForm() {
  await act(async () => container.querySelector("form button[type=submit]").click());
}

test("an exact time saves the time zone the field shows", async () => {
  await render();
  await click("Edit");
  await setSelect("#review-precision-p1", "instant");
  await setInput("#review-local-p1", "2026-12-10T10:00");
  const shown = container.querySelector("#review-zone-p1").value;
  expect(shown).not.toBe("");
  await saveForm();
  expect(calls.edit[0][1]).toEqual({ due_precision: "instant", due_local: "2026-12-10T10:00", time_zone: shown });
});

test("a date deadline sends the browser zone, but keeps a stored one", async () => {
  await render();
  await click("Edit");
  await setSelect("#review-precision-p1", "date");
  await setInput("#review-date-p1", "2026-12-10");
  await saveForm();
  expect(calls.edit[0][1].reminder_zone).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone);
  expect(calls.edit[0][1].time_zone).toBeUndefined();

  const stored = { ...proposal, deadline: { due_precision: "date", due_date: "2026-12-10", due_local: "", time_zone: "", reminder_zone: "Pacific/Auckland" } };
  await render({ onListProposals: async () => ({ items: [stored], page_size: 25, next_cursor: null }) });
  await click("Edit");
  await setInput("#review-date-p1", "2026-12-11");
  await saveForm();
  expect(calls.edit[1][1]).toEqual({ due_date: "2026-12-11" });
});

test("approving a date-only deadline saves the browser zone first, so it is reminded", async () => {
  const order = [];
  const dated = { ...proposal, deadline: { due_precision: "date", due_date: "2026-12-10", due_local: "", time_zone: "", reminder_zone: "" } };
  await render({
    onListProposals: async () => ({ items: [dated], page_size: 25, next_cursor: null }),
    onEdit: async (id, patch) => { order.push(patch); return { ...dated, id }; },
    onApprove: async () => { order.push("approve"); return dated; },
  });
  await click("Approve");
  await click("Confirm approval");
  expect(order).toEqual([{ reminder_zone: Intl.DateTimeFormat().resolvedOptions().timeZone }, "approve"]);
});

test("a failed zone save stops the approval", async () => {
  const dated = { ...proposal, deadline: { due_precision: "date", due_date: "2026-12-10", due_local: "", time_zone: "", reminder_zone: "" } };
  await render({
    onListProposals: async () => ({ items: [dated], page_size: 25, next_cursor: null }),
    onEdit: async () => { throw new Error("Zone not saved."); },
  });
  await click("Approve");
  await click("Confirm approval");
  expect(calls.approve).toEqual([]);
  expect(container.textContent).toContain("Zone not saved.");
});

test("only the chosen decision asks for confirmation", async () => {
  await render();
  await click("Approve");
  expect(button("Confirm approval")).toBeTruthy();
  expect(button("Confirm dismissal")).toBeFalsy();
  await click("Dismiss");
  expect(button("Confirm approval")).toBeFalsy();
  expect(button("Confirm dismissal")).toBeTruthy();
  await click("Keep reviewing");
  expect(button("Confirm dismissal")).toBeFalsy();
});

test("a review can be linked to an application outside the current page", async () => {
  await render({ onListApplications: async () => [...applications, { id: "a9", company: "Far", role: "Analyst" }] });
  await click("Edit");
  await setSelect("#review-app-p1", "a9");
  await saveForm();
  expect(calls.edit[0][1]).toEqual({ application_id: "a9" });
});

test("a failed application read is announced, can be retried and keeps the current match", async () => {
  let attempts = 0;
  await render({
    applications: [],
    onListApplications: async () => {
      if (attempts++ === 0) throw new Error("The API or database is unavailable.");
      return applications;
    },
  });
  await click("Edit");
  expect(container.querySelector('[role="alert"]').textContent).toContain("Only some applications are listed");
  expect(container.querySelector("#review-app-p1").value).toBe("a1");
  await click("Retry");
  expect(container.querySelector('[role="alert"]')).toBeNull();
  expect(container.querySelector("#review-app-p1").textContent).toContain("Engineer at Acme");
});

test("a new capture makes the open inbox read again", async () => {
  let reads = 0;
  const onListProposals = async () => { reads += 1; return { items: [], page_size: 25, next_cursor: null }; };
  const onListEvidence = async () => [];
  await render({ onListProposals, onListEvidence, refreshKey: 0 });
  await render({ onListProposals, onListEvidence, refreshKey: 1 });
  expect(reads).toBe(2);
});
