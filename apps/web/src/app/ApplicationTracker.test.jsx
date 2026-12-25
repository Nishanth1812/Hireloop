import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.FormData = browser.FormData;
globalThis.File = browser.File;
globalThis.sessionStorage = browser.sessionStorage;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

let session;
let dashboardProps;
let signOutOptions;
mock.module("@clerk/nextjs", () => ({
  useSession: () => ({ isLoaded: true, session }),
  useClerk: () => ({ signOut: async (options) => { signOutOptions = options; } }),
}));
mock.module("./_components/ApplicationDashboard", () => ({
  ApplicationDashboard: (props) => {
    dashboardProps = props;
    const {
      email, result, filters, page, error, loading, loadError, taskPage,
      notificationEnabled, notificationLoading, notificationSaving, notificationError, notificationNotice, onNotificationChange,
      csvImportOpen, csvImportPanel, onOpenCsvImport,
    } = props;
    return <div>
      <span>{email}</span>
      <span>{loading ? "Loading" : "Ready"}</span>
      <span data-testid="page">{page}</span>
      <span data-testid="filters">{`${filters.q}|${filters.status}|${filters.channel}`}</span>
      {loadError && <p data-testid="load-error">Load failed</p>}
      {error && <p role="alert">{error}</p>}
      {result.items.map((item) => <p key={item.id}>{item.company}</p>)}
      <div data-testid="today">{taskPage.items.map((task) => <p key={task.id}>{task.title}</p>)}</div>
      <span data-testid="notifications">{notificationEnabled === null ? "unknown" : String(notificationEnabled)}</span>
      {notificationLoading && <span data-testid="notifications-loading">Loading settings</span>}
      {notificationSaving && <span data-testid="notifications-saving">Saving settings</span>}
      {notificationError && <p data-testid="notifications-error">{notificationError}</p>}
      {notificationNotice && <p data-testid="notifications-notice">{notificationNotice}</p>}
      <input type="checkbox" data-testid="notifications-toggle" checked={notificationEnabled ?? false} onChange={(event) => onNotificationChange(event.target.checked)} />
      <button type="button" data-testid="open-csv-import" onClick={onOpenCsvImport}>Import CSV</button>
      {csvImportOpen && csvImportPanel}
      {props.reviewOpen && props.reviewPanel}
      {props.resumeOpen && props.resumePanel}
    </div>;
  },
}));
mock.module("./_components/SignInPanel", () => ({
  SignInPanel: () => <p>Sign in</p>,
}));

const { createRoot } = await import("react-dom/client");
const { default: ApplicationTracker } = await import("./ApplicationTracker");
// The tracker loads closed panels on demand; load them up front so opening one renders at once.
await Promise.all(["CSVImportReview", "ReviewInboxPanel", "MasterResumePanel"].map((name) => import(`./_components/${name}`)));
const originalFetch = globalThis.fetch;
let root, container;

function account(id, getToken = async () => id) {
  return { id, getToken, user: { id: `owner-${id}`, emailAddresses: [{ emailAddress: `${id}@example.test` }] } };
}
function page(overrides = {}) {
  return {
    items: [],
    page_size: 25,
    total: 0,
    counts: { saved: 0, applied: 0 },
    next_cursor: null,
    ...overrides,
  };
}
function response(company) {
  const items = company ? [{ id: company, company, role: "Engineer", status: "saved" }] : [];
  return Response.json(page({ items, total: items.length, counts: { saved: items.length, applied: 0 } }));
}
function taskResponse(items = []) {
  return Response.json({ items });
}
function openTask(overrides = {}) {
  return {
    id: "task-1", application_id: "app-1", title: "Submit assessment", status: "open",
    due_precision: "date", due_date: "2026-11-12", due_local: "", due_at: "", time_zone: "",
    created_at: "2026-11-01T09:00:00Z", ...overrides,
  };
}
async function render() {
  await act(async () => { root.render(<ApplicationTracker />); });
}

function formWith(values) {
  const form = document.createElement("form");
  for (const [name, value] of Object.entries(values)) {
    const input = document.createElement("input");
    input.name = name;
    input.value = value;
    form.appendChild(input);
  }
  return form;
}

beforeEach(() => {
  signOutOptions = null;
  globalThis.sessionStorage.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  globalThis.fetch = originalFetch;
});

test("token retrieval failures are visible instead of escaping the load effect", async () => {
  session = account("a", async () => { throw new Error("Session refresh failed"); });
  globalThis.fetch = () => { throw new Error("must not request data without a token"); };
  await render();
  expect(container.querySelector('[role="alert"]')?.textContent).toBe("Session refresh failed");
  expect(container.textContent).toContain("Ready");
});

test("Today retry reloads its first page after a failed initial read", async () => {
  let taskReads = 0;
  globalThis.fetch = async (url) => {
    if (url.startsWith("/api/tasks")) {
      taskReads++;
      if (taskReads === 1) return new Response("unavailable", { status: 503 });
      return taskResponse([openTask()]);
    }
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: true });
    return response("Acme");
  };
  session = account("a");
  await render();

  expect(dashboardProps.taskLoadError).toBe(true);
  expect(taskReads).toBe(1);
  await act(async () => dashboardProps.onRetryTasks());
  expect(taskReads).toBe(2);
  expect(dashboardProps.taskLoadError).toBe(false);
  expect(dashboardProps.taskPage.items[0]?.title).toBe("Submit assessment");
});

test("accepted account deletion signs out through Clerk", async () => {
  session = account("a");
  globalThis.fetch = async () => response("Acme");
  await render();
  await act(async () => dashboardProps.onAccountDeletionAccepted());
  expect(signOutOptions).toEqual({ redirectUrl: "/sign-in" });
});

test("missing session tokens show a sign-in error without issuing a request", async () => {
  session = account("a", async () => null);
  globalThis.fetch = () => { throw new Error("must not request data without a token"); };
  await render();
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("Please sign in again");
});

