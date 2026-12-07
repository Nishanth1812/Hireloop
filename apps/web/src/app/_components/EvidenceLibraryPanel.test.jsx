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
Object.defineProperty(browser, "confirm", { value: () => true, configurable: true });

const { createRoot } = await import("react-dom/client");
const { EvidenceLibraryPanel } = await import("./EvidenceLibraryPanel");

let root;
let container;
let list;
let create;
let update;
let remove;
let listed;
let created;
let updated;
let removed;

const item = {
  id: "ev-1",
  type: "project",
  title: "Atlas",
  description: "Built a routing service",
  dates: "2025",
  skills: ["Go", "SQL"],
  link: "https://example.test/atlas",
  attachment: { file_name: "notes.txt", size_bytes: 2048, content_type: "text/plain" },
  created_at: "2026-11-01T09:00:00Z",
  updated_at: "2026-11-02T09:00:00Z",
};

function button(label) {
  return [...container.querySelectorAll("button")].find((item) => item.textContent.trim() === label);
}

function labelledButton(label) {
  return [...container.querySelectorAll("button")].find((item) => item.getAttribute("aria-label") === label);
}

async function click(target) {
  await act(async () => target.click());
}

async function setValue(id, value) {
  const field = container.querySelector(`#${id}`);
  expect(field).not.toBeNull();
  const prototype = field.tagName === "TEXTAREA"
    ? browser.HTMLTextAreaElement.prototype
    : browser.HTMLInputElement.prototype;
  await act(async () => {
    Object.getOwnPropertyDescriptor(prototype, "value").set.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function setSelect(id, value) {
  const field = container.querySelector(`#${id}`);
  await act(async () => {
    field.value = value;
    field.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  listed = [];
  created = [];
  updated = [];
  removed = [];
  list = async (limit) => { listed.push(limit); return { items: [item], count: 1 }; };
  create = async (input) => { created.push(input); return { ...item, ...input, id: "ev-2" }; };
  update = async (id, patch) => { updated.push({ id, patch }); return { ...item, ...patch }; };
  remove = async (id) => { removed.push(id); };
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

async function render() {
  await act(async () => {
    root.render(
      <EvidenceLibraryPanel onList={list} onCreate={create} onUpdate={update} onRemove={remove} />,
    );
  });
}

test("the library lists bounded items with honest metadata and an empty state", async () => {
  await render();
  expect(listed).toEqual([50]);
  expect(container.querySelector(".evidence-card").textContent).toContain("Atlas");
  expect(container.textContent).toMatch(/Go, SQL/);
  expect(container.textContent).toMatch(/notes\.txt/);
  expect(container.textContent).toMatch(/No attachment content is implied/i);

  list = async () => ({ items: [], count: 0 });
  await render();
  expect(container.querySelector('.empty-state[role="status"]').textContent).toMatch(/No evidence items yet/i);
});

test("adding rejects an invalid link before a request and sends explicit skills", async () => {
  await render();
  await click(button("Add evidence"));
  await setSelect("evidence-type", "project");
  await setValue("evidence-title", "Atlas II");
  await setValue("evidence-skills", "Go, SQL; Go | Python");
  await setValue("evidence-link", "javascript:alert(1)");
  await click(button("Save evidence"));
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/http/);
  expect(created).toEqual([]);

  await setValue("evidence-link", "https://example.test/atlas-2");
  await click(button("Save evidence"));
  expect(created).toEqual([{
    type: "project",
    title: "Atlas II",
    description: "",
    dates: "",
    skills: ["Go", "SQL", "Python"],
    link: "https://example.test/atlas-2",
  }]);
  expect(listed).toEqual([50, 50]);
});

test("editing sends only changed fields and clearing metadata sends attachment null", async () => {
  await render();
  await click(labelledButton("Edit Atlas"));
  await setValue("edit-ev-1-title", "Atlas renamed");
  await setValue("edit-ev-1-attachment-name", "");
  await setValue("edit-ev-1-attachment-size", "");
  await setValue("edit-ev-1-attachment-type", "");
  await click(button("Save changes"));

  expect(updated).toEqual([{
    id: "ev-1",
    patch: { title: "Atlas renamed", attachment: null },
  }]);
  expect(container.textContent).toMatch(/Evidence item updated/i);
});

test("deleting asks once and reloads the bounded list", async () => {
  await render();
  const del = container.querySelector('button[aria-label="Delete Atlas"]');
  expect(del).not.toBeNull();
  await click(del);
  expect(removed).toEqual(["ev-1"]);
  expect(listed).toEqual([50, 50]);
});

test("a failed list is retried from a named action", async () => {
  let calls = 0;
  list = async (limit) => {
    listed.push(limit);
    calls++;
    if (calls === 1) throw new Error("The API or database is unavailable.");
    return { items: [], count: 0 };
  };
  await render();
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/unavailable/i);
  const retry = button("Try again");
  expect(retry).not.toBeUndefined();
  await click(retry);
  expect(calls).toBe(2);
  expect(container.querySelector('[role="status"]').textContent).toMatch(/No evidence items yet/i);
});

test("a missing item on update is reported as stale rather than a silent save", async () => {
  update = async () => { throw new Error("That evidence item was not found. Reload the library."); };
  await render();
  await click(labelledButton("Edit Atlas"));
  await setValue("edit-ev-1-title", "Changed elsewhere");
  await click(button("Save changes"));
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/not found/i);
  expect(container.textContent).toMatch(/changed or removed elsewhere/i);
  expect(button("Reload library")).not.toBeUndefined();
});
