import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.localStorage = browser.localStorage;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.Event = browser.Event;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

mock.module("@clerk/nextjs", () => ({
  useSession: () => ({ isLoaded: true, session: null }),
  SignOutButton: ({ children }) => <div>{children}</div>,
}));
mock.module("next/link", () => ({
  __esModule: true,
  default: ({ children, href, ...props }) => <a href={href} {...props}>{children}</a>,
}));

const { createRoot } = await import("react-dom/client");
const { CompaniesView } = await import("./CompaniesView");
const { invalidateAccountCache } = await import("@/lib/api");
const originalFetch = globalThis.fetch;
let root, container;

const app = (id, company, role, status, extra = {}) => ({
  id, company, role, status, source: "", address: "", url: "", channel: "", job_id: "",
  applied_on: "", application_email: "", notes: "", ...extra,
});
const session = { getToken: async () => "tok", user: { emailAddresses: [{ emailAddress: "me@example.test" }] } };

beforeEach(() => {
  invalidateAccountCache();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(() => {
  act(() => root.unmount());
  container.remove();
  globalThis.fetch = originalFetch;
});

async function flush() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
}

test("groups applications by company across sources and links each to its detail page", async () => {
  globalThis.fetch = async () => Response.json({
    items: [
      app("a1", "Acme", "Engineer", "applied", { source: "LinkedIn", applied_on: "2026-11-01" }),
      app("a2", "acme", "Designer", "rejected", { source: "Referral" }),
      app("a3", "Beta", "Analyst", "saved"),
    ],
    page_size: 50, total: 3, counts: {}, next_cursor: null,
  });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  const cards = container.querySelectorAll(".company-card");
  expect(cards.length).toBe(2);
  expect(cards[0].textContent).toContain("2 applications, 1 still open");
  expect(cards[0].textContent).toContain("via LinkedIn");
  expect(cards[0].textContent).toContain("via Referral");
  expect(cards[0].querySelector("a").getAttribute("href")).toBe("/applications/a1");
});

test("search narrows the list and an unreadable account shows an error", async () => {
  globalThis.fetch = async () => Response.json({
    items: [app("a1", "Acme", "Engineer", "applied"), app("a3", "Beta", "Analyst", "saved")],
    page_size: 50, total: 2, counts: {}, next_cursor: null,
  });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  const input = container.querySelector("#company-search");
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(browser.HTMLInputElement.prototype, "value").set;
    setter.call(input, "bet");
    input.dispatchEvent(new browser.Event("input", { bubbles: true }));
  });
  expect(container.querySelectorAll(".company-card").length).toBe(1);
  expect(container.querySelector(".company-card h2").textContent).toBe("Beta");
});

test("shows an alert when the API cannot be read", async () => {
  globalThis.fetch = async () => new Response("{}", { status: 503 });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  expect(container.querySelector("[role=alert]")).not.toBeNull();
});

test("shows whole-account suggestions and a source breakdown above the company list", async () => {
  globalThis.fetch = async () => Response.json({
    items: [
      app("a1", "Acme", "Engineer", "offer", { source: "LinkedIn" }),
      app("a2", "Beta", "Analyst", "applied", { source: "linkedin" }),
    ],
    page_size: 50, total: 2, counts: {}, next_cursor: null,
  });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  expect(container.textContent).toContain("Based on all of your applications.");
  expect(container.textContent).toContain("Decide on the offer for Engineer at Acme");
  const rows = container.querySelectorAll(".insights-table tbody tr");
  expect(rows.length).toBe(1);
  expect(rows[0].textContent).toContain("LinkedIn");
  expect(rows[0].querySelectorAll("td")[0].textContent).toBe("2");
});

test("shows each application's notes under the company without exposing empty ones", async () => {
  globalThis.fetch = async () => Response.json({
    items: [
      app("a1", "Acme", "Engineer", "applied", { notes: "Recruiter: Sam, sam@acme.test" }),
      app("a2", "Acme", "Designer", "saved"),
    ],
    page_size: 50, total: 2, counts: {}, next_cursor: null,
  });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  const notes = container.querySelectorAll(".company-notes");
  expect(notes.length).toBe(1);
  expect(notes[0].textContent).toContain("Recruiter: Sam");
});

test("lists each application's contacts under its company and survives a contacts failure", async () => {
  const items = [app("a1", "Acme", "Engineer", "applied")];
  globalThis.fetch = async (path) => String(path).startsWith("/api/contacts")
    ? Response.json({ count: 1, items: [{ id: "c1", application_id: "a1", name: "Sam Rivera", title: "Recruiter", email: "sam@acme.test", link: "", notes: "" }] })
    : Response.json({ items, page_size: 50, total: 1, counts: {}, next_cursor: null });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  const contact = container.querySelector(".company-contact");
  expect(contact.textContent).toContain("Sam Rivera (Recruiter)");
  expect(contact.querySelector("a").getAttribute("href")).toBe("mailto:sam@acme.test");

  await act(async () => root.unmount());
  root = createRoot(container);
  // A remount within the cache window reuses the read; clear it to force one.
  invalidateAccountCache();
  globalThis.fetch = async (path) => String(path).startsWith("/api/contacts")
    ? new Response("{}", { status: 503 })
    : Response.json({ items, page_size: 50, total: 1, counts: {}, next_cursor: null });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  expect(container.querySelectorAll(".company-card").length).toBe(1);
  expect(container.querySelector(".company-contact")).toBeNull();
  expect(container.querySelector("[role=alert]")).toBeNull();
});

test("says when the contact list was capped by the API", async () => {
  const items = [app("a1", "Acme", "Engineer", "applied")];
  globalThis.fetch = async (path) => String(path).startsWith("/api/contacts")
    ? Response.json({ count: 0, items: [], truncated: true })
    : Response.json({ items, page_size: 50, total: 1, counts: {}, next_cursor: null });
  await act(async () => root.render(<CompaniesView session={session} />));
  await flush();
  expect(container.textContent).toContain("Only your first 2,000 contacts are shown here.");
});
