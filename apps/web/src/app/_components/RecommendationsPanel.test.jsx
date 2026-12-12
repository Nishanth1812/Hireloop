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
