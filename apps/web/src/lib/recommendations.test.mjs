import assert from "node:assert/strict";
import { test } from "node:test";

const rec = await import("./recommendations.ts");

const app = (overrides = {}) => ({
  id: "a1",
  company: "Acme",
  role: "Engineer",
  status: "applied",
  source: "",
  address: "",
  url: "https://jobs.example.com/1",
  channel: "",
  job_id: "",
  applied_on: "2026-12-01",
  application_email: "",
  notes: "",
  ...overrides,
});

const now = new Date("2026-12-12T09:00:00Z");

test("daysSince counts calendar days and rejects bad or future dates", () => {
  assert.equal(rec.daysSince("2026-12-01", now), 11);
  assert.equal(rec.daysSince("2026-12-12", now), 0);
  assert.equal(rec.daysSince("2026-12-13", now), null);
  assert.equal(rec.daysSince("12/01/2026", now), null);
});

test("an applied role without a response for two weeks gets a follow-up", () => {
  const out = rec.recommendNextSteps([app({ applied_on: "2026-11-20" })], now);
  const followUp = out.find((r) => r.id === "follow-up:a1");
  assert.ok(followUp, "expected a follow-up recommendation");
  assert.equal(followUp.priority, "medium");
  assert.match(followUp.reason, /22 days ago/);
});

test("a recent application is not nudged for follow-up yet", () => {
  const out = rec.recommendNextSteps([app({ applied_on: "2026-12-05" })], now);
  assert.equal(out.some((r) => r.id.startsWith("follow-up:")), false);
});

test("an applied role without a date asks for the date instead of guessing one", () => {
  const out = rec.recommendNextSteps([app({ applied_on: "" })], now);
  assert.ok(out.some((r) => r.id === "date:a1"));
  assert.equal(out.some((r) => r.id.startsWith("follow-up:")), false);
});

test("high-priority offers and interviews come before follow-ups", () => {
  const out = rec.recommendNextSteps(
    [
      app({ id: "a1", status: "applied", applied_on: "2026-11-01" }),
      app({ id: "a2", company: "Beta", status: "interviewing" }),
      app({ id: "a3", company: "Gamma", status: "offer" }),
    ],
    now,
  );
  assert.deepEqual(out.slice(0, 2).map((r) => r.priority), ["high", "high"]);
  assert.deepEqual(out.slice(0, 2).map((r) => r.applicationId).sort(), ["a2", "a3"]);
  assert.equal(out[2].id, "follow-up:a1");
});

test("closed outcomes produce no recommendations", () => {
  const out = rec.recommendNextSteps(
    [app({ status: "rejected", applied_on: "2026-10-01" }), app({ id: "a2", status: "withdrawn", url: "", applied_on: "" })],
    now,
  );
  assert.deepEqual(out, []);
});

test("a saved role with no link or job id asks for the posting", () => {
  const out = rec.recommendNextSteps([app({ status: "saved", url: "", job_id: "", applied_on: "" })], now);
  assert.ok(out.some((r) => r.id === "link:a1"));
});

test("a saved role with a job id does not need a link", () => {
  const out = rec.recommendNextSteps([app({ status: "saved", url: "", job_id: "REQ-9", applied_on: "" })], now);
  assert.equal(out.some((r) => r.id === "link:a1"), false);
});

test("company names are matched across case and spacing", () => {
  const groups = rec.groupByCompany([
    app({ id: "a1", company: "Acme  Ltd" }),
    app({ id: "a2", company: "acme ltd", status: "rejected" }),
    app({ id: "a3", company: "Other" }),
  ]);
  assert.equal(groups.length, 2);
  assert.equal(groups[0].company, "Acme  Ltd");
  assert.equal(groups[0].applications.length, 2);
  assert.equal(groups[0].activeCount, 1);
});

test("several open records with the same role are flagged as possible duplicates", () => {
  const out = rec.recommendNextSteps(
    [app({ id: "a1" }), app({ id: "a2", role: " engineer " })],
    now,
  );
  const dup = out.find((r) => r.id === "duplicate:acme");
  assert.ok(dup, "expected a duplicate recommendation");
  assert.equal(dup.applicationId, null);
});

test("different roles at one company are not flagged as duplicates", () => {
  const out = rec.recommendNextSteps(
    [app({ id: "a1", role: "Engineer" }), app({ id: "a2", role: "Designer" })],
    now,
  );
  assert.equal(out.some((r) => r.id.startsWith("duplicate:")), false);
});

test("follow-up, offer and interview suggestions carry a one-click task; housekeeping ones do not", () => {
  const out = rec.recommendNextSteps(
    [
      app({ id: "a1", applied_on: "2026-11-20" }),
      app({ id: "a2", company: "Beta", status: "offer" }),
      app({ id: "a3", company: "Gamma", status: "interviewing" }),
      app({ id: "a4", company: "Delta", applied_on: "" }),
    ],
    now,
  );
  const byId = Object.fromEntries(out.map((r) => [r.id, r]));
  assert.deepEqual(byId["follow-up:a1"].task, { title: "Follow up: Engineer at Acme", dueInDays: 2 });
  assert.equal(byId["offer:a2"].task.dueInDays, 3);
  assert.equal(byId["prep:a3"].task.dueInDays, 2);
  assert.equal(byId["date:a4"].task, null);
});

test("dueDateAfter adds calendar days across month ends in local time", () => {
  assert.equal(rec.dueDateAfter(new Date(2026, 11, 30, 23, 30), 2), "2027-01-01");
  assert.equal(rec.dueDateAfter(new Date(2026, 1, 27, 8, 0), 2), "2026-03-01");
});

test("a suggestion steps aside once its task is open on the same application", () => {
  const stale = app({ applied_on: "2026-11-20" });
  const task = (overrides = {}) => ({ application_id: "a1", title: "Follow up: Engineer at Acme", status: "open", ...overrides });
  assert.equal(rec.recommendNextSteps([stale], now, [task()]).length, 0);
  // Matching ignores case and surrounding spaces in the title.
  assert.equal(rec.recommendNextSteps([stale], now, [task({ title: "  follow up: engineer at acme " })]).length, 0);
  // A finished task, another application or another title does not count.
  assert.equal(rec.recommendNextSteps([stale], now, [task({ status: "done" })]).length, 1);
  assert.equal(rec.recommendNextSteps([stale], now, [task({ application_id: "a2" })]).length, 1);
  assert.equal(rec.recommendNextSteps([stale], now, [task({ title: "Send thank-you" })]).length, 1);
});

test("day counts follow the owner's local calendar, like due dates", () => {
  // Late evening locally: the local date decides "today", whatever UTC says.
  const evening = new Date(2026, 11, 12, 23, 30);
  assert.equal(rec.daysSince("2026-12-12", evening), 0);
  assert.equal(rec.daysSince("2026-12-11", evening), 1);
  assert.equal(rec.dueDateAfter(evening, 0), "2026-12-12");
});
