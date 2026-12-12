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
const { ContactsPanel } = await import("./ContactsPanel");
const originalFetch = globalThis.fetch;
let root, container, calls, store;

const contact = (overrides = {}) => ({
  id: "c1", application_id: "app-1", name: "Sam Rivera", title: "Recruiter", email: "sam@acme.test",
  link: "https://linkedin.com/in/sam", notes: "Met at the fair", created_at: "", updated_at: "", ...overrides,
});
const getToken = async () => "tok";
const flush = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

function type(selector, value) {
  const element = container.querySelector(selector);
  const proto = element.tagName === "TEXTAREA" ? browser.HTMLTextAreaElement.prototype : browser.HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value").set;
  return act(async () => {
    setter.call(element, value);
    element.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  calls = [];
  store = [contact()];
  globalThis.fetch = async (path, options = {}) => {
    const method = options.method ?? "GET";
    calls.push({ path: String(path), method, body: options.body ? JSON.parse(options.body) : null });
    if (method === "GET") return Response.json({ items: store, count: store.length });
    if (method === "POST") { store = [...store, contact({ id: "c2", ...JSON.parse(options.body) })]; return Response.json(store[store.length - 1], { status: 201 }); }
    if (method === "PATCH") { store = store.map((item) => ({ ...item, ...JSON.parse(options.body) })); return Response.json(store[0]); }
    store = []; return new Response(null, { status: 204 });
  };
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  globalThis.fetch = originalFetch;
});

test("lists contacts with a mailto link and a safe external profile link", async () => {
  await act(async () => root.render(<ContactsPanel applicationId="app-1" getToken={getToken} />));
  await flush();
  expect(calls[0].path).toBe("/api/applications/app-1/contacts");
  expect(container.querySelector(".contact-name").textContent).toContain("Sam Rivera — Recruiter");
  expect(container.querySelector('a[href="mailto:sam@acme.test"]')).not.toBeNull();
  const link = container.querySelector('a[target="_blank"]');
  expect(link.getAttribute("rel")).toBe("noopener noreferrer");
});

test("adds a contact and reloads the list", async () => {
  await act(async () => root.render(<ContactsPanel applicationId="app-1" getToken={getToken} />));
  await flush();
  await type("#contact-name", "Priya Shah");
  await type("#contact-notes", "Referred me");
  await act(async () => { container.querySelector("form").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true })); });
  await flush();
  const post = calls.find((call) => call.method === "POST");
  expect(post.path).toBe("/api/applications/app-1/contacts");
  expect(post.body.name).toBe("Priya Shah");
  expect(post.body.notes).toBe("Referred me");
  expect(container.querySelectorAll(".contact").length).toBe(2);
});

test("edits a contact through PATCH and removes one through DELETE", async () => {
  await act(async () => root.render(<ContactsPanel applicationId="app-1" getToken={getToken} />));
  await flush();
  await act(async () => { container.querySelector('button[aria-label="Edit Sam Rivera"]').click(); });
  expect(container.querySelector("#contact-name").value).toBe("Sam Rivera");
  await type("#contact-title", "Hiring manager");
  await act(async () => { container.querySelector("form").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true })); });
  await flush();
  const patch = calls.find((call) => call.method === "PATCH");
  expect(patch.path).toBe("/api/contacts/c1");
  expect(patch.body.title).toBe("Hiring manager");
  await act(async () => { container.querySelector('button[aria-label="Remove Sam Rivera"]').click(); });
  await flush();
  expect(calls.some((call) => call.method === "DELETE" && call.path === "/api/contacts/c1")).toBe(true);
  expect(container.textContent).toContain("No contacts yet.");
});

test("shows an alert when contacts cannot be loaded", async () => {
  globalThis.fetch = async () => new Response("{}", { status: 503 });
  await act(async () => root.render(<ContactsPanel applicationId="app-1" getToken={getToken} />));
  await flush();
  expect(container.querySelector("[role=alert]").textContent).toMatch(/unavailable/i);
});
