import assert from "node:assert/strict";
import { test } from "node:test";

const jm = await import("./jobMatch.ts");

const sections = (overrides = {}) => ({
  summary: "", experience: [], education: [], projects: [], skills: [], certifications: [], other: [], ...overrides,
});

test("technology names keep their punctuation and sentence dots are dropped", () => {
  assert.deepEqual(jm.termsOf("We use C++, C#, Node.js and .NET. Also Go."), ["we", "use", "c++", "c#", "node.js", "and", ".net", "also", "go"]);
});

test("accented and non-Latin words stay whole, and only capital C or R count as single letters", () => {
  assert.deepEqual(jm.termsOf("Résumé für Müller-Lüdenscheidt"), ["résumé", "für", "müller", "lüdenscheidt"]);
  assert.deepEqual(jm.termsOf("Analyse de données avec R et C"), ["analyse", "de", "données", "avec", "r", "et", "c"]);
  assert.deepEqual(jm.termsOf("it's a r b"), ["it"]);
  assert.deepEqual(jm.termsOf("東京 Python"), ["東京", "python"]);
});

test("keywords drop filler words and rank by frequency then alphabetically", () => {
  const job = "We need Python and SQL. Python experience is required. You will build Kubernetes services; Kubernetes, SQL, Python.";
  assert.deepEqual(jm.jobKeywords(job).slice(0, 4), ["python", "kubernetes", "sql", "build"]);
});

test("matched and missing keywords come from the résumé text, not guesses", () => {
  const job = "Python Python SQL SQL Kubernetes Kubernetes Terraform";
  const result = jm.matchJobToResume(job, sections({
    skills: ["Python", "SQL"],
    experience: [{ title: "Engineer", details: ["Ran Kubernetes clusters"] }],
  }));
  assert.deepEqual(result.matched, ["kubernetes", "python", "sql"]);
  assert.deepEqual(result.missing, ["terraform"]);
  assert.equal(result.percent, 75);
});

test("a posting with no meaningful terms reports no percentage", () => {
  const result = jm.matchJobToResume("We are looking for a good team to join.", sections());
  assert.deepEqual(result, { matched: [], missing: [], percent: null });
});

test("matching is case-insensitive and ignores numbers", () => {
  const result = jm.matchJobToResume("TypeScript 5 TypeScript 2024", sections({ skills: ["typescript"] }));
  assert.deepEqual(result.matched, ["typescript"]);
  assert.deepEqual(result.missing, []);
  assert.equal(result.percent, 100);
});

test("evidence-library text counts toward coverage alongside the résumé", () => {
  const job = "Terraform Terraform Python Python";
  const result = jm.matchJobToResume(job, sections({ skills: ["Python"] }), ["Platform project", "Built infrastructure with Terraform"]);
  assert.deepEqual(result.matched, ["python", "terraform"]);
  assert.equal(result.percent, 100);
});