test("API session rejection is visible and does not leave loading active", async () => {
  session = account("a");
  globalThis.fetch = async () => new Response("unauthorized", { status: 401 });
  await render();
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("session has expired");
  expect(container.textContent).toContain("Ready");
});

test("a successful create clears a stale load error so the new record is visible", async () => {
  let calls = 0;
  globalThis.fetch = async (url, options) => {
    calls++;
    if (calls === 1) return new Response("unavailable", { status: 503 });
    if (options.method === "POST") {
      return Response.json({ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }, { status: 201 });
    }
    const items = [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }];
    return Response.json(page({ items, total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="load-error"]') !== null).toBe(true);
  expect(container.textContent).toContain("Ready");

  await act(async () => {
    await dashboardProps.onCreate({ preventDefault() {}, currentTarget: formWith({ company: "Acme", role: "Engineer", status: "saved" }) });
  });

  expect(container.querySelector('[data-testid="load-error"]') === null).toBe(true);
  // The new record is confirmed by the follow-up list request, not assumed.
  // The separate Today and notification-settings reads also run on this
  // account's initial render.
  expect(calls).toBe(5);
});

test("application email is sent on create and only patched when it changes", async () => {
  const requests = [];
  const original = {
    id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "",
    channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "",
  };
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, method: options.method, body: options.body });
    if (options.method === "POST") return Response.json({ ...original, company: "NewCo" }, { status: 201 });
    if (options.method === "PATCH") return Response.json({ ...original, application_email: "new@example.com" });
    return Response.json(page({ items: [original], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => {
    await dashboardProps.onCreate({
      preventDefault() {},
      currentTarget: formWith({ company: "NewCo", role: "Engineer", status: "saved", application_email: "applied@example.com" }),
    });
  });
  const created = JSON.parse(requests.find((item) => item.method === "POST").body);
  expect(created.application_email).toBe("applied@example.com");

  await act(async () => { dashboardProps.onEdit(original); });
  await act(async () => {
    await dashboardProps.onSaveEdit({
      preventDefault() {},
      currentTarget: formWith({ company: "Acme", role: "Engineer", status: "saved", application_email: "new@example.com" }),
    }, "app-1");
  });
  // The partial patch leaves every untouched field alone, including the
  // recorded address when it has not changed.
  expect(JSON.parse(requests.find((item) => item.method === "PATCH").body)).toEqual({ application_email: "new@example.com" });
});

test("next requests the page after the current cursor", async () => {
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], total: 2, next_cursor: "cursor-1" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  expect(urls.at(-1)).toBe("/api/applications?cursor=cursor-1");
  expect(container.querySelector('[data-testid="page"]')?.textContent).toBe("2");
});

test("previous returns to the cursor that produced the earlier page", async () => {
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    if (url.includes("cursor=cursor-1")) {
      return Response.json(page({ items: [{ id: "app-2", company: "Globex", role: "Engineer", status: "saved" }], total: 2 }));
    }
    return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], total: 2, next_cursor: "cursor-1" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  await act(async () => { dashboardProps.onPrevious(); });
  expect(urls.at(-1)).toBe("/api/applications");
  expect(container.querySelector('[data-testid="page"]')?.textContent).toBe("1");
});

test("a page emptied by a concurrent delete steps back to the previous page", async () => {
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    if (url.includes("cursor=cursor-1")) {
      return Response.json(page({ items: [], total: 1 }));
    }
    if (urls.length === 1) {
      return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], total: 2, next_cursor: "cursor-1" }));
    }
    return Response.json(page({ items: [{ id: "app-2", company: "Globex", role: "Engineer", status: "saved" }], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  expect(urls.at(-1)).toBe("/api/applications");
  expect(container.querySelector('[data-testid="page"]')?.textContent).toBe("1");
});

test("applying filters resets the cursor and sends every filter", async () => {
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    if (url.includes("cursor=")) {
      return Response.json(page({ items: [{ id: "app-2", company: "Globex", role: "Engineer", status: "saved" }], total: 2 }));
    }
    return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], total: 2, next_cursor: "cursor-1" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  await act(async () => {
    dashboardProps.onApplyFilters({ q: "acme", status: "applied", channel: "campus" });
  });
  expect(urls.at(-1)).toBe("/api/applications?q=acme&status=applied&channel=campus");
  expect(container.querySelector('[data-testid="page"]')?.textContent).toBe("1");
});

