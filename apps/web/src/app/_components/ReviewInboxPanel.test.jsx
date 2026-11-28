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
  expect(text).toContain("Reschedule: approval moves the existing task");
  expect(text).toContain("Cancellation: approval marks the linked task CANCELLED");
  expect(text).toContain("No new deadline is created");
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
