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
let fetchRequests;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  fetchCalls = [];
  fetchRequests = [];
  globalThis.fetch = async (path, options = {}) => {
    fetchCalls.push(String(path));
    fetchRequests.push({ path: String(path), options });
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

test("requires confirmation to fetch a saved job link and offers Markdown and PDF exports", async () => {
  const version = { id: "version-1", request_id: "request-1", created_at: "2026-12-01T00:00:00Z", sections: {} };
  globalThis.fetch = async (path, options = {}) => {
    fetchCalls.push(String(path));
    fetchRequests.push({ path: String(path), options });
    if (String(path).endsWith("/api/resume/providers")) return Response.json({ job_fetch_enabled: true, providers: [{ id: "mock", model: "mock-v1", available: true, operations: [{ operation: "tailor_resume", enabled: true }] }] });
    if (String(path).endsWith("/api/resume/budget")) return Response.json({ month: "2026-12", limit_units: 1000, spent_units: 0 });
    if (String(path).endsWith("/api/resume/master")) return Response.json({ sections: { summary: "", experience: [], education: [], projects: [], skills: [], certifications: [], other: [] }, updated_at: "2026-12-01T00:00:00Z" });
    if (String(path).includes("/tailoring/requests")) return Response.json({ items: [] });
    if (String(path).includes("/tailoring/versions")) return Response.json({ items: [version] });
    if (String(path) === "/api/resume/jobs/snapshot") return Response.json({ id: "snapshot-1" }, { status: 201 });
    if (String(path) === "/api/resume/tailoring/estimate") return Response.json({ estimate_id: "estimate-1", units: 1, tokens_in: 1, tokens_out: 1, cost_display: "1 provider unit", expires_at: "2026-12-05T00:00:00Z" }, { status: 201 });
    throw new Error(`Unexpected request: ${path}`);
  };

  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={async () => "token"} />));
  const buttons = () => [...container.querySelectorAll("button")];
  const fetchButton = () => buttons().find((button) => button.textContent.includes("Fetch saved job posting"));
  expect(fetchButton()).toBeTruthy();
  expect(fetchButton().disabled).toBe(true);
  expect(buttons().some((button) => button.textContent.includes("Download Markdown"))).toBe(true);
  expect(buttons().some((button) => button.textContent.includes("Download PDF"))).toBe(true);

  const confirmation = container.querySelector("#tailoring-url-confirm");
  await act(async () => confirmation.click());
  expect(fetchButton().disabled).toBe(false);
  await act(async () => fetchButton().click());

  const snapshotRequest = fetchRequests.find((request) => request.path === "/api/resume/jobs/snapshot");
  expect(snapshotRequest).toBeTruthy();
  expect(JSON.parse(snapshotRequest.options.body)).toEqual({
    application_id: "application-1", source: "application_url", confirm: true,
  });
  expect(fetchCalls).toContain("/api/resume/tailoring/estimate");
});

test("shows a local keyword match for pasted job text without any provider call", async () => {
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={async () => "token"} />));
  expect(container.querySelector(".job-match")).toBeNull();
  const textarea = container.querySelector("#tailoring-job-text");
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(browser.HTMLTextAreaElement.prototype, "value").set;
    setter.call(textarea, "Kubernetes Kubernetes Terraform Terraform");
    textarea.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
  const match = container.querySelector(".job-match");
  expect(match).not.toBeNull();
  expect(match.textContent).toContain("0%");
  expect(match.textContent).toContain("Not found: kubernetes, terraform");
  expect(match.textContent).toMatch(/not a hiring prediction/i);
  expect(fetchCalls.some((path) => path.includes("/tailoring/estimate") || path.includes("/tailoring/generate"))).toBe(false);
});

test("evidence-library skills count toward the local keyword match", async () => {
  const base = globalThis.fetch;
  globalThis.fetch = async (path, options = {}) => {
    if (String(path).startsWith("/api/resume/evidence")) {
      return Response.json({ count: 1, items: [{ id: "e1", type: "project", title: "Infra project", description: "", dates: "", skills: ["Terraform"], link: "", created_at: "", updated_at: "" }] });
    }
    return base(path, options);
  };
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={async () => "token"} />));
  const textarea = container.querySelector("#tailoring-job-text");
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(browser.HTMLTextAreaElement.prototype, "value").set;
    setter.call(textarea, "Terraform Terraform Kubernetes Kubernetes");
    textarea.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
  const match = container.querySelector(".job-match");
  expect(match.textContent).toContain("50%");
  expect(match.textContent).toContain("Found: terraform");
  expect(match.textContent).toContain("Not found: kubernetes");
});