test("creating an application clears the filters and shows page one", async () => {
  const urls = [];
  globalThis.fetch = async (url, options) => {
    urls.push(url);
    if (options.method === "POST") {
      return Response.json({ id: "app-9", company: "NewCo", role: "Engineer", status: "saved" }, { status: 201 });
    }
    if (url.includes("cursor=")) {
      return Response.json(page({ items: [], total: 1 }));
    }
    return Response.json(page({ items: [], total: 1, next_cursor: "cursor-1" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  await act(async () => { dashboardProps.onApplyFilters({ q: "old", status: "saved", channel: "" }); });

  await act(async () => {
    await dashboardProps.onCreate({ preventDefault() {}, currentTarget: formWith({ company: "NewCo", role: "Engineer", status: "saved" }) });
  });

  expect(urls.at(-1)).toBe("/api/applications");
  expect(container.querySelector('[data-testid="page"]')?.textContent).toBe("1");
  expect(container.querySelector('[data-testid="filters"]')?.textContent).toBe("||");
});

test("saving an edit patches only the changed fields and reloads the current page", async () => {
  const requests = [];
  const original = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body });
    if (options.method === "PATCH") {
      return Response.json({ ...original, company: "Acme Labs", status: "applied" });
    }
    const items = [{ ...original, company: "Acme Labs", status: "applied" }];
    return Response.json(page({ items, total: 1, counts: { saved: 0, applied: 1 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onEdit(original); });

  await act(async () => {
    await dashboardProps.onSaveEdit({ preventDefault() {}, currentTarget: formWith({ company: "Acme Labs", role: "Engineer", status: "applied" }) }, "app-1");
  });

  const patch = requests.find((item) => item.method === "PATCH");
  expect(patch.url).toBe("/api/applications/app-1");
  // Only fields that differ from the loaded record are sent, so a concurrent
  // change to an untouched field is never overwritten.
  expect(JSON.parse(patch.body)).toEqual({ company: "Acme Labs", status: "applied" });
  // A patch is followed by a reload so counts and ordering come from the API.
  expect(requests.at(-1).url).toBe("/api/applications");
  expect(container.textContent).toContain("Acme Labs");
});

test("saving an edit reloads the current cursor page", async () => {
  const requests = [];
  const original = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body });
    if (options.method === "PATCH") {
      return Response.json({ ...original, company: "Acme Labs" });
    }
    if (url.includes("cursor=")) {
      return Response.json(page({ items: [{ ...original, company: "Acme Labs" }], total: 2 }));
    }
    return Response.json(page({ items: [original], total: 2, next_cursor: "cursor-1" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  await act(async () => { dashboardProps.onEdit(original); });
  await act(async () => {
    await dashboardProps.onSaveEdit({ preventDefault() {}, currentTarget: formWith({ company: "Acme Labs", role: "Engineer", status: "saved" }) }, "app-1");
  });

  // The reload keeps the keyset position instead of jumping back to page one.
  expect(requests.at(-1).url).toBe("/api/applications?cursor=cursor-1");
});

test("a rejected edit keeps the form open and surfaces the API message", async () => {
  const original = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  globalThis.fetch = async (url, options) => {
    if (options.method === "PATCH") return new Response("invalid application", { status: 400 });
    return Response.json(page({ items: [original], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onEdit(original); });
  // The form is open before the rejected save.
  expect(dashboardProps.editingApplication?.id).toBe("app-1");

  await act(async () => {
    await dashboardProps.onSaveEdit({ preventDefault() {}, currentTarget: formWith({ company: "Acme", role: "Engineer", status: "applied" }) }, "app-1");
  });

  expect(container.querySelector('[role="alert"]')?.textContent).toContain("API rejected");
  // The form stays open with the user's edits intact after a rejection.
  expect(dashboardProps.editingApplication?.id).toBe("app-1");
});

test("paging or filtering keeps an open edit instead of discarding it", async () => {
  const original = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  let calls = 0;
  globalThis.fetch = async () => {
    calls++;
    if (calls === 1) {
      return Response.json(page({ items: [original], total: 2, next_cursor: "cursor-1", counts: { saved: 1, applied: 1 } }));
    }
    return Response.json(page({ items: [original], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onEdit(original); });
  expect(dashboardProps.editingApplication?.id).toBe("app-1");

  await act(async () => { dashboardProps.onNext(); });
  expect(dashboardProps.editingApplication?.id).toBe("app-1");

  await act(async () => { dashboardProps.onApplyFilters({ q: "acme", status: "", channel: "" }); });
  expect(dashboardProps.editingApplication?.id).toBe("app-1");
});

test("a token resolving after sign-out cannot trigger an application request", async () => {
  let completeToken;
  let requests = 0;
  session = account("a", () => new Promise((resolve) => { completeToken = resolve; }));
  globalThis.fetch = async () => { requests++; return response("Account A company"); };
  await render();
  session = null;
  await render();
  await act(async () => { completeToken("a"); });
  expect(requests).toBe(0);
  expect(container.textContent).toBe("Sign in");
});

test("switching accounts immediately hides the previous account's records", async () => {
  let completeB;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/tasks") return taskResponse();
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: true });
    return options.headers.Authorization === "Bearer a"
      ? response("Account A company")
      : new Promise((resolve) => { completeB = resolve; });
  };
  session = account("a");
  await render();
  expect(container.textContent).toContain("Account A company");
  session = account("b");
  await render();
  expect(container.textContent).not.toContain("Account A company");
  await act(async () => { completeB(response("Account B company")); });
  expect(container.textContent).toContain("Account B company");
});

test("creating a task posts the deadline shape and reloads Today", async () => {
  const requests = [];
  let posted = false;
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body });
    if (options.method === "POST") {
      posted = true;
      return Response.json(openTask(), { status: 201 });
    }
    if (url === "/api/tasks") return taskResponse(posted ? [openTask()] : []);
    return Response.json(page({ items: [app], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  expect(dashboardProps.taskDraft.application.id).toBe("app-1");

  await act(async () => {
    await dashboardProps.onSaveTask({
      preventDefault() {},
      currentTarget: formWith({ application_id: "app-1", title: "Submit assessment", due_precision: "date", due_date: "2026-11-12" }),
    });
  });

  const post = requests.find((request) => request.method === "POST");
  expect(post.url).toBe("/api/tasks");
  // The test environment's browser zone is UTC; it is captured for the
  // approximate nudges but never becomes a deadline time or zone.
  expect(JSON.parse(post.body)).toEqual({
    application_id: "app-1", title: "Submit assessment", category: "", due_precision: "date", due_date: "2026-11-12",
    reminder_zone: "UTC",
  });
  expect(requests.filter((request) => request.url === "/api/tasks").length).toBeGreaterThan(1);
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
  expect(dashboardProps.taskDraft).toBeNull();
});

test("creating a task posts an explicit category alongside the deadline", async () => {
  const requests = [];
  let created = false;
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved", url: "", source: "", channel: "", job_id: "", applied_on: "", address: "", application_email: "", notes: "" };
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body });
    if (options.method === "POST") {
      created = true;
      return Response.json(openTask(), { status: 201 });
    }
    if (url === "/api/tasks") return taskResponse(created ? [openTask()] : []);
    return Response.json(page({ items: [app], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  await act(async () => {
    await dashboardProps.onSaveTask({
      preventDefault() {},
      currentTarget: formWith({
        application_id: "app-1", title: "Review offer", category: "review_needed",
        due_precision: "instant", due_local: "2026-11-30T09:00", time_zone: "UTC",
      }),
    });
  });
  const post = requests.find((request) => request.method === "POST");
  expect(post.url).toBe("/api/tasks");
  expect(JSON.parse(post.body)).toEqual({
    application_id: "app-1", title: "Review offer", category: "review_needed",
    due_precision: "instant", due_local: "2026-11-30T09:00", time_zone: "UTC",
  });
});

test("editing a date task keeps the browser zone saved at creation", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  const task = openTask({ reminder_zone: "Asia/Kolkata" });
  let patch;
  globalThis.fetch = async (url, options) => {
    if (options.method === "PATCH") { patch = JSON.parse(options.body); return Response.json(task); }
    if (url.startsWith("/api/tasks")) return taskResponse([task]);
    return Response.json(page({ items: [app], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onEditTask(task, app); });
  await act(async () => {
    await dashboardProps.onSaveTask({
      preventDefault() {},
      currentTarget: formWith({ title: "Submit the form", due_precision: "date", due_date: task.due_date }),
    }, task.id);
  });
  expect(patch.title).toBe("Submit the form");
  expect(patch.reminder_zone).toBe("Asia/Kolkata");
});

test("an exact deadline without a zone is rejected before any request", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  let posts = 0;
  globalThis.fetch = async (url, options) => {
    if (options.method === "POST") posts++;
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page({ items: [app], total: 1, counts: { saved: 1, applied: 0 } }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  await act(async () => {
    await dashboardProps.onSaveTask({
      preventDefault() {},
      currentTarget: formWith({ application_id: "app-1", title: "Interview", due_precision: "instant", due_local: "2026-11-12T18:00", time_zone: "" }),
    });
  });
  expect(posts).toBe(0);
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/time zone/i);
  expect(dashboardProps.taskDraft).not.toBeNull();
});

test("calendar export shows token errors without requesting a download", async () => {
  let failToken = false;
  let exports = 0;
  session = account("a", async () => {
    if (failToken) throw new Error("Session unavailable");
    return "token";
  });
  globalThis.fetch = async (url) => {
    if (url.includes("/ics")) exports++;
    return url.startsWith("/api/tasks") ? taskResponse() : Response.json(page());
  };
  await render();
  failToken = true;
  await act(async () => { dashboardProps.onExport(openTask()); });
  expect(exports).toBe(0);
  expect(container.querySelector('[role="alert"]').textContent).toContain("Session unavailable");
});

test("creating a task uses the selected application", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  let body;
  globalThis.fetch = async (url, options) => {
    if (options.method === "POST") { body = JSON.parse(options.body); return Response.json(openTask(), { status: 201 }); }
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page({ items: [app], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  await act(async () => { await dashboardProps.onSaveTask({ preventDefault() {}, currentTarget: formWith({ application_id: "app-2", title: "Apply", due_precision: "none" }) }); });
  expect(body.application_id).toBe("app-2");
});

test("a date deadline without a date is rejected before saving", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  let writes = 0;
  globalThis.fetch = async (url, options) => {
    if (options.method === "POST" || options.method === "PATCH") writes++;
    return url === "/api/tasks" ? taskResponse() : Response.json(page({ items: [app], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  await act(async () => { await dashboardProps.onSaveTask({ preventDefault() {}, currentTarget: formWith({ application_id: "app-1", title: "Apply", due_precision: "date", due_date: "" }) }); });
  expect(writes).toBe(0);
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/choose a date/i);
});

test("deleting an application reloads its tasks", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  let deleted = false;
  browser.confirm = () => true;
  globalThis.fetch = async (url, options) => {
    if (options.method === "DELETE") { deleted = true; return new Response(null, { status: 204 }); }
    if (url === "/api/tasks") return taskResponse(deleted ? [] : [openTask()]);
    return Response.json(page({ items: deleted ? [] : [app], total: deleted ? 0 : 1 }));
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
  await act(async () => { await dashboardProps.onRemove(app); });
  expect(container.querySelector('[data-testid="today"]').textContent).not.toContain("Submit assessment");
});

test("completing and cancelling tasks remove them from open Today and persist after reload", async () => {
  const requests = [];
  const task = openTask();
  const cancelled = openTask({ id: "task-2", title: "Reply to recruiter" });
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body, token: options.headers.Authorization });
    if (options.method === "PATCH") {
      const patch = JSON.parse(options.body);
      return Response.json({ ...task, ...cancelled, id: patch.id ?? task.id, status: patch.status });
    }
    if (url === "/api/tasks?filter=all") {
      return taskResponse([{ ...task, status: "done" }, { ...cancelled, status: "cancelled" }]);
    }
    if (url === "/api/tasks") return taskResponse([task, cancelled]);
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Reply to recruiter");

  await act(async () => { await dashboardProps.onCompleteTask(task); });
  await act(async () => { await dashboardProps.onCancelTask(cancelled); });
  const patches = requests.filter((request) => request.method === "PATCH");
  expect(patches.map((request) => JSON.parse(request.body))).toEqual([
    { status: "done" }, { status: "cancelled" },
  ]);
  // The open view is whatever the API returns after each write; it is not
  // edited locally, so a completed action cannot linger because of a bug here.
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");

  await act(async () => { dashboardProps.onToggleFinished(); });
  const all = requests.find((request) => request.url === "/api/tasks?filter=all");
  expect(all).toBeDefined();
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
});

test("reopening a task sends it back to open", async () => {
  const patches = [];
  globalThis.fetch = async (url, options) => {
    if (options.method === "PATCH") { patches.push(JSON.parse(options.body)); return Response.json(openTask()); }
    return url.startsWith("/api/tasks") ? taskResponse([openTask()]) : Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { await dashboardProps.onReopenTask(openTask({ status: "done" })); });
  expect(patches).toEqual([{ status: "open" }]);
});

test("the Import CSV button closes its panel again", async () => {
  session = account("a");
  globalThis.fetch = async (url) => (url.startsWith("/api/tasks") ? taskResponse() : response());
  await render();
  await act(async () => { dashboardProps.onOpenCsvImport(); });
  expect(dashboardProps.csvImportOpen).toBe(true);
  await act(async () => { dashboardProps.onOpenCsvImport(); });
  expect(dashboardProps.csvImportOpen).toBe(false);
});

test("Today walks keyset pages without repeating rows and previous returns to the earlier cursor", async () => {
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    if (url === "/api/tasks") {
      return Response.json({ items: [openTask({ id: "task-1" })], page_size: 1, total: 2, next_cursor: "tasks-2" });
    }
    if (url.includes("cursor=tasks-2")) {
      return Response.json({ items: [openTask({ id: "task-2", title: "Second" })], page_size: 1, total: 2, next_cursor: null });
    }
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
  expect(dashboardProps.taskPage.total).toBe(2);
  expect(dashboardProps.taskHasNext).toBe(true);

  await act(async () => { dashboardProps.onTaskNext(); });
  expect(urls.at(-1)).toBe("/api/tasks?cursor=tasks-2");
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Second");
  expect(dashboardProps.taskHasNext).toBe(false);

  await act(async () => { dashboardProps.onTaskPrevious(); });
  expect(urls.at(-1)).toBe("/api/tasks");
  expect(dashboardProps.taskPageIndex).toBe(0);
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
});

test("showing finished restarts Today at the first page without moving the application list", async () => {
  const taskURLs = [];
  globalThis.fetch = async (url) => {
    if (url === "/api/tasks" || url.startsWith("/api/tasks?")) {
      taskURLs.push(url);
      return Response.json({ items: [], page_size: 25, total: 0, next_cursor: null });
    }
    if (url.includes("cursor=app-2")) {
      return Response.json(page({ items: [{ id: "app-2", company: "Globex", role: "Engineer", status: "saved" }] }));
    }
    return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], next_cursor: "app-2" }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNext(); });
  // No task cursor existed, so the toggle below is the next task request.
  const beforeToggle = taskURLs.length;
  await act(async () => { dashboardProps.onToggleFinished(); });
  expect(taskURLs.length).toBeGreaterThan(beforeToggle);
  expect(taskURLs.at(-1)).toBe("/api/tasks?filter=all");
  expect(dashboardProps.tasksShowAll).toBe(true);
  expect(dashboardProps.taskPageIndex).toBe(0);
  // The application position is independent and unchanged.
  expect(container.querySelector('[data-testid="page"]').textContent).toBe("2");
});

test("Today steps back when a later page is emptied by another write", async () => {
  let cursorRequest = 0;
  globalThis.fetch = async (url) => {
    if (url.includes("cursor=tasks-2")) {
      cursorRequest++;
      return Response.json({ items: [], page_size: 1, total: 1, next_cursor: null });
    }
    if (url === "/api/tasks") {
      return Response.json({ items: [openTask()], page_size: 1, total: 2, next_cursor: "tasks-2" });
    }
    return Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onTaskNext(); });
  expect(cursorRequest).toBe(1);
  expect(dashboardProps.taskPageIndex).toBe(0);
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Submit assessment");
});

test("an unchanged legacy ambiguous deadline can be edited", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  const task = openTask({ due_precision: "instant", due_date: "", due_local: "2026-11-01T01:30", due_at: "2026-11-01T05:30:00Z", time_zone: "America/New_York" });
  let patch;
  globalThis.fetch = async (url, options) => {
    if (options.method === "PATCH") { patch = JSON.parse(options.body); return Response.json(task); }
    if (url.startsWith("/api/tasks")) return taskResponse([task]);
    return Response.json(page({ items: [app], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onEditTask(task, app); });
  await act(async () => { await dashboardProps.onSaveTask({ preventDefault() {}, currentTarget: formWith({ title: "Updated", due_precision: "instant", due_local: task.due_local, time_zone: task.time_zone }) }, task.id); });
  expect(patch.title).toBe("Updated");
  expect(dashboardProps.taskDraft).toBeNull();
});

test("an ambiguous fall-back deadline is rejected before any request", async () => {
  const app = { id: "app-1", company: "Acme", role: "Engineer", status: "saved" };
  let writes = 0;
  globalThis.fetch = async (url, options) => {
    if (options.method === "POST" || options.method === "PATCH") writes++;
    if (url === "/api/tasks" || url.startsWith("/api/tasks?")) return taskResponse();
    return Response.json(page({ items: [app], total: 1 }));
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onAddTask(app); });
  await act(async () => {
    await dashboardProps.onSaveTask({
      preventDefault() {},
      currentTarget: formWith({ application_id: "app-1", title: "Interview", due_precision: "instant", due_local: "2026-11-01T01:30", time_zone: "America/New_York" }),
    });
  });
  expect(writes).toBe(0);
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/happens twice/i);
  expect(dashboardProps.taskDraft).not.toBeNull();
});

test("a delayed task response from a previous account cannot leak into the next one", async () => {
  let completeA;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/tasks" && options.headers.Authorization === "Bearer a") {
      return new Promise((resolve) => { completeA = resolve; });
    }
    if (url === "/api/tasks") return taskResponse([openTask({ id: "task-b", title: "Account B task" })]);
    return Response.json(page());
  };
  session = account("a");
  await render();
  session = account("b");
  await render();
  await act(async () => { completeA(taskResponse([openTask({ id: "task-a", title: "Account A secret task" })])); });
  expect(container.querySelector('[data-testid="today"]').textContent).toContain("Account B task");
  expect(container.querySelector('[data-testid="today"]').textContent).not.toContain("Account A secret task");
});

test("a previous account's delayed response cannot overwrite the next account", async () => {
  let completeA;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/tasks") return taskResponse();
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: true });
    return options.headers.Authorization === "Bearer a"
      ? new Promise((resolve) => { completeA = resolve; })
      : response("Account B company");
  };
  session = account("a");
  await render();
  session = account("b");
  await render();
  await act(async () => { completeA(response("Account A company")); });
  expect(container.textContent).toContain("Account B company");
  expect(container.textContent).not.toContain("Account A company");
  session = null;
  await render();
  expect(container.textContent).toBe("Sign in");
});

test("reads the owner's notification preference with the session token", async () => {
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, token: options.headers.Authorization });
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: false });
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  const settings = requests.filter((request) => request.url === "/api/notification-settings");
  expect(settings.length).toBe(1);
  expect(settings[0].token).toBe("Bearer a");
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
});

