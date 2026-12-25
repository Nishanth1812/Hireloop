import { afterEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;
const { createRoot } = await import("react-dom/client");
const { TodayPanel } = await import("./TodayPanel");
const container = document.body.appendChild(document.createElement("div"));
const root = createRoot(container);
afterEach(async () => { await act(async () => root.render(null)); });

const task = (id, status) => ({ id, title: id, status, application_id: "a1", category: "", due_precision: "none", due_date: "", due_local: "", due_at: "", time_zone: "", reminder_zone: "" });

test("finished tasks can be reopened and open ones offer no reopen", async () => {
  const reopened = [];
  await act(async () => root.render(<TodayPanel
    tasks={[task("Call back", "open"), task("Send form", "done"), task("Old round", "cancelled")]}
    applications={[]} emailIdentities={null} total={3} page={1} showAll group="" groupCounts={{}} busyId="" reminderStatusAvailable={false}
    onReopen={(item) => reopened.push(item.id)} onExport={() => {}} />));
  const labels = [...container.querySelectorAll("button")].map((button) => button.getAttribute("aria-label")).filter((label) => label?.startsWith("Reopen"));
  expect(labels).toEqual(["Reopen Send form", "Reopen Old round"]);
  await act(async () => container.querySelector('[aria-label="Reopen Send form"]').click());
  expect(reopened).toEqual(["Send form"]);
});
