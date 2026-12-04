import assert from "node:assert/strict";
import { test } from "node:test";

const discovery = await import("./discovery.ts");

test("openable listing URLs are HTTPS only and carry no credentials", () => {
  assert.equal(discovery.openableListingURL("https://jobs.example.test/42"), "https://jobs.example.test/42");
  for (const raw of ["http://jobs.example.test/42", "javascript:alert(1)", "https://user:pass@jobs.example.test/42", "not a url", ""]) {
    assert.equal(discovery.openableListingURL(raw), null, raw);
  }
});

test("freshness labels say what the date means and never call stale listings open", () => {
  const now = new Date("2026-12-04T12:00:00Z");
  const posted = { freshness: "fresh", posted_at: "2026-12-02T12:00:00Z", fetched_at: "2026-12-04T11:00:00Z" };
  assert.equal(discovery.freshnessLabel(posted, now), "Posted 2 days ago");
  assert.equal(discovery.freshnessLabel({ ...posted, posted_at: null }, now), "Checked today");
  assert.equal(discovery.freshnessLabel({ ...posted, posted_at: "2026-12-03T12:00:00Z" }, now), "Posted 1 day ago");
  const stale = discovery.freshnessLabel({ ...posted, freshness: "stale" }, now);
  assert.match(stale, /May be expired/);
  assert.doesNotMatch(stale, /open/i);
});

test("remote policy labels only show explicit values", () => {
  assert.equal(discovery.remotePolicyLabel("hybrid"), "Hybrid");
  assert.equal(discovery.remotePolicyLabel("unspecified"), null);
  assert.equal(discovery.remotePolicyLabel(""), null);
});

test("list input is trimmed, de-duplicated case-insensitively and bounded", () => {
  assert.deepEqual(discovery.splitListInput(" Go, go ,  Backend  engineer,,"), ["Go", "Backend engineer"]);
  assert.equal(discovery.listInputIssue(Array.from({ length: 51 }, (_, i) => `r${i}`), "Roles"), "Roles: use at most 50 values.");
  assert.match(discovery.listInputIssue(["x".repeat(101)], "Locations"), /100 characters/);
  assert.equal(discovery.listInputIssue(["Go"], "Roles"), null);
});

test("minimum salary accepts blank or a whole non-negative number only", () => {
  assert.deepEqual(discovery.parseSalaryMinimum(""), { salary: null, issue: null });
  assert.deepEqual(discovery.parseSalaryMinimum(" 120000 "), { salary: 120000, issue: null });
  for (const bad of ["-1", "12.5", "abc", "1e9"]) {
    assert.notEqual(discovery.parseSalaryMinimum(bad).issue, null, bad);
  }
});

test("HTTP errors keep their status for conflict and unavailable handling", () => {
  const error = new discovery.DiscoveryHTTPError(409, "stale");
  assert.equal(error.status, 409);
  assert.ok(error instanceof Error);
});