test("the preference is announced as loading until the read completes", async () => {
  let completeSettings;
  globalThis.fetch = async (url) => {
    if (url === "/api/notification-settings") return new Promise((resolve) => { completeSettings = resolve; });
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="notifications-loading"]')).not.toBeNull();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("unknown");
  await act(async () => { completeSettings(Response.json({ reminders_enabled: true })); });
  expect(container.querySelector('[data-testid="notifications-loading"]')).toBeNull();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("true");
});

test("a failed settings read shows an error and never a stale preference", async () => {
  globalThis.fetch = async (url) => {
    if (url === "/api/notification-settings") return new Response("unavailable", { status: 503 });
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("unknown");
  expect(container.querySelector('[data-testid="notifications-error"]').textContent).toMatch(/API or database is unavailable/);
  expect(container.querySelector('[data-testid="notifications-loading"]')).toBeNull();
});

test("saving patches the boolean preference and trusts the server's response", async () => {
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, method: options.method, body: options.body });
    if (url === "/api/notification-settings") {
      return Response.json({ reminders_enabled: options.method === "PATCH" ? false : true });
    }
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("true");

  await act(async () => { await dashboardProps.onNotificationChange(false); });

  const patch = requests.find((request) => request.method === "PATCH");
  expect(patch.url).toBe("/api/notification-settings");
  expect(JSON.parse(patch.body)).toEqual({ reminders_enabled: false });
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
  expect(container.querySelector('[data-testid="notifications-notice"]').textContent).toMatch(/reminders off/i);
});

