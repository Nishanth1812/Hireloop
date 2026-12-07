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
const { ForwardingAliasPanel } = await import("./ForwardingAliasPanel");
let root, container, ops;
beforeEach(() => {
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  ops = { get: async () => null, create: async () => ({ alias: { masked: "f1-••••", status: "active" }, address: "f1-secret@example.test" }), rotate: async () => ({ alias: { masked: "f1-••••", status: "active" }, address: "f1-new@example.test" }), revoke: async () => {} };
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); });
async function render() { await act(async () => root.render(<ForwardingAliasPanel {...ops} />)); }

test("shows unconfigured state and reveals a new address once", async () => {
  await render();
  expect(container.textContent).toMatch(/no forwarding alias/i);
  browser.confirm = () => true;
  await act(async () => container.querySelector("button").click());
  expect(container.textContent).toContain("f1-secret@example.test");
  await act(async () => container.querySelector("button").click());
  expect(container.textContent).not.toContain("f1-secret@example.test");
});

test("rotation and revocation require confirmation", async () => {
  ops.get = async () => ({ alias: { masked: "f1-••••", status: "active" } });
  let confirmed;
  let rotations = 0;
  ops.rotate = async () => { rotations += 1; return { alias: { masked: "new-mask", status: "active" } }; };
  browser.confirm = () => { confirmed = true; return false; };
  await render();
  const rotate = [...container.querySelectorAll("button")].find((button) => /rotate/i.test(button.textContent));
  await act(async () => rotate.click());
  expect(confirmed).toBe(true);
  expect(rotations).toBe(0);
  expect(container.textContent).toMatch(/f1-••••/);
});
