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
const { IntakePanel } = await import("./IntakePanel");

let root;
let container;
let capture;
let list;

const evidence = {
  id: "ev-1",
  source_type: "paste",
  subject: "Interview",
  from_address: "recruiter@example.test",
  date_header: "Mon, 2 Jan 2026 10:00:00 +0000",
  message_id: "<abc@example.test>",
  excerpt: "Please confirm <img src=x> the interview.",
  content_hash: "a".repeat(64),
  metadata: { source_kind: "email", file_name: "", attachments_ignored: true },
  retention_until: "2026-12-05T09:30:00Z",
  created_at: "2026-11-28T09:30:00Z",
};

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  capture = async () => evidence;
  list = async () => [];
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

async function render() {
  await act(async () => root.render(<IntakePanel onCapture={capture} onList={list} />));
}

async function setText(value) {
  const textarea = container.querySelector("#intake-content");
  await act(async () => {
    Object.getOwnPropertyDescriptor(browser.HTMLTextAreaElement.prototype, "value").set.call(textarea, value);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

test("pasted text is captured with paste source and evidence stays plain text", async () => {
  let payload;
  capture = async (input) => { payload = input; return evidence; };
  await render();
  await setText("Subject: Interview\n\nPlease confirm the interview.");

  await act(async () => {
    [...container.querySelectorAll("button")].find((button) => button.textContent.includes("Capture evidence")).click();
  });

  expect(payload.content).toBe("Subject: Interview\n\nPlease confirm the interview.");
  expect(payload.source_type).toBe("paste");
  expect(payload.file_name).toBeUndefined();
  expect(container.textContent).toMatch(/nothing was applied to your applications/i);
  expect(container.querySelector(".intake-excerpt").textContent).toContain("Please confirm");
  expect(container.querySelector(".intake-excerpt img")).toBeNull();
  expect(container.textContent).toMatch(/attachment parts were skipped/i);
  expect(container.textContent).not.toMatch(/attachments are ignored/i);
});

test("a disallowed file is rejected before any request", async () => {
  let called = false;
  capture = async () => { called = true; return evidence; };
  await render();
  const input = container.querySelector("#intake-file");
  const file = new browser.File(["binary"], "cv.pdf", { type: "application/pdf" });
  await act(async () => {
    Object.defineProperty(input, "files", { value: [file], configurable: true });
    input.dispatchEvent(new Event("change", { bubbles: true }));
  });

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/only \.eml files/i);
  expect(called).toBe(false);
});

test("a failed capture keeps the text so it can be retried", async () => {
  capture = async () => { throw new Error("The API or database is unavailable."); };
  await render();
  await setText("Please confirm the interview.");
  await act(async () => {
    [...container.querySelectorAll("button")].find((button) => button.textContent.includes("Capture evidence")).click();
  });

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/unavailable/i);
  expect(container.querySelector("#intake-content").value).toBe("Please confirm the interview.");
});

test("forwarded evidence is not labelled as pasted text", async () => {
  list = async () => [{ ...evidence, source_type: "forwarded" }];
  await render();
  expect(container.textContent).toContain("Forwarded email");
  expect(container.textContent).not.toContain("Pasted text");
});