function suggestionRequest(decision) {
  return {
    id: "request-1", generated_at: "2026-12-01T00:00:00Z",
    suggestions: [{ id: "s1", request_id: "request-1", decision: decision ? { decision } : undefined,
      suggestion: { type: "rewrite", section: "summary", original: "a", proposed: "b", evidence_refs: [], matched_keywords: [], confidence: "high", reason: "r" } }],
  };
}

async function renderWith(decision, versions = []) {
  const base = globalThis.fetch;
  globalThis.fetch = async (path, options = {}) => {
    if (String(path).includes("/tailoring/requests")) { fetchCalls.push(String(path)); return Response.json({ items: [suggestionRequest(decision)] }); }
    if (String(path).includes("/tailoring/versions")) { fetchCalls.push(String(path)); return Response.json({ items: versions }); }
    if (String(path).includes("/decision")) { fetchCalls.push(String(path)); return Response.json({}); }
    return base(path, options);
  };
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={getToken} />));
}
const getToken = async () => "token";
const saveButton = () => [...container.querySelectorAll("button")].find((button) => button.textContent === "Save tailored version");

test("offers to save a version only when something was accepted and it is not saved yet", async () => {
  await renderWith("accepted");
  expect(saveButton()).toBeTruthy();
});

test("offers no save when every suggestion was rejected", async () => {
  await renderWith("rejected");
  expect(saveButton()).toBeFalsy();
});

test("offers no save when that review was already saved", async () => {
  await renderWith("accepted", [{ id: "v1", request_id: "request-1", created_at: "2026-12-01T00:00:00Z", sections: {} }]);
  expect(saveButton()).toBeFalsy();
});

test("a decision reads back only the review list", async () => {
  await renderWith(undefined);
  fetchCalls.length = 0;
  await act(async () => [...container.querySelectorAll("button")].find((button) => button.textContent === "Reject").click());
  expect(fetchCalls.length).toBe(2);
  expect(fetchCalls[0]).toContain("/decision");
  expect(fetchCalls[1]).toContain("/tailoring/requests");
});

test("ticking consent saves it as enabled even though the token arrives later", async () => {
  const sent = [];
  let enabled = false;
  const base = globalThis.fetch;
  globalThis.fetch = async (path, options = {}) => {
    if (String(path).endsWith("/consent")) { sent.push(JSON.parse(options.body)); enabled = sent.at(-1).enabled; return Response.json({}); }
    if (String(path).endsWith("/api/resume/providers")) return Response.json({ providers: [{ id: "mock", model: "mock-v1", available: true, operations: [{ operation: "tailor_resume", enabled }] }] });
    return base(path, options);
  };
  const slowToken = () => new Promise((resolve) => setTimeout(() => resolve("token"), 5));
  const settle = () => act(() => new Promise((resolve) => setTimeout(resolve, 40)));
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={slowToken} />));
  await settle();
  const box = () => container.querySelector("input[type=checkbox]");
  await act(async () => box().click());
  await settle();
  expect(sent).toEqual([{ enabled: true }]);
  expect(box().checked).toBe(true);
  await act(async () => box().click());
  await settle();
  expect(sent[1]).toEqual({ enabled: false });
});

test("a suggestion names its evidence by title, not by id", async () => {
  const base = globalThis.fetch;
  const request = suggestionRequest();
  request.suggestions[0].suggestion.evidence_refs = ["e1", "unknown-ref"];
  globalThis.fetch = async (path, options = {}) => {
    if (String(path).startsWith("/api/resume/evidence")) return Response.json({ count: 1, items: [{ id: "e1", title: "Infra project", description: "", skills: [] }] });
    if (String(path).includes("/tailoring/requests")) return Response.json({ items: [request] });
    return base(path, options);
  };
  await act(async () => root.render(<TailoringPanel applicationId="application-1" getToken={getToken} />));
  expect(container.textContent).toContain("Evidence: Infra project, unknown-ref");
});
