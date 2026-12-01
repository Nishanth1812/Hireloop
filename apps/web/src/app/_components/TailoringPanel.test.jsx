import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.HTMLInputElement = browser.HTMLInputElement;
globalThis.HTMLTextAreaElement = browser.HTMLTextAreaElement;
globalThis.Event = browser.Event;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;
const { createRoot } = await import("react-dom/client");
const { TailoringPanel } = await import("./TailoringPanel");

let root;
let container;
let fetchCalls;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  fetchCalls = [];
  globalThis.fetch = async (path) => {
    fetchCalls.push(String(path));
    if (String(path).endsWith("/api/resume/providers")) return Response.json({ providers: [{ id: "mock", model: "mock-v1", available: false, operations: [{ operation: "tailor_resume", enabled: false }] }] });
    if (String(path).endsWith("/api/resume/budget")) return Response.json({ month: "2026-12", limit_units: 1000, spent_units: 0 });
    if (String(path).endsWith("/api/resume/master")) return Response.json({ sections: { summary: "", experience: [], education: [], projects: [], skills: [], certifications: [], other: [] }, updated_at: "2026-12-01T00:00:00Z" });
    if (String(path).includes("/tailoring/requests")) return Response.json({ items: [] });
    if (String(path).includes("/tailoring/versions")) return Response.json({ items: [] });
    throw new Error(`Unexpected request: ${path}`);
  };
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

test("shows provider unavailable and prevents estimation and generation", async () => {
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={async () => "token"} />));
  expect(container.textContent).toMatch(/no provider is configured/i);
  expect(container.textContent).toMatch(/no provider calls can be made/i);
  const buttons = [...container.querySelectorAll("button")];
  expect(buttons.find((button) => button.textContent.includes("Get cost estimate")).disabled).toBe(true);
  expect(buttons.find((button) => button.textContent.includes("Generate suggestions")).disabled).toBe(true);
  expect(fetchCalls.some((path) => path.includes("/tailoring/estimate") || path.includes("/tailoring/generate"))).toBe(false);
});