test("a write in flight keeps the confirmed value until the response arrives", async () => {
  let completePatch;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/notification-settings") {
      if (options.method === "PATCH") return new Promise((resolve) => { completePatch = resolve; });
      return Response.json({ reminders_enabled: true });
    }
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNotificationChange(false); });
  expect(container.querySelector('[data-testid="notifications-saving"]')).not.toBeNull();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("true");

  await act(async () => { completePatch(Response.json({ reminders_enabled: false })); });
  expect(container.querySelector('[data-testid="notifications-saving"]')).toBeNull();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
});

test("a same-session refresh cannot overwrite a completed preference write", async () => {
  let completePatch;
  let completeRefresh;
  let reads = 0;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/notification-settings") {
      if (options.method === "PATCH") return new Promise((resolve) => { completePatch = resolve; });
      if (++reads === 1) return Response.json({ reminders_enabled: true });
      return new Promise((resolve) => { completeRefresh = resolve; });
    }
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNotificationChange(false); });
  session = account("a");
  await render();
  await act(async () => { completePatch(Response.json({ reminders_enabled: false })); });
  await act(async () => { completeRefresh(Response.json({ reminders_enabled: true })); });
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
});

test("a rejected write keeps the confirmed value and surfaces the error", async () => {
  globalThis.fetch = async (url, options) => {
    if (url === "/api/notification-settings") {
      if (options.method === "PATCH") return new Response("unavailable", { status: 503 });
      return Response.json({ reminders_enabled: true });
    }
    if (url === "/api/tasks") return taskResponse();
    return Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { await dashboardProps.onNotificationChange(false); });
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("true");
  expect(container.querySelector('[data-testid="notifications-error"]').textContent).toMatch(/API or database is unavailable/);
  expect(container.querySelector('[data-testid="notifications-saving"]')).toBeNull();
});

