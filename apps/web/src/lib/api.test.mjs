import assert from "node:assert/strict";
import { test } from "node:test";

const api = await import("./api.ts").catch(() => null);

const page = (overrides = {}) => ({
  items: [],
  page_size: 25,
  total: 0,
  counts: { saved: 0, applied: 0 },
  next_cursor: null,
  ...overrides,
});

test("application client exposes the supported API operations", () => {
  assert.ok(api, "application API client is missing");
  assert.equal(typeof api.listApplications, "function");
  assert.equal(typeof api.createApplication, "function");
  assert.equal(typeof api.patchApplication, "function");
  assert.equal(typeof api.deleteApplication, "function");
  assert.equal(typeof api.exportAccount, "function");
  assert.equal(typeof api.deleteAccount, "function");
});

test("account export downloads the authenticated response body", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return new Response('{"schema_version":1}', { status: 200, headers: { "Content-Type": "application/json" } });
  };
  try {
    const blob = await api.exportAccount("access-token");
    assert.equal(request.url, "/api/account/export");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(await blob.text(), '{"schema_version":1}');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("tailored PDF export uses the authenticated PDF endpoint", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return new Response("%PDF-1.4", { status: 200, headers: { "Content-Type": "application/pdf" } });
  };
  try {
    const blob = await api.downloadTailoredPDF("access-token", "version-1");
    assert.equal(request.url, "/api/resume/tailoring/versions/version-1/pdf");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(await blob.text(), "%PDF-1.4");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("saved application URL snapshot requires an explicit confirmation and sends no URL", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "snapshot-1" }, { status: 201 });
  };
  try {
    const result = await api.createJobSnapshotFromSavedURL("access-token", "application-1", true);
    assert.equal(request.url, "/api/resume/jobs/snapshot");
    assert.equal(request.options.method, "POST");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.deepEqual(JSON.parse(request.options.body), {
      application_id: "application-1", source: "application_url", confirm: true,
    });
    assert.equal(result.id, "snapshot-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("account deletion distinguishes completed and pending provider deletion", async () => {
  const originalFetch = globalThis.fetch;
  const responses = [new Response(null, { status: 204 }), new Response('{"status":"pending"}', { status: 202 })];
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    return responses.shift();
  };
  try {
    assert.equal(await api.deleteAccount("access-token"), "deleted");
    assert.equal(await api.deleteAccount("access-token"), "pending");
    for (const request of requests) {
      assert.equal(request.url, "/api/account");
      assert.equal(request.options.method, "DELETE");
      assert.equal(request.options.headers.Authorization, "Bearer access-token");
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("intake capture posts the bounded payload with the session token", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      id: "ev-1", source_type: "paste", excerpt: "captured", content_hash: "a".repeat(64),
      metadata: { source_kind: "text", file_name: "", attachments_ignored: false },
      retention_until: "2026-12-05T09:30:00Z", created_at: "2026-11-28T09:30:00Z",
    }, { status: 201 });
  };
  try {
    const result = await api.captureIntakeEvidence("access-token", {
      content: "Subject: Hi\n\nPlease confirm.", source_type: "paste",
    });
    assert.equal(request.url, "/api/intake/evidence");
    assert.equal(request.options.method, "POST");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.deepEqual(JSON.parse(request.options.body), {
      content: "Subject: Hi\n\nPlease confirm.", source_type: "paste",
    });
    assert.equal(result.id, "ev-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("review client sends explicit confirmation and never an owner field", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    return Response.json({ id: "p1", status: "proposed", matches: [] }, { status: 200 });
  };
  try {
    await api.prepareIntakeProposal("access-token", "ev-1");
    await api.editIntakeProposal("access-token", "p1", { title: "Choose the slot" });
    await api.approveIntakeProposal("access-token", "p1");
    await api.dismissIntakeProposal("access-token", "p1");
    assert.deepEqual(requests.map((item) => item.url), [
      "/api/intake/proposals",
      "/api/intake/proposals/p1",
      "/api/intake/proposals/p1/approve",
      "/api/intake/proposals/p1/dismiss",
    ]);
    assert.deepEqual(JSON.parse(requests[0].options.body), { evidence_id: "ev-1" });
    assert.deepEqual(JSON.parse(requests[1].options.body), { title: "Choose the slot" });
    assert.deepEqual(JSON.parse(requests[2].options.body), { confirm: true });
    assert.deepEqual(JSON.parse(requests[3].options.body), { confirm: true });
    for (const request of requests) {
      assert.equal(request.options.headers.Authorization, "Bearer access-token");
      assert.ok(!JSON.stringify(request.options.body).includes("owner"));
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("review list sends the status and keyset cursor together", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ items: [], page_size: 25, next_cursor: null }, { status: 200 });
  };
  try {
    const page = await api.listIntakeProposals("access-token", "cursor-1", "approved");
    assert.equal(request.url, "/api/intake/proposals?status=approved&cursor=cursor-1");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(page.next_cursor, null);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("intake list reads the owner-scoped recent evidence", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ items: [{ id: "ev-1" }], count: 1 });
  };
  try {
    const result = await api.listIntakeEvidence("access-token");
    assert.equal(request.url, "/api/intake/evidence");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.count, 1);
    assert.equal(result.items[0].id, "ev-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("forwarding alias client keeps one-time addresses out of reads and confirms mutations", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, options });
    if (requests.length === 1) return new Response(null, { status: 404 });
    return Response.json({ alias: { id: "a1", masked: "f1-••••", status: "active", created_at: "now" }, address: "f1-once@example.test" }, { status: requests.length === 2 ? 201 : 200 });
  };
  try {
    assert.equal(await api.getForwardingAlias("token"), null);
    const created = await api.createForwardingAlias("token");
    await api.rotateForwardingAlias("token");
    await api.revokeForwardingAlias("token");
    assert.equal(created.address, "f1-once@example.test");
    assert.deepEqual(requests.map(({ url }) => url), [
      "/api/intake/alias", "/api/intake/alias", "/api/intake/alias/rotate", "/api/intake/alias/revoke",
    ]);
    assert.equal(requests[0].options.headers.Authorization, "Bearer token");
    assert.deepEqual(JSON.parse(requests[2].options.body), { confirm: true });
    assert.deepEqual(JSON.parse(requests[3].options.body), { confirm: true });
  } finally { globalThis.fetch = originalFetch; }
});

