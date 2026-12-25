import { afterEach, expect, mock, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

mock.module("next/link", () => ({ default: ({ href, children }) => <a href={href}>{children}</a> }));
mock.module("@clerk/nextjs", () => ({ SignOutButton: ({ children }) => children }));
for (const name of ["ApplicationCaptureForm", "ApplicationFilterBar", "ApplicationList", "NotificationControl", "TodayPanel", "ThemeControl", "EmailIdentityPanel", "ForwardingAliasPanel", "RecommendationsPanel", "AccountDataControls"]) {
  mock.module(`./${name}`, () => ({ [name]: () => null }));
}

const { createRoot } = await import("react-dom/client");
const { ApplicationDashboard } = await import("./ApplicationDashboard");
const container = document.body.appendChild(document.createElement("div"));
const root = createRoot(container);
afterEach(async () => { await act(async () => root.render(null)); });

const application = { id: "a1", company: "Acme", role: "Engineer" };
const task = (id, precision) => ({ id, title: id, category: "", due_precision: precision, due_date: "", due_local: "", time_zone: "" });

async function open(draft) {
  await act(async () => root.render(<ApplicationDashboard
    email="" filters={{ q: "", status: "", channel: "" }} page={1} busyId="" taskBusyId=""
    result={{ items: [application], total: 1, counts: { saved: 1, applied: 0 }, next_cursor: null }}
    taskPage={{ items: [], total: 0, next_cursor: null }}
    taskDraft={{ application, task: draft }} />));
}

test("switching to another task resets the deadline kind to that task's", async () => {
  await open(task("t1", "date"));
  expect(container.querySelector("#task-due-date")).not.toBeNull();
  await open(task("t2", "none"));
  expect(container.querySelector("#task-precision").value).toBe("none");
  expect(container.querySelector("#task-due-date")).toBeNull();
  await open(null);
  expect(container.querySelector("#task-title-input").value).toBe("");
});

test("an exact time starts on the browser's zone and keeps a stored one", async () => {
  await open({ ...task("t3", "instant"), time_zone: "" });
  expect(container.querySelector("#task-time-zone").value).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone);
  await open({ ...task("t4", "instant"), time_zone: "America/Chicago" });
  expect(container.querySelector("#task-time-zone").value).toBe("America/Chicago");
});