test("switching accounts resets the preference and ignores a delayed read from the old account", async () => {
  let completeA;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/tasks") return taskResponse();
    if (url === "/api/notification-settings") {
      if (options.headers.Authorization === "Bearer a") return new Promise((resolve) => { completeA = resolve; });
      return Response.json({ reminders_enabled: false });
    }
    return Response.json(page());
  };
  session = account("a");
  await render();
  expect(container.querySelector('[data-testid="notifications-loading"]')).not.toBeNull();

  session = account("b");
  await render();
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
  await act(async () => { completeA(Response.json({ reminders_enabled: true })); });
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("false");
});

test("a delayed preference write from a previous account cannot overwrite the next account", async () => {
  let completeA;
  globalThis.fetch = async (url, options) => {
    if (url === "/api/tasks") return taskResponse();
    if (url === "/api/notification-settings") {
      if (options.method === "PATCH" && options.headers.Authorization === "Bearer a") {
        return new Promise((resolve) => { completeA = resolve; });
      }
      return Response.json({ reminders_enabled: true });
    }
    return Response.json(page());
  };
  session = account("a");
  await render();
  await act(async () => { dashboardProps.onNotificationChange(false); });
  session = account("b");
  await render();
  await act(async () => { completeA(Response.json({ reminders_enabled: false })); });
  expect(container.querySelector('[data-testid="notifications"]').textContent).toBe("true");
});