test("email identity client uses owner-authenticated routes and reports expired and rate-limited codes", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, options });
    if (requests.length === 1) return Response.json({ items: [{ id: "id-1", email_address: "apply@example.test", label: "Personal", verified: false }] });
    if (requests.length === 2) return Response.json({ id: "id-1", email_address: "apply@example.test", label: "Personal", verified: false }, { status: 201 });
    if (requests.length === 3) return new Response("invalid or expired verification code", { status: 400 });
    return new Response("verification email rate limited", { status: 429 });
  };
  try {
    assert.equal((await api.listEmailIdentities("token"))[0].id, "id-1");
    await api.addEmailIdentity("token", "apply@example.test", "Personal");
    await assert.rejects(api.verifyEmailIdentity("token", "id-1", "123456"), /invalid or expired/i);
    await assert.rejects(api.resendEmailIdentityVerification("token", "id-1"), /rate limit/i);
    assert.deepEqual(requests.map(({ url }) => url), [
      "/api/account/email-identities", "/api/account/email-identities",
      "/api/account/email-identities/id-1/verify", "/api/account/email-identities/id-1/resend",
    ]);
    assert.ok(requests.every(({ options }) => options.headers.Authorization === "Bearer token"));
    assert.deepEqual(JSON.parse(requests[1].options.body), { email_address: "apply@example.test", label: "Personal" });
    assert.deepEqual(JSON.parse(requests[2].options.body), { code: "123456" });
  } finally { globalThis.fetch = originalFetch; }
});

test("readIntakeFile accepts text files and rejects other types or oversized files", async () => {
  const text = await api.readIntakeFile(new File(["Subject: Hi"], "note.eml", { type: "message/rfc822" }));
  assert.equal(text, "Subject: Hi");
  await assert.rejects(
    api.readIntakeFile(new File(["binary"], "cv.pdf", { type: "application/pdf" })),
    /Only \.eml files/,
  );
  const big = new File([new Uint8Array(api.INTAKE_MAX_BYTES + 1)], "big.txt", { type: "text/plain" });
  await assert.rejects(api.readIntakeFile(big), /too large/i);
});

test("taskIcsUrl builds the owner-scoped export path", () => {
  assert.ok(api, "application API client is missing");
  assert.equal(typeof api.taskIcsUrl, "function");
  assert.equal(api.taskIcsUrl("task 1"), "/api/tasks/task%201/ics");
});

