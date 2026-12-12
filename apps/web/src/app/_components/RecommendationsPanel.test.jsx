import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

const { createRoot } = await import("react-dom/client");
const { RecommendationsPanel } = await import("./RecommendationsPanel");

let root;
let container;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

const app = (overrides = {}) => ({
  id: "a1", company: "Acme", role: "Engineer", status: "offer", source: "", address: "", url: "https://x.test/1",
  channel: "", job_id: "", applied_on: "", application_email: "", notes: "", ...overrides,
});

test("renders a labelled, prioritised list and says it covers only loaded records", async () => {
  await act(async () => root.render(<RecommendationsPanel applications={[app()]} />));
  expect(container.querySelector("#recommendations-heading").textContent).toBe("Suggested next steps");
  const items = container.querySelectorAll(".recommendation");
  expect(items.length).toBe(1);
  expect(items[0].classList.contains("recommendation-high")).toBe(true);
  expect(container.textContent).toContain("Decide on the offer for Engineer at Acme");
  expect(container.textContent).toContain("loaded on this page");
});

test("shows an empty state when nothing needs attention", async () => {
  await act(async () => root.render(<RecommendationsPanel applications={[app({ status: "rejected" })]} />));
  expect(container.textContent).toContain("Nothing needs attention right now.");
  expect(container.querySelectorAll(".recommendation").length).toBe(0);
});

test("adds a date-only task on the right application and reports it", async () => {
  const calls = [];
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async (path, options = {}) => {
    calls.push({ path: String(path), options });
    return Response.json({ id: "t1" }, { status: 201 });
  };
  let refreshed = 0;
  try {
    await act(async () => root.render(
      <RecommendationsPanel applications={[app()]} getToken={async () => "tok"} onTaskCreated={() => { refreshed += 1; }} />,
    ));
    const button = container.querySelector("button");
    expect(button.getAttribute("aria-label")).toBe("Add task: Decide on the offer: Engineer at Acme");
    await act(async () => { button.click(); });
    expect(calls.length).toBe(1);
    expect(calls[0].path).toBe("/api/tasks");
    expect(calls[0].options.headers.Authorization).toBe("Bearer tok");
    const body = JSON.parse(calls[0].options.body);
    expect(body.application_id).toBe("a1");
    expect(body.due_precision).toBe("date");
    expect(body.due_date).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(refreshed).toBe(1);
    expect(container.querySelector("button")).toBeNull();
    expect(container.textContent).toContain("Task added");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("shows no task button without a token provider and an alert when creation fails", async () => {
  await act(async () => root.render(<RecommendationsPanel applications={[app()]} />));
  expect(container.querySelector("button")).toBeNull();
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response("{}", { status: 503 });
  try {
    await act(async () => root.render(<RecommendationsPanel applications={[app()]} getToken={async () => "tok"} />));
    await act(async () => { container.querySelector("button").click(); });
    expect(container.querySelector("[role=alert]")).not.toBeNull();
    expect(container.querySelector("button")).not.toBeNull();
  } finally {
    globalThis.fetch = originalFetch;
  }
});