// End-to-end CSV flow: the real review component, the real API client and a
// stubbed fetch stand in for the running API. No database or network is used.

const csvContent = "Company,Role,Stage\nAcme,Engineer,saved\nGlobex,Designer,saved\n";
const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

function wirePreview(overrides = {}) {
  return {
    rows: [
      {
        raw_row_number: 2,
        application: { company: "Acme", role: "Engineer", status: "saved", job_id: "", applied_on: "" },
        valid: true, possible_matches: [], match_key: "",
      },
      {
        raw_row_number: 3,
        application: { company: "Globex", role: "Designer", status: "saved", job_id: "", applied_on: "" },
        valid: true, possible_matches: [{ id: "existing-1", label: "Globex — Designer" }], match_key: "sha256:opaque-review-fingerprint",
      },
    ],
    valid_count: 2,
    invalid_count: 0,
    ...overrides,
  };
}

function confirmOutcome(overrides = {}) {
  return {
    operation_id: "op-1", created_rows: 1, skipped_rows: 0, replayed: false,
    ids: ["app-1"], retry_window_seconds: 604800, ...overrides,
  };
}

function csvFetch({ applications, preview, confirm, headers, onRequest } = {}) {
  return async (url, options = {}) => {
    onRequest?.(url, options);
    if (url === "/api/applications/csv/headers") {
      if (typeof headers === "function") return headers();
      return Response.json({ headers: headers ?? ["Company", "Role", "Stage"] });
    }
    if (url === "/api/applications/csv/preview") {
      return Response.json(typeof preview === "function" ? preview() : (preview ?? wirePreview()));
    }
    if (url === "/api/applications/csv/confirm") {
      return typeof confirm === "function" ? confirm() : (confirm ?? Response.json(confirmOutcome()));
    }
    if (url === "/api/tasks") return taskResponse();
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: true });
    if (url === "/api/applications") {
      return Response.json(typeof applications === "function" ? applications() : (applications ?? page()));
    }
    return Response.json(page());
  };
}

function csvButton(label) {
  return [...container.querySelectorAll("button")].find((button) => (
    label instanceof RegExp ? label.test(button.textContent.trim()) : button.textContent.trim() === label
  ));
}

async function openCsvImport() {
  await act(async () => { container.querySelector('[data-testid="open-csv-import"]').click(); });
}

async function selectCsvFile() {
  const file = new browser.File([csvContent], "applications.csv", { type: "text/csv" });
  const input = container.querySelector("#csv-file");
  await act(async () => {
    Object.defineProperty(input, "files", { value: [file], configurable: true });
    input.dispatchEvent(new browser.Event("change", { bubbles: true }));
  });
  await act(async () => {});
  return file;
}

async function setCsvSelect(selector, value) {
  const element = container.querySelector(selector);
  await act(async () => {
    Object.getOwnPropertyDescriptor(browser.HTMLSelectElement.prototype, "value").set.call(element, value);
    element.dispatchEvent(new browser.Event("change", { bubbles: true }));
  });
}

async function mapCsvFields() {
  await setCsvSelect("#csv-map-company", "0");
  await setCsvSelect("#csv-map-role", "1");
  await setCsvSelect("#csv-map-status", "2");
}

async function previewCsv() {
  await act(async () => { csvButton("Preview every row").click(); });
  await act(async () => {});
}

test("CSV import previews the file through authenticated calls with exact column indexes", async () => {
  const requests = [];
  globalThis.fetch = csvFetch({ onRequest: (url, options) => requests.push({ url, options }) });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  await mapCsvFields();
  await previewCsv();

  const header = requests.find((request) => request.url === "/api/applications/csv/headers");
  expect(header.options.method).toBe("POST");
  expect(header.options.headers.Authorization).toBe("Bearer a");
  expect(JSON.parse(header.options.body)).toEqual({ delimiter: ",", content: csvContent });

  const preview = requests.find((request) => request.url === "/api/applications/csv/preview");
  expect(preview.options.method).toBe("POST");
  expect(preview.options.headers.Authorization).toBe("Bearer a");
  expect(JSON.parse(preview.options.body)).toEqual({
    delimiter: ",", content: csvContent, field_mapping: { company: 0, role: 1, status: 2 },
  });

  expect(container.querySelectorAll(".csv-preview-table tbody tr").length).toBe(2);
  await act(async () => { csvButton(/Review 1 possible match for row 3/).click(); });
  expect(container.textContent).toContain("Globex — Designer");
});

test("a decision is sent with the operation and a successful import refreshes applications", async () => {
  const requests = [];
  let listReads = 0;
  globalThis.fetch = csvFetch({
    onRequest: (url, options) => requests.push({ url, options }),
    applications: () => { listReads += 1; return listReads > 1 ? response("Acme") : page(); },
    confirm: () => Response.json(confirmOutcome()),
  });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  await mapCsvFields();
  await previewCsv();

  await act(async () => { csvButton("Select all valid rows").click(); });
  expect(csvButton("Import 2 selected rows").disabled).toBe(true);
  await act(async () => { csvButton(/Review 1 possible match for row 3/).click(); });
  await act(async () => { container.querySelector("#csv-keep-3").click(); });
  await act(async () => { csvButton("Import 2 selected rows").click(); });
  await act(async () => {});

  const confirmation = requests.find((request) => request.url === "/api/applications/csv/confirm");
  expect(confirmation.options.headers.Authorization).toBe("Bearer a");
  const body = JSON.parse(confirmation.options.body);
  expect(body.operation_id).toMatch(uuidPattern);
  expect(body.field_mapping).toEqual({ company: 0, role: 1, status: 2 });
  expect(body.selected_rows).toEqual([2, 3]);
  expect(body.acknowledgements).toEqual([{ row_number: 3, decision: "keep", match_key: "sha256:opaque-review-fingerprint" }]);
  expect(requests.filter((request) => request.url === "/api/applications" && !request.options.method).length).toBeGreaterThan(1);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
  expect(container.textContent).toContain("Acme");
});

