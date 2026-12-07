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
const { EmailIdentityPanel } = await import("./EmailIdentityPanel");
let root, container, ops, changed;
const identity = (overrides = {}) => ({ id: "id-1", email_address: "apply@example.test", label: "Personal", verified: false, created_at: "now", ...overrides });

beforeEach(() => {
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container); changed = [];
  ops = { get: async () => [identity()], add: async () => identity({ id: "id-2", email_address: "new@example.test" }), verify: async () => identity({ verified: true }), resend: async () => identity() };
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); });
async function render() { await act(async () => root.render(<EmailIdentityPanel {...ops} onIdentitiesChange={(items) => changed.push(items)} />)); }

test("lists identities and adds, verifies and resends codes accessibly", async () => {
  await render();
  expect(container.textContent).toContain("Unverified");
  expect(container.querySelector('label[for="email-identity-code-id-1"]')).not.toBeNull();
  const addForm = container.querySelector(".email-identity-add");
  await act(async () => {
    addForm.querySelector("#email-identity-address").value = "new@example.test";
    addForm.querySelector("#email-identity-address").dispatchEvent(new browser.Event("input", { bubbles: true }));
    addForm.querySelector("#email-identity-label").value = "Work";
    addForm.querySelector("#email-identity-label").dispatchEvent(new browser.Event("input", { bubbles: true }));
    addForm.dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true }));
  });
  expect(container.textContent).toContain("new@example.test");
  expect(container.textContent).toContain("Verification email sent");
  const code = container.querySelector("#email-identity-code-id-1");
  await act(async () => {
    code.value = "0123456789abcdef0123456789abcdef";
    code.dispatchEvent(new browser.Event("input", { bubbles: true }));
    container.querySelector(".email-identity-verify").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true }));
  });
  expect(container.textContent).toContain("Verified");
  expect(container.textContent).toContain("Email address verified");
  expect(changed.at(-1).find((item) => item.id === "id-1").verified).toBe(true);
});

test("shows unavailable, expired-code and rate-limit states", async () => {
  ops.get = async () => { throw new Error("Email verification is unavailable right now."); };
  ops.add = async () => { throw new Error("Email verification is unavailable right now."); };
  await render();
  expect(container.textContent).toMatch(/unavailable/i);
  expect(changed.at(-1)).toBeNull();

  await act(async () => root.unmount());
  root = createRoot(container);
  await act(async () => root.render(<EmailIdentityPanel {...ops} get={async () => [identity()]} add={async () => identity()} verify={async () => { throw new Error("That verification code is invalid or expired."); }} resend={async () => { throw new Error("Verification email rate limit reached."); }} onIdentitiesChange={(items) => changed.push(items)} />));
  const code = container.querySelector("#email-identity-code-id-1");
  await act(async () => {
    code.value = "0123456789abcdef0123456789abcdef"; code.dispatchEvent(new browser.Event("input", { bubbles: true }));
    container.querySelector(".email-identity-verify").dispatchEvent(new browser.Event("submit", { bubbles: true, cancelable: true }));
  });
  expect(container.textContent).toMatch(/invalid or expired/i);
  const resend = [...container.querySelectorAll("button")].find((button) => button.textContent === "Resend code");
  await act(async () => resend.click());
  expect(container.textContent).toMatch(/rate limit/i);
});
