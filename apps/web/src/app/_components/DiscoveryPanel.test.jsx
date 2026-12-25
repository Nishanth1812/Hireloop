import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.Event = browser.Event;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;
const { createRoot } = await import("react-dom/client");
const { DiscoveryPanel } = await import("./DiscoveryPanel");
const { DiscoveryHTTPError } = await import("@/lib/discovery");

let root, container, calls;

const preferences = (overrides = {}) => ({
  role_keywords: ["Go"], locations: [], remote_policy: "", visa_required: false, salary_min: null,
  hidden_sources: [], stamp: "stamp-1", ...overrides,
});
const listing = (overrides = {}) => ({
  id: "11111111-1111-4111-8111-111111111111", source_id: "fixture", source_name: "Fixture board",
  title: "Backend Engineer", company: "Acme", location: "Remote", remote_policy: "remote", visa_sponsorship: "unspecified",
  fetched_at: new Date().toISOString(), freshness_at: new Date().toISOString(), posted_at: null,
  listing_url: "https://jobs.example.test/42", keywords: ["Go"], duplicate_count: 1,
  attributions: [{ source_id: "fixture", source_name: "Fixture board", fetched_at: new Date().toISOString(), listing_url: "https://jobs.example.test/42" }],
  freshness: "fresh", match_reasons: ["role: Go"], ...overrides,
});
const page = (overrides = {}) => ({
  items: [], sources: [], degraded_sources: [], no_sources_configured: true, preferences: preferences(), ...overrides,
});

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  calls = { load: 0, saved: [], prefs: [], onSaved: 0 };
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); });

function props(overrides = {}) {
  return {
    load: async () => { calls.load += 1; return page(); },
    savePreferences: async (input) => { calls.prefs.push(input); return preferences(); },
    saveListing: async (id) => { calls.saved.push(id); return { application: { id: "app-1", company: "Acme", role: "Backend Engineer", status: "saved" }, attribution: [], already_saved: false }; },
    onSaved: () => { calls.onSaved += 1; },
    ...overrides,
  };
}

async function render(overrides) {
  await act(async () => root.render(<DiscoveryPanel {...props(overrides)} />));
}

function buttonWithText(text) {
  return [...container.querySelectorAll("button")].find((button) => button.textContent.trim() === text);
}

test("says honestly that no sources are configured and offers no apply control", async () => {
  await render();
  expect(container.textContent).toContain("No job sources are configured");
  expect(container.textContent).toContain("Hireloop never applies for you");
  for (const button of container.querySelectorAll("button, a")) {
    expect(button.textContent.trim()).not.toMatch(/^apply/i);
  }
});

test("links each listing to its original posting in a new tab with safe rel", async () => {
  await render({ load: async () => page({ no_sources_configured: false, sources: [{ id: "fixture", name: "Fixture board", health: "healthy" }], items: [listing({
    attributions: [
      { source_id: "fixture", source_name: "Fixture board", fetched_at: new Date().toISOString(), listing_url: "https://jobs.example.test/42" },
      { source_id: "other", source_name: "Other board", fetched_at: new Date().toISOString(), listing_url: "https://other.example.test/42" },
    ],
  })] }) });
  const link = container.querySelector("a.application-link");
  expect(link.getAttribute("href")).toBe("https://jobs.example.test/42");
  expect(link.getAttribute("target")).toBe("_blank");
  expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  expect(container.textContent).toContain("Source: Fixture board");
  expect(container.textContent).toContain("Also on: Other board");
  expect(container.textContent).toContain("Why it matched: role: Go");
});

test("never links a non-HTTPS listing and labels stale listings as possibly expired", async () => {
  await render({ load: async () => page({ no_sources_configured: false, items: [listing({ listing_url: "javascript:alert(1)", freshness: "stale", match_reasons: [] })] }) });
  expect(container.querySelector("a")).toBeNull();
  expect(container.textContent).toContain("Original link unavailable");
  expect(container.textContent).toContain("May be expired");
  expect(container.textContent).toContain("No clear match with your preferences.");
});

test("saving needs an explicit confirmation and then creates one Saved entry", async () => {
  await render({ load: async () => page({ no_sources_configured: false, items: [listing()] }) });
  await act(async () => buttonWithText("Save to tracker").click());
  await act(async () => {});
  expect(calls.saved).toHaveLength(0);
  expect(container.textContent).toContain("Nothing is applied for you");
  await act(async () => buttonWithText("Confirm save").click());
  expect(calls.saved).toEqual(["11111111-1111-4111-8111-111111111111"]);
  expect(calls.onSaved).toBe(1);
  expect(container.textContent).toContain("Saved to your tracker as Saved.");
  expect(buttonWithText("Save to tracker")).toBeUndefined();
});

test("cancelling the confirmation sends nothing", async () => {
  await render({ load: async () => page({ no_sources_configured: false, items: [listing()] }) });
  await act(async () => buttonWithText("Save to tracker").click());
  await act(async () => {});
  await act(async () => buttonWithText("Cancel").click());
  expect(calls.saved).toHaveLength(0);
  expect(buttonWithText("Save to tracker")).not.toBeUndefined();
});

test("a degraded source is named in a banner and its absence does not hide the rest", async () => {
  await render({ load: async () => page({ no_sources_configured: false, sources: [{ id: "fixture", name: "Fixture board", health: "degraded" }], degraded_sources: [{ id: "fixture", name: "Fixture board", health: "degraded" }] }) });
  expect(container.textContent).toContain("Source temporarily unavailable: Fixture board. Your saved roles are unaffected.");
});

test("an unavailable discovery API shows an honest unavailable state", async () => {
  await render({ load: async () => { throw new DiscoveryHTTPError(503, "unavailable"); } });
  expect(container.querySelector('[role="alert"]').textContent).toContain("Job discovery is unavailable right now");
});

test("a stale preference stamp is a conflict with a reload action", async () => {
  await render({
    load: async () => { calls.load += 1; return page({ no_sources_configured: false, sources: [{ id: "fixture", name: "Fixture board", health: "healthy" }] }); },
    savePreferences: async () => { throw new DiscoveryHTTPError(409, "These preferences changed in another window. Reload them, then save again."); },
  });
  const form = container.querySelector("form.discovery-preferences-form");
  await act(async () => form.dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true })));
  expect(container.textContent).toContain("changed in another window");
  const loadsBefore = calls.load;
  await act(async () => buttonWithText("Reload preferences").click());
  expect(calls.load).toBe(loadsBefore + 1);
});

test("invalid preference input is refused before any request", async () => {
  await render({ load: async () => page({ no_sources_configured: false }) });
  const salary = container.querySelector("#discovery-salary");
  await act(async () => {
    Object.getOwnPropertyDescriptor(browser.HTMLInputElement.prototype, "value").set.call(salary, "soon");
    salary.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
  await act(async () => container.querySelector("form.discovery-preferences-form").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true })));
  expect(container.textContent).toContain("Minimum salary must be a whole number");
  expect(calls.prefs).toHaveLength(0);
});

test("an unavailable discovery API says so once", async () => {
  await render({ load: async () => { throw new DiscoveryHTTPError(503, "unavailable"); } });
  expect(container.querySelectorAll('[role="alert"]').length).toBe(1);
});