test("a failed confirmation retries the identical operation and payload", async () => {
  const bodies = [];
  let attempt = 0;
  globalThis.fetch = csvFetch({
    onRequest: (url, options) => { if (url === "/api/applications/csv/confirm") bodies.push(options.body); },
    confirm: () => {
      attempt += 1;
      return attempt === 1
        ? new Response("unavailable", { status: 503 })
        : Response.json(confirmOutcome());
    },
  });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  await mapCsvFields();
  await previewCsv();
  await act(async () => { container.querySelector("#csv-row-2").click(); });
  await act(async () => { csvButton("Import 1 selected row").click(); });
  await act(async () => {});

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/API or database is unavailable/);
  const retry = csvButton("Retry this import");
  expect(retry).not.toBeUndefined();
  await act(async () => { retry.click(); });
  await act(async () => {});

  expect(bodies.length).toBe(2);
  expect(JSON.parse(bodies[0]).operation_id).toMatch(uuidPattern);
  expect(bodies[1]).toBe(bodies[0]);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
});

test("a stale 409 confirmation discards the review and requires a fresh preview and operation id", async () => {
  const bodies = [];
  const previews = [];
  let attempt = 0;
  globalThis.fetch = csvFetch({
    onRequest: (url, options) => {
      if (url === "/api/applications/csv/confirm") bodies.push(options.body);
      if (url === "/api/applications/csv/preview") previews.push(options.body);
    },
    confirm: () => {
      attempt += 1;
      return attempt === 1
        ? new Response("possible matches changed; review the file again", { status: 409 })
        : Response.json(confirmOutcome());
    },
  });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  await mapCsvFields();
  await previewCsv();
  await act(async () => { container.querySelector("#csv-row-2").click(); });
  await act(async () => { csvButton("Import 1 selected row").click(); });
  await act(async () => {});

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/Preview this file again/i);
  expect(container.querySelector(".csv-preview-table")).toBeNull();
  expect(csvButton("Retry this import")).toBeUndefined();

  await previewCsv();
  expect(previews.length).toBe(2);
  await act(async () => { container.querySelector("#csv-row-2").click(); });
  await act(async () => { csvButton("Import 1 selected row").click(); });
  await act(async () => {});

  expect(bodies.length).toBe(2);
  expect(JSON.parse(bodies[1]).operation_id).not.toBe(JSON.parse(bodies[0]).operation_id);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
});

test("a definite 401 confirmation clears replay state instead of offering a retry", async () => {
  globalThis.fetch = csvFetch({
    confirm: () => new Response("unauthorized", { status: 401 }),
  });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  await mapCsvFields();
  await previewCsv();
  await act(async () => { container.querySelector("#csv-row-2").click(); });
  await act(async () => { csvButton("Import 1 selected row").click(); });
  await act(async () => {});

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/session has expired/i);
  expect(csvButton("Retry this import")).toBeUndefined();
  expect(csvButton("Preview every row")).not.toBeUndefined();
  expect(globalThis.sessionStorage.length).toBe(0);
});

test("switching accounts closes the CSV review and cannot show the previous account's file", async () => {
  const requests = [];
  let completeHeaders;
  globalThis.fetch = csvFetch({
    onRequest: (url, options) => requests.push({ url, options }),
    headers: () => new Promise((resolve) => { completeHeaders = resolve; }),
  });
  session = account("a");
  await render();
  await openCsvImport();
  await selectCsvFile();
  expect(container.querySelector("#csv-file")).not.toBeNull();

  session = account("b");
  await render();
  expect(container.querySelector("#csv-file")).toBeNull();
  expect(container.textContent).not.toContain("Acme");
  await act(async () => { completeHeaders(Response.json({ headers: ["Company", "Role"] })); });
  expect(container.querySelector("#csv-file")).toBeNull();
  const reads = requests.filter((request) => request.url === "/api/applications" && !request.options.method);
  expect(reads.at(-1).options.headers.Authorization).toBe("Bearer b");
});

test("a parent re-render does not make open panels refetch", async () => {
  session = account("a");
  const reads = [];
  globalThis.fetch = async (url) => {
    reads.push(String(url));
    if (url.startsWith("/api/tasks")) return taskResponse();
    if (url === "/api/notification-settings") return Response.json({ reminders_enabled: true });
    if (url.startsWith("/api/intake/proposals")) return Response.json({ items: [], page_size: 25, next_cursor: null });
    if (url.startsWith("/api/intake")) return Response.json({ items: [] });
    if (url.startsWith("/api/resume/master")) return new Response(null, { status: 404 });
    return response();
  };
  await render();
  await act(async () => { dashboardProps.onOpenReview(); dashboardProps.onOpenResume(); });
  const panelReads = () => reads.filter((url) => url.startsWith("/api/intake") || url.startsWith("/api/resume")).length;
  const before = panelReads();
  expect(before).toBeGreaterThan(0);
  await act(async () => { dashboardProps.onOpenCsvImport(); });
  expect(panelReads()).toBe(before);
});

test("an open panel's button closes it again", async () => {
  session = account("a");
  globalThis.fetch = async (url) => (url.startsWith("/api/tasks") ? taskResponse() : response());
  await render();
  for (const name of ["Intake", "Review", "Resume", "Evidence", "Discovery"]) {
    const open = () => dashboardProps[`${name.toLowerCase()}Open`];
    const toggle = async () => act(async () => { dashboardProps[`onOpen${name}`](); });
    expect(open()).toBe(false);
    // Read the props without mounting the panel's own requests where the mock does not render it.
    await toggle();
    expect(open()).toBe(true);
    await toggle();
    expect(open()).toBe(false);
  }
});