test("list sends the session token and reads the keyset envelope", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json(page({ items: [{ id: "app-1", company: "Acme", role: "Engineer", status: "saved" }], total: 1, next_cursor: "cursor-1" }));
  };
  try {
    const result = await api.listApplications("access-token", { q: "", status: "", channel: "" });
    assert.equal(request.url, "/api/applications");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.items[0].id, "app-1");
    assert.equal(result.total, 1);
    assert.equal(result.next_cursor, "cursor-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("list sends only the filters that are set and the requested cursor", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json(page());
  };
  try {
    await api.listApplications("access-token", { q: "  acme  ", status: "applied", channel: "campus" }, "cursor-1");
    const url = new URL(request.url, "http://localhost");
    assert.equal(url.pathname, "/api/applications");
    assert.equal(url.searchParams.get("cursor"), "cursor-1");
    assert.equal(url.searchParams.get("q"), "acme");
    assert.equal(url.searchParams.get("status"), "applied");
    assert.equal(url.searchParams.get("channel"), "campus");

    await api.listApplications("access-token", { q: "   ", status: "", channel: "" }, null);
    const bare = new URL(request.url, "http://localhost");
    assert.equal(bare.searchParams.has("q"), false);
    assert.equal(bare.searchParams.has("status"), false);
    assert.equal(bare.searchParams.has("channel"), false);
    assert.equal(bare.searchParams.has("cursor"), false);
    // The default argument is the first page, not a cursor.
    assert.equal(bare.pathname, "/api/applications");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("toChannel narrows form values to the channels the API accepts", async () => {
  assert.ok(api, "application API client is missing");
  assert.equal(api.toChannel("campus"), "campus");
  assert.equal(api.toChannel("off-campus"), "off-campus");
  assert.equal(api.toChannel(""), "");
  assert.equal(api.toChannel("remote"), "");
});

test("create posts the validated application fields as JSON", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "app-2", company: "Northstar", role: "Designer", status: "saved" }, { status: 201 });
  };
  try {
    const result = await api.createApplication("access-token", {
      company: "Northstar",
      role: "Designer",
      status: "saved",
    });
    assert.equal(request.url, "/api/applications");
    assert.equal(request.options.method, "POST");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.deepEqual(JSON.parse(request.options.body), {
      company: "Northstar",
      role: "Designer",
      status: "saved",
    });
    assert.equal(result.id, "app-2");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("create posts the manual capture fields as JSON", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      id: "app-3",
      company: "Northstar",
      role: "Designer",
      status: "applied",
      url: "https://jobs.example.com/42",
      source: "Referral",
      channel: "campus",
      job_id: "REQ-42",
      applied_on: "2026-11-02",
      address: "me@example.com",
      notes: "Placement cell notice.",
    }, { status: 201 });
  };
  try {
    const result = await api.createApplication("access-token", {
      company: "Northstar",
      role: "Designer",
      status: "applied",
      url: "https://jobs.example.com/42",
      source: "Referral",
      channel: "campus",
      job_id: "REQ-42",
      applied_on: "2026-11-02",
      address: "me@example.com",
      notes: "Placement cell notice.",
    });
    assert.deepEqual(JSON.parse(request.options.body), {
      company: "Northstar",
      role: "Designer",
      status: "applied",
      url: "https://jobs.example.com/42",
      source: "Referral",
      channel: "campus",
      job_id: "REQ-42",
      applied_on: "2026-11-02",
      address: "me@example.com",
      notes: "Placement cell notice.",
    });
    assert.equal(result.channel, "campus");
    assert.equal(result.applied_on, "2026-11-02");
    assert.equal(result.notes, "Placement cell notice.");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("patch sends only the requested field to the encoded application URL", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "app/1", company: "Acme", role: "Engineer", status: "applied" });
  };
  try {
    const result = await api.patchApplication("access-token", "app/1", { status: "applied" });
    assert.equal(request.url, "/api/applications/app%2F1");
    assert.equal(request.options.method, "PATCH");
    assert.equal(request.options.headers["Content-Type"], "application/json");
    assert.deepEqual(JSON.parse(request.options.body), { status: "applied" });
    assert.equal(result.status, "applied");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("API unavailability returns a useful message", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response(null, { status: 503 });
  try {
    await assert.rejects(api.listApplications("access-token", { q: "", status: "", channel: "" }), /API or database is unavailable/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("a rejected request returns a useful message", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response("invalid application query", { status: 400 });
  try {
    await assert.rejects(api.listApplications("access-token", { q: "", status: "", channel: "" }, "cursor-1"), /API rejected/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("network failure returns a useful message", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => { throw new TypeError("Failed to fetch"); };
  try {
    await assert.rejects(api.listApplications("access-token", { q: "", status: "", channel: "" }), /API or database is unavailable/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("task client exposes the supported operations", () => {
  assert.ok(api, "task API client is missing");
  assert.equal(typeof api.listTasks, "function");
  assert.equal(typeof api.createTask, "function");
  assert.equal(typeof api.patchTask, "function");
});

test("listTasks sends the token, the view and the cursor, and reads the page envelope", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      items: [{ id: "t1", title: "Apply", due_precision: "date", due_date: "2026-11-12" }],
      page_size: 25, total: 42, next_cursor: "task-cursor-1",
    });
  };
  try {
    const result = await api.listTasks("access-token");
    assert.equal(request.url, "/api/tasks");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.items.length, 1);
    assert.equal(result.total, 42);
    assert.equal(result.next_cursor, "task-cursor-1");

    await api.listTasks("access-token", true);
    assert.equal(request.url, "/api/tasks?filter=all");

    await api.listTasks("access-token", true, "task-cursor-1");
    const url = new URL(request.url, "http://localhost");
    assert.equal(url.searchParams.get("filter"), "all");
    assert.equal(url.searchParams.get("cursor"), "task-cursor-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("listTasks sends a group with its cursor so a token cannot be replayed in another group", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      items: [], page_size: 25, total: 0, next_cursor: null,
      group_counts: { must_do: 1, review_needed: 3, upcoming: 0, waiting_on_employer: 0, other: 2 },
    });
  };
  try {
    const result = await api.listTasks("access-token", false, "group-cursor", "review_needed");
    const url = new URL(request.url, "http://localhost");
    assert.equal(url.searchParams.get("group"), "review_needed");
    assert.equal(url.searchParams.get("cursor"), "group-cursor");
    assert.equal(url.searchParams.has("filter"), false);
    assert.equal(result.group_counts.review_needed, 3);
    // Older three-argument callers still request the mixed feed.
    await api.listTasks("access-token");
    assert.equal(new URL(request.url, "http://localhost").searchParams.has("group"), false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("createTask posts the full deadline shape as JSON", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "t2", title: "Interview" }, { status: 201 });
  };
  try {
    const result = await api.createTask("access-token", {
      application_id: "app/1",
      title: "Interview",
      due_precision: "instant",
      due_local: "2026-11-12T18:00",
      time_zone: "Asia/Kolkata",
    });
    assert.equal(request.url, "/api/tasks");
    assert.equal(request.options.method, "POST");
    assert.equal(request.options.headers["Content-Type"], "application/json");
    assert.deepEqual(JSON.parse(request.options.body), {
      application_id: "app/1",
      title: "Interview",
      due_precision: "instant",
      due_local: "2026-11-12T18:00",
      time_zone: "Asia/Kolkata",
    });
    assert.equal(result.id, "t2");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("createTask sends the browser reminder zone for date-only tasks", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "t3", due_precision: "date" }, { status: 201 });
  };
  try {
    await api.createTask("access-token", {
      application_id: "app/1",
      title: "Submit form",
      due_precision: "date",
      due_date: "2026-11-21",
      reminder_zone: "Asia/Kolkata",
    });
    assert.deepEqual(JSON.parse(request.options.body), {
      application_id: "app/1",
      title: "Submit form",
      due_precision: "date",
      due_date: "2026-11-21",
      reminder_zone: "Asia/Kolkata",
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("patchTask sends only the status for completion and encodes the id", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "t/1", status: "done" });
  };
  try {
    await api.patchTask("access-token", "t/1", { status: "done" });
    assert.equal(request.url, "/api/tasks/t%2F1");
    assert.equal(request.options.method, "PATCH");
    assert.deepEqual(JSON.parse(request.options.body), { status: "done" });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("delete accepts the API's empty success response", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return new Response(null, { status: 204 });
  };
  try {
    await api.deleteApplication("access-token", "app-1");
    assert.equal(request.url, "/api/applications/app-1");
    assert.equal(request.options.method, "DELETE");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("notification client exposes the supported operations", () => {
  assert.ok(api, "notification API client is missing");
  assert.equal(typeof api.getNotificationSettings, "function");
  assert.equal(typeof api.patchNotificationSettings, "function");
});

test("getNotificationSettings sends the token and reads the preference envelope", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ reminders_enabled: false });
  };
  try {
    const result = await api.getNotificationSettings("access-token");
    assert.equal(request.url, "/api/notification-settings");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.reminders_enabled, false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("patchNotificationSettings sends only the boolean preference as JSON", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ reminders_enabled: true });
  };
  try {
    const result = await api.patchNotificationSettings("access-token", true);
    assert.equal(request.url, "/api/notification-settings");
    assert.equal(request.options.method, "PATCH");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(request.options.headers["Content-Type"], "application/json");
    assert.deepEqual(JSON.parse(request.options.body), { reminders_enabled: true });
    assert.equal(result.reminders_enabled, true);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("notification settings failures return a useful message", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response("unavailable", { status: 503 });
  try {
    await assert.rejects(api.getNotificationSettings("access-token"), /API or database is unavailable/);
    await assert.rejects(api.patchNotificationSettings("access-token", false), /API or database is unavailable/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("stage choices expose the seven workflow stages", () => {
  assert.ok(api, "application API client is missing");
  assert.deepEqual(api.STAGE_CHOICES, ["saved", "applied", "interviewing", "offer", "accepted", "rejected", "withdrawn"]);
  assert.equal(api.stageLabel("saved"), "Saved");
  assert.equal(api.stageLabel("interviewing"), "Interviewing");
  assert.equal(api.stageLabel("offer"), "Offer");
  assert.equal(api.stageLabel("accepted"), "Accepted");
  assert.equal(api.stageLabel("rejected"), "Rejected");
  assert.equal(api.stageLabel("withdrawn"), "Withdrawn");
});

test("getApplication fetches the owner-scoped record by encoded id", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "app/1", company: "Acme", role: "Engineer", status: "interviewing" });
  };
  try {
    const result = await api.getApplication("access-token", "app/1");
    assert.equal(request.url, "/api/applications/app%2F1");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.status, "interviewing");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("listEvents returns the paginated stage-history envelope", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      items: [{
        id: "ev-1", application_id: "app/1", event_type: "created", from_status: "",
        to_status: "saved", note: "", occurred_at: "2026-11-18T09:00:00Z",
      }],
      page_size: 25,
      next_cursor: "history-cursor",
    });
  };
  try {
    const result = await api.listEvents("access-token", "app/1");
    assert.equal(request.url, "/api/applications/app%2F1/events");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.equal(result.items[0].event_type, "created");
    assert.equal(result.next_cursor, "history-cursor");

    await api.listEvents("access-token", "app/1", "history-cursor");
    assert.equal(new URL(request.url, "http://localhost").searchParams.get("cursor"), "history-cursor");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("listTasksByApplication filters the task list by application_id and view", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ items: [{ id: "t1", application_id: "app/1", title: "Apply" }], page_size: 25, total: 1, next_cursor: null });
  };
  try {
    await api.listTasksByApplication("access-token", "app/1");
    const first = new URL(request.url, "http://localhost");
    assert.equal(first.pathname, "/api/tasks");
    assert.equal(first.searchParams.get("application_id"), "app/1");
    assert.equal(first.searchParams.get("filter"), "all");
    assert.equal(first.searchParams.get("cursor"), null);

    await api.listTasksByApplication("access-token", "app/1", "task-cursor-1");
    const second = new URL(request.url, "http://localhost");
    assert.equal(second.searchParams.get("application_id"), "app/1");
    assert.equal(second.searchParams.get("filter"), "all");
    assert.equal(second.searchParams.get("cursor"), "task-cursor-1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("patchApplication accepts an optional stage note on a stage change", async () => {
  assert.ok(api, "application API client is missing");
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({ id: "app/1", company: "Acme", role: "Engineer", status: "interviewing" });
  };
  try {
    const result = await api.patchApplication("access-token", "app/1", { status: "interviewing", stage_note: "Offer call scheduled" });
    assert.equal(request.options.method, "PATCH");
    assert.deepEqual(JSON.parse(request.options.body), { status: "interviewing", stage_note: "Offer call scheduled" });
    assert.equal(result.status, "interviewing");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("CSV client exposes the bounded preview and confirm operations", () => {
  assert.ok(api, "application API client is missing");
  for (const name of ["csvHeaders", "csvPreview", "csvConfirm", "isCSVImportStaleError"]) {
    assert.equal(typeof api[name], "function");
  }
});

test("CSV headers and preview send the same authenticated file content and exact column indexes", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  const content = "Company;Role\nAcme;Engineer\n";
  const file = new File([content], "applications.csv", { type: "text/csv" });
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    if (url.endsWith("/headers")) return Response.json({ headers: ["Company", "Role"] });
    return Response.json({
      rows: [{
        raw_row_number: 2,
        application: { company: "Acme", role: "Engineer", status: "" },
        valid: false,
        possible_matches: [{ id: "row:3", label: "Row 3 in this file: Acme — Engineer" }],
        match_key: "row:3",
      }],
      valid_count: 0,
      invalid_count: 1,
    });
  };
  try {
    const headers = await api.csvHeaders("access-token", file, ";");
    assert.deepEqual(headers.headers, ["Company", "Role"]);
    const preview = await api.csvPreview("access-token", file, ";", { company: 0, role: 1 });
    assert.equal(preview.rows[0].raw_row_number, 2);
    assert.equal(preview.rows[0].possible_matches[0].id, "row:3");

    assert.equal(requests.length, 2);
    for (const request of requests) {
      assert.equal(request.options.method, "POST");
      assert.equal(request.options.headers.Authorization, "Bearer access-token");
      assert.equal(request.options.headers["Content-Type"], "application/json");
      assert.equal(JSON.parse(request.options.body).content, content);
      assert.equal(JSON.parse(request.options.body).delimiter, ";");
    }
    assert.equal(requests[0].url, "/api/applications/csv/headers");
    assert.deepEqual(JSON.parse(requests[0].options.body), { delimiter: ";", content });
    assert.equal(requests[1].url, "/api/applications/csv/preview");
    assert.deepEqual(JSON.parse(requests[1].options.body), {
      delimiter: ";", content, field_mapping: { company: 0, role: 1 },
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("confirm sends the operation id, selected rows and reviewer decisions as wire fields", async () => {
  const originalFetch = globalThis.fetch;
  let request;
  globalThis.fetch = async (url, options) => {
    request = { url, options };
    return Response.json({
      operation_id: "op-1", created_rows: 1, skipped_rows: 0, replayed: false, ids: ["app-1"], retry_window_seconds: 604800,
    });
  };
  const file = new File(["company,role\nAcme,Engineer\n"], "applications.csv", { type: "text/csv" });
  try {
    const outcome = await api.csvConfirm("access-token", {
      operationId: "op-1",
      file,
      delimiter: ",",
      mapping: { company: 0, role: 1 },
      selectedRows: [2, 3],
      duplicateAcknowledgements: { 3: { decision: "keep", matchKey: "existing-1\u0000row:4" } },
    });
    assert.equal(outcome.created_rows, 1);
    assert.equal(request.url, "/api/applications/csv/confirm");
    assert.equal(request.options.headers.Authorization, "Bearer access-token");
    assert.deepEqual(JSON.parse(request.options.body), {
      operation_id: "op-1",
      delimiter: ",",
      content: "company,role\nAcme,Engineer\n",
      field_mapping: { company: 0, role: 1 },
      selected_rows: [2, 3],
      acknowledgements: [{ row_number: 3, decision: "keep", match_key: "existing-1\u0000row:4" }],
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("CSV files are rejected for invalid UTF-8 or more than 1 MiB before any request", async () => {
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async () => { requests++; return Response.json({ headers: [] }); };
  try {
    const malformed = new File([new Uint8Array([0x61, 0xff, 0x62])], "bad.csv", { type: "text/csv" });
    await assert.rejects(api.csvHeaders("access-token", malformed, ","), /not valid UTF-8/);
    const oversized = new File([new Uint8Array((1 << 20) + 1)], "big.csv", { type: "text/csv" });
    await assert.rejects(api.csvHeaders("access-token", oversized, ","), /too large/);
    assert.equal(requests, 0);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("no CSV request is sent without a session token", async () => {
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async () => { requests++; return Response.json({ headers: [] }); };
  const file = new File(["company,role\nAcme,Engineer\n"], "applications.csv", { type: "text/csv" });
  try {
    await assert.rejects(api.csvHeaders("", file, ","), /sign in again/);
    assert.equal(requests, 0);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

async function confirmWith(body, status) {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response(body, { status });
  const file = new File(["company,role\nAcme,Engineer\n"], "applications.csv", { type: "text/csv" });
  try {
    await api.csvConfirm("access-token", {
      operationId: "op-1", file, delimiter: ",", mapping: { company: 0, role: 1 }, selectedRows: [2], duplicateAcknowledgements: {},
    });
    return null;
  } catch (error) {
    return error;
  } finally {
    globalThis.fetch = originalFetch;
  }
}

test("a stale_review 409 is a definite rejection that requires a fresh preview", async () => {
  const caught = await confirmWith(JSON.stringify({ code: "stale_review" }), 409);
  assert.ok(caught);
  assert.equal(api.isCSVImportStaleError(caught), true);
  assert.equal(api.isCSVImportRejectedError(caught), true);
  assert.equal(api.isCSVImportConflictError(caught), false);
  assert.match(caught.message, /Preview this file again/);
});

test("an operation_conflict 409 is distinct from a stale review", async () => {
  const caught = await confirmWith(JSON.stringify({ code: "operation_conflict" }), 409);
  assert.ok(caught);
  assert.equal(api.isCSVImportConflictError(caught), true);
  assert.equal(api.isCSVImportStaleError(caught), false);
  assert.equal(api.isCSVImportRejectedError(caught), true);
  assert.match(caught.message, /different data/i);
});

test("a plain-text 409 still maps to a stale review for older servers", async () => {
  const caught = await confirmWith("possible matches changed; review the file again", 409);
  assert.ok(caught);
  assert.equal(api.isCSVImportStaleError(caught), true);
  assert.equal(api.isCSVImportRejectedError(caught), true);
});

test("an unrecognised 409 is a definite rejection, not a retryable failure", async () => {
  const caught = await confirmWith("conflict", 409);
  assert.ok(caught);
  assert.equal(api.isCSVImportRejectedError(caught), true);
  assert.equal(api.isCSVImportStaleError(caught), false);
});

test("400 and 401 confirmations are definite rejections but 503 is retryable", async () => {
  const badRequest = await confirmWith("invalid confirmation", 400);
  assert.ok(badRequest);
  assert.equal(api.isCSVImportRejectedError(badRequest), true);
  assert.match(badRequest.message, /rejected/i);

  const unauthorized = await confirmWith("unauthorized", 401);
  assert.ok(unauthorized);
  assert.equal(api.isCSVImportRejectedError(unauthorized), true);

  const unavailable = await confirmWith("unavailable", 503);
  assert.ok(unavailable);
  assert.equal(api.isCSVImportRejectedError(unavailable), false);
  assert.match(unavailable.message, /unavailable/i);
});

test("résumé client exposes the extraction, master and evidence operations", () => {
  for (const name of [
    "extractResumeSections", "readResumeFile", "getResumeMaster", "saveResumeMaster", "isResumeStaleError",
    "listResumeEvidence", "getResumeEvidence", "createResumeEvidence", "updateResumeEvidence", "deleteResumeEvidence",
    "parseEvidenceSkills", "resumeLinkIssue", "evidenceFieldsIssue", "toEvidenceType", "emptyResumeSections",
  ]) {
    assert.equal(typeof api[name], "function", `missing ${name}`);
  }
  assert.deepEqual(api.EVIDENCE_TYPES, ["project", "internship", "coursework", "certification", "other"]);
  assert.equal(api.toEvidenceType("hackathon"), "other");
  assert.deepEqual(api.parseEvidenceSkills("Go, Rust; Go | Python"), ["Go", "Rust", "Python"]);
  assert.equal(api.resumeLinkIssue("https://example.test/x"), null);
  assert.match(api.resumeLinkIssue("javascript:alert(1)"), /http/);
});

test("extraction sends only text and optional file name with the session token", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    return Response.json(api.emptyResumeSections());
  };
  try {
    await api.extractResumeSections("access-token", { text: "Summary\nHello" });
    await api.extractResumeSections("access-token", { text: "Skills\nGo", file_name: "cv.md" });
    assert.deepEqual(requests.map((item) => item.url), ["/api/resume/extract", "/api/resume/extract"]);
    assert.deepEqual(JSON.parse(requests[0].options.body), { text: "Summary\nHello" });
    assert.deepEqual(JSON.parse(requests[1].options.body), { text: "Skills\nGo", file_name: "cv.md" });
    for (const request of requests) {
      assert.equal(request.options.method, "POST");
      assert.equal(request.options.headers.Authorization, "Bearer access-token");
      assert.ok(!JSON.stringify(request.options.body).includes("owner"));
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("readResumeFile decodes .txt/.md strictly and rejects other types or oversized files", async () => {
  const text = await api.readResumeFile(new File(["Summary\nHello"], "resume.txt", { type: "text/plain" }));
  assert.deepEqual(text, { text: "Summary\nHello", file_name: "resume.txt" });
  await assert.rejects(
    api.readResumeFile(new File(["binary"], "cv.pdf", { type: "application/pdf" })),
    /Only \.txt and \.md/,
  );
  await assert.rejects(
    api.readResumeFile(new File([new Uint8Array([0x61, 0xff])], "bad.md", { type: "text/markdown" })),
    /not valid UTF-8/,
  );
  const big = new File([new Uint8Array(api.RESUME_MAX_BYTES + 1)], "big.txt", { type: "text/plain" });
  await assert.rejects(api.readResumeFile(big), /too large/);
});

test("master read treats 404 as unset but keeps other failures visible", async () => {
  const originalFetch = globalThis.fetch;
  let status = 404;
  globalThis.fetch = async () => new Response("not found", { status });
  try {
    assert.equal(await api.getResumeMaster("access-token"), null);
    status = 503;
    await assert.rejects(api.getResumeMaster("access-token"), /unavailable/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("master save sends confirm with the fresh stamp and maps a 409 to stale", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  let status = 200;
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    if (status === 409) return new Response("stale master", { status: 409 });
    return Response.json({ sections: api.emptyResumeSections(), updated_at: "stamp-2" });
  };
  const sections = { ...api.emptyResumeSections(), summary: "Reviewed summary" };
  try {
    const saved = await api.saveResumeMaster("access-token", sections, "stamp-1");
    assert.equal(saved.updated_at, "stamp-2");
    assert.equal(requests[0].url, "/api/resume/master");
    assert.equal(requests[0].options.method, "PUT");
    assert.deepEqual(JSON.parse(requests[0].options.body), {
      sections, confirm: true, expected_updated_at: "stamp-1",
    });
    assert.equal(requests[0].options.headers.Authorization, "Bearer access-token");
    assert.ok(!JSON.stringify(requests[0].options.body).includes("owner"));

    status = 409;
    const caught = await api.saveResumeMaster("access-token", sections, "stamp-1").catch((error) => error);
    assert.equal(api.isResumeStaleError(caught), true);
    assert.match(caught.message, /review again/i);
    assert.equal(requests.length, 2);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("evidence CRUD uses exact paths and bodies without an owner field", async () => {
  const originalFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    if (options?.method === "DELETE") return new Response(null, { status: 204 });
    if (options?.method === "POST") return Response.json({ id: "ev-1" }, { status: 201 });
    if (url.includes("?limit=")) return Response.json({ items: [], count: 0 });
    return Response.json({ id: "ev 1", title: "Updated" });
  };
  const input = {
    type: "project", title: "Atlas", description: "Built a thing", dates: "2025",
    skills: ["Go", "SQL"], link: "https://example.test/atlas",
  };
  try {
    const list = await api.listResumeEvidence("access-token", 25);
    assert.deepEqual(list, { items: [], count: 0 });
    await api.createResumeEvidence("access-token", input);
    await api.getResumeEvidence("access-token", "ev-1");
    await api.updateResumeEvidence("access-token", "ev 1", { title: "Updated", attachment: null });
    await api.deleteResumeEvidence("access-token", "ev 1");
    assert.deepEqual(requests.map((item) => item.url), [
      "/api/resume/evidence?limit=25",
      "/api/resume/evidence",
      "/api/resume/evidence/ev-1",
      "/api/resume/evidence/ev%201",
      "/api/resume/evidence/ev%201",
    ]);
    assert.deepEqual(JSON.parse(requests[1].options.body), input);
    assert.deepEqual(JSON.parse(requests[3].options.body), { title: "Updated", attachment: null });
    assert.equal(requests[4].options.method, "DELETE");
    for (const request of requests) {
      assert.equal(request.options.headers.Authorization, "Bearer access-token");
      assert.ok(!JSON.stringify(request.options.body ?? "").includes("owner"));
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("bounded résumé inputs are rejected before any request", async () => {
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async () => { requests++; return Response.json(api.emptyResumeSections()); };
  try {
    await assert.rejects(api.extractResumeSections("access-token", { text: "   " }), /Paste/);
    await assert.rejects(api.extractResumeSections("access-token", { text: "hello", file_name: "cv.pdf" }), /\.txt and \.md/);
    await assert.rejects(api.listResumeEvidence("access-token", 0), /limit/);
    await assert.rejects(api.createResumeEvidence("access-token", {
      type: "hackathon", title: "x", description: "", dates: "", skills: [], link: "",
    }), /supported evidence types/);
    await assert.rejects(api.updateResumeEvidence("access-token", "ev-1", {}), /Change a field/);
    await assert.rejects(api.saveResumeMaster("access-token", {
      ...api.emptyResumeSections(), experience: [{ title: "", details: [] }],
    }, "stamp-1"), /title/);
    assert.equal(requests, 0);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("listAllApplications follows cursors at the maximum page size and joins every page", async () => {
  const originalFetch = globalThis.fetch;
  const urls = [];
  globalThis.fetch = async (url) => {
    urls.push(url);
    const cursor = new URL(url, "http://localhost").searchParams.get("cursor");
    if (!cursor) return Response.json(page({ items: [{ id: "a1" }], next_cursor: "c1" }));
    if (cursor === "c1") return Response.json(page({ items: [{ id: "a2" }], next_cursor: "c2" }));
    return Response.json(page({ items: [{ id: "a3" }], next_cursor: null }));
  };
  try {
    api.invalidateAccountCache();
    const all = await api.listAllApplications("access-token");
    assert.deepEqual(all.map((a) => a.id), ["a1", "a2", "a3"]);
    assert.equal(urls.length, 3);
    for (const url of urls) {
      const params = new URL(url, "http://localhost").searchParams;
      assert.equal(params.get("page_size"), "50");
      assert.equal(params.get("counts"), "none");
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("listAllApplications refuses a repeated cursor instead of returning a partial list", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => Response.json(page({ items: [{ id: "a1" }], next_cursor: "same" }));
  try {
    api.invalidateAccountCache();
    await assert.rejects(api.listAllApplications("access-token"), /repeated a page cursor/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("whole-account reads are shared briefly and any write clears them", async () => {
  const originalFetch = globalThis.fetch;
  let reads = 0;
  globalThis.fetch = async (url, init = {}) => {
    if ((init.method ?? "GET") !== "GET") return Response.json({ id: "a9" }, { status: 201 });
    reads += 1;
    return Response.json(page({ items: [{ id: `a${reads}` }], next_cursor: null }));
  };
  try {
    api.invalidateAccountCache();
    const first = await api.listAllApplications("cache-token");
    const second = await api.listAllApplications("cache-token");
    assert.equal(reads, 1);
    assert.deepEqual(second, first);
    await api.createApplication("cache-token", { company: "Acme", role: "Engineer" });
    const third = await api.listAllApplications("cache-token");
    assert.equal(reads, 2);
    assert.equal(third[0].id, "a2");
  } finally {
    globalThis.fetch = originalFetch;
    api.invalidateAccountCache();
  }
});

test("whole-account reads are kept apart per signed-in user", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    const sub = JSON.parse(atob(init.headers.Authorization.split(".")[1])).sub;
    return Response.json(page({ items: [{ id: sub }], next_cursor: null }));
  };
  const jwt = (sub) => `h.${btoa(JSON.stringify({ sub }))}.s`;
  try {
    api.invalidateAccountCache();
    assert.equal((await api.listAllApplications(jwt("user_a")))[0].id, "user_a");
    assert.equal((await api.listAllApplications(jwt("user_b")))[0].id, "user_b");
  } finally {
    globalThis.fetch = originalFetch;
    api.invalidateAccountCache();
  }
});

test("a failed whole-account read is not cached", async () => {
  const originalFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async () => {
    calls += 1;
    if (calls === 1) return new Response("{}", { status: 503 });
    return Response.json(page({ items: [{ id: "a1" }], next_cursor: null }));
  };
  try {
    api.invalidateAccountCache();
    await assert.rejects(api.listAllApplications("fail-token"));
    assert.equal((await api.listAllApplications("fail-token"))[0].id, "a1");
  } finally {
    globalThis.fetch = originalFetch;
    api.invalidateAccountCache();
  }
});

test("listAllOpenTasks walks every open-task page and refuses a repeated cursor", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async (url) => {
    const params = new URL(url, "http://localhost").searchParams;
    assert.equal(params.get("filter"), null);
    if (!params.get("cursor")) return Response.json({ items: [{ id: "t1" }], next_cursor: "c1", page_size: 25, total: 2, group_counts: {} });
    return Response.json({ items: [{ id: "t2" }], next_cursor: null, page_size: 25, total: 2, group_counts: {} });
  };
  try {
    api.invalidateAccountCache();
    assert.deepEqual((await api.listAllOpenTasks("tasks-token")).map((t) => t.id), ["t1", "t2"]);
    api.invalidateAccountCache();
    globalThis.fetch = async () => Response.json({ items: [], next_cursor: "same", page_size: 25, total: 0, group_counts: {} });
    await assert.rejects(api.listAllOpenTasks("tasks-token"), /repeated a page cursor/);
  } finally {
    globalThis.fetch = originalFetch;
    api.invalidateAccountCache();
  }
});

test("a rejected CSV shows which line or mapping was at fault", async () => {
  const originalFetch = globalThis.fetch;
  const file = new File(["company,role\nAcme\n"], "applications.csv", { type: "text/csv" });
  globalThis.fetch = async () => new Response("inconsistent column count on line 2: 1 columns, header has 2\n", { status: 400 });
  try {
    await assert.rejects(api.csvPreview("access-token", file, ",", { company: 0, role: 1 }), /The file was rejected: inconsistent column count on line 2/);
    await assert.rejects(api.csvHeaders("access-token", file, ","), /line 2/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});
