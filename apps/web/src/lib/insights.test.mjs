import assert from "node:assert/strict";
import { test } from "node:test";

const ins = await import("./insights.ts");

const app = (id, status, source = "", applied_on = "") => ({
  id, company: "C" + id, role: "R", status, source, address: "", url: "", channel: "", job_id: "",
  applied_on, application_email: "", notes: "",
});
const now = new Date("2026-12-12T09:00:00Z");

test("sources are grouped case-insensitively with status counts, largest first", () => {
  const rows = ins.sourceBreakdown([
    app("1", "applied", "LinkedIn"),
    app("2", "interviewing", "linkedin"),
    app("3", "offer", " LinkedIn "),
    app("4", "rejected", "Referral"),
    app("5", "withdrawn", ""),
    app("6", "accepted", "Referral"),
  ]);
  assert.deepEqual(rows.map((r) => [r.source, r.total, r.open, r.interviewing, r.offers, r.closed]), [
    ["LinkedIn", 3, 3, 1, 1, 0],
    ["Referral", 2, 0, 0, 1, 1],
    ["Not recorded", 1, 0, 0, 0, 1],
  ]);
});

test("weekly pace counts the last eight weeks, oldest first, and skips undated or old entries", () => {
  const counts = ins.applicationsPerWeek([
    app("1", "applied", "", "2026-12-12"),
    app("2", "applied", "", "2026-12-06"),
    app("3", "applied", "", "2026-12-05"),
    app("4", "applied", "", "2026-10-01"),
    app("5", "applied", "", ""),
    app("6", "applied", "", "2027-01-01"),
  ], now);
  assert.equal(counts.length, 8);
  assert.deepEqual(counts.slice(-2), [1, 2]);
  assert.equal(counts.reduce((a, b) => a + b, 0), 3);
});
