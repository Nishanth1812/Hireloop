import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

// Accessible, callback-driven guarantees for the self-contained CSV review step.
// No backend, database or network is involved: headers, preview and confirm are injected.

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.Event = browser.Event;
globalThis.File = browser.File;
globalThis.sessionStorage = browser.sessionStorage;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

const { createRoot } = await import("react-dom/client");
const { CSVImportStaleError, CSVImportConflictError } = await import("@/lib/api");
const { csvImportPendingKey, writePending } = await import("@/lib/csvImportPending");
const { CSVImportReview } = await import("./CSVImportReview");

let root;
let container;
let csvFile;

const fields = [
  { key: "company", label: "Company", required: true },
  { key: "role", label: "Role", required: true },
  { key: "status", label: "Stage" },
];

const serverHeaders = ["Company", "Role", "Stage"];
const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

function makeFile(text = "Company,Role,Stage\nAcme,Engineer,saved\n") {
  return new browser.File([text], "applications.csv", { type: "text/csv" });
}

function makePreview() {
  return {
    headers: serverHeaders,
    rows: [
      { rowIndex: 1, values: { company: "Acme", role: "Engineer", status: "saved" }, validationErrors: [], possibleMatches: [], matchKey: "" },
      { rowIndex: 2, values: { company: "Globex", role: "Designer", status: "applied" }, validationErrors: ["Applied on is not a valid date"], possibleMatches: [], matchKey: "" },
      {
        rowIndex: 3,
        values: { company: "Acme", role: "Engineer", status: "saved" },
        validationErrors: [],
        possibleMatches: [{ id: "existing-1", label: "Acme — Engineer (existing)" }],
        matchKey: "sha256:opaque-review-fingerprint",
      },
    ],
  };
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

function button(label) {
  return [...container.querySelectorAll("button")].find((item) => item.textContent.trim() === label);
}

function buttonMatching(pattern) {
  return [...container.querySelectorAll("button")].find((item) => pattern.test(item.textContent.trim()));
}

function setValue(element, value) {
  const prototype = element.tagName === "SELECT" ? browser.HTMLSelectElement.prototype : browser.HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value").set.call(element, value);
  element.dispatchEvent(new browser.Event("change", { bubbles: true }));
}

async function flush() {
  await act(async () => {});
}

async function render(props = {}) {
  const defaults = {
    fields,
    storageScope: "session-alice/owner-alice",
    initialFile: csvFile,
    onHeaders: async () => serverHeaders,
    onPreview: async () => makePreview(),
    onConfirm: async () => ({ createdRows: 1, skippedRows: 0 }),
  };
  await act(async () => root.render(<CSVImportReview {...defaults} {...props} />));
  await flush();
}

// Unmount and mount a fresh tree over the same storage to emulate a reload or
// a restored tab while keeping the session scope identical.
async function remount(props = {}) {
  await act(async () => root.unmount());
  container.remove();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await render(props);
}

function storedPending(scope = "session-alice/owner-alice") {
  const raw = globalThis.sessionStorage.getItem(csvImportPendingKey(scope));
  return raw ? JSON.parse(raw) : null;
}

async function mapRequiredFields() {
  await act(async () => {
    setValue(container.querySelector("#csv-map-company"), "0");
    setValue(container.querySelector("#csv-map-role"), "1");
  });
}

async function previewRows() {
  await act(async () => button("Preview every row").click());
  await flush();
}

beforeEach(() => {
  globalThis.sessionStorage.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  csvFile = makeFile();
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

test("setup controls are native, labelled and keyboard focusable", async () => {
  await render();
  const section = container.querySelector(".csv-import-review");
  expect(section.getAttribute("aria-labelledby")).toBe("csv-import-title");
  expect(section.getAttribute("aria-busy")).toBe("false");

  const file = container.querySelector("#csv-file");
  const delimiter = container.querySelector("#csv-delimiter");
  expect(file.tagName).toBe("INPUT");
  expect(file.type).toBe("file");
  expect(file.getAttribute("aria-describedby")).toBe("csv-import-help");
  expect(delimiter.tagName).toBe("SELECT");
  for (const control of [file, delimiter]) {
    expect(control.hasAttribute("disabled")).toBe(false);
    expect(Number(control.getAttribute("tabindex") ?? 0)).toBeGreaterThanOrEqual(0);
    expect(container.querySelector(`label[for="${control.id}"]`).textContent.trim().length).toBeGreaterThan(0);
  }

  for (const key of ["company", "role", "status"]) {
    const select = container.querySelector(`#csv-map-${key}`);
    expect(select.tagName).toBe("SELECT");
    expect(container.querySelector(`label[for="csv-map-${key}"]`).textContent.trim().length).toBeGreaterThan(0);
  }
  expect([...container.querySelector("#csv-map-company").options].map((option) => option.value)).toEqual(["", "0", "1", "2"]);
  expect(container.querySelector('label[for="csv-map-company"]').textContent).toMatch(/required/);
  expect(container.querySelector('label[for="csv-map-status"]').textContent).toMatch(/optional/);
  // Headers matching a field's name or label are preselected and can be undone.
  expect(["company", "role", "status"].map((key) => container.querySelector(`#csv-map-${key}`).value)).toEqual(["0", "1", "2"]);
  expect(button("Preview every row").disabled).toBe(false);
  await act(async () => setValue(container.querySelector("#csv-map-company"), ""));
  expect(button("Preview every row").disabled).toBe(true);
});

test("headers are read through the callback, not from a truncated local slice", async () => {
  const requests = [];
  const localFile = makeFile();
  Object.defineProperty(localFile, "slice", { value: () => { throw new Error("local file read is forbidden"); } });
  Object.defineProperty(localFile, "text", { value: () => { throw new Error("local file read is forbidden"); } });
  await render({
    initialFile: localFile,
    onHeaders: async (request) => { requests.push(request); return serverHeaders; },
  });

  expect(requests.length).toBe(1);
  expect(requests[0].file).toBe(localFile);
  expect(requests[0].delimiter).toBe(",");
  expect(container.querySelector("#csv-map-company")).not.toBeNull();
  expect(container.querySelector('[role="alert"]')).toBeNull();
});

test("column zero maps correctly and preview receives the exact file, delimiter and index mapping", async () => {
  const requests = [];
  const semicolonFile = makeFile("Company;Role;Stage\nAcme;Engineer;saved\n");
  await render({
    initialFile: semicolonFile,
    initialDelimiter: ";",
    onPreview: async (request) => { requests.push(request); return makePreview(); },
  });
  await mapRequiredFields();
  await act(async () => setValue(container.querySelector("#csv-map-status"), "2"));
  expect(button("Preview every row").disabled).toBe(false);
  await previewRows();

  expect(requests.length).toBe(1);
  expect(requests[0].file).toBe(semicolonFile);
  expect(requests[0].delimiter).toBe(";");
  expect(requests[0].mapping).toEqual({ company: 0, role: 1, status: 2 });
  expect(container.textContent).toContain("3 rows · 2 valid · 1 with errors");
});

test("duplicate header names stay distinguishable by their column index", async () => {
  const requests = [];
  await render({
    onHeaders: async () => ["Name", "Name", "Stage"],
    onPreview: async (request) => { requests.push(request); return makePreview(); },
  });
  const options = [...container.querySelector("#csv-map-company").options].map((option) => [option.value, option.textContent]);
  expect(options).toEqual([
    ["", "Not mapped"],
    ["0", "Column 1: Name"],
    ["1", "Column 2: Name"],
    ["2", "Column 3: Stage"],
  ]);

  await act(async () => {
    setValue(container.querySelector("#csv-map-company"), "1");
    setValue(container.querySelector("#csv-map-role"), "0");
  });
  await previewRows();
  expect(requests[0].mapping).toEqual({ company: 1, role: 0, status: 2 });
});

test("header failures are announced, guess nothing, and retry repeats the same request", async () => {
  const requests = [];
  let attempt = 0;
  await render({
    onHeaders: async (request) => {
      requests.push(request);
      attempt += 1;
      if (attempt === 1) throw new Error("invalid CSV");
      return serverHeaders;
    },
  });

  expect(container.querySelector('[role="alert"]').textContent).toContain("invalid CSV");
  expect(container.querySelector("#csv-map-company")).toBeNull();
  expect(button("Preview every row")).toBeUndefined();

  await act(async () => button("Try reading the file again").click());
  await flush();
  expect(requests.length).toBe(2);
  expect(requests[1]).toEqual(requests[0]);
  expect(container.querySelector("#csv-map-company")).not.toBeNull();
});

test("empty header lists are reported instead of inventing columns", async () => {
  await render({ onHeaders: async () => [] });
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/no column headers/i);
  expect(container.querySelector("#csv-map-company")).toBeNull();
});

test("header discovery announces loading and marks the region busy", async () => {
  const pending = deferred();
  await render({ onHeaders: () => pending.promise });
  expect(container.querySelector(".csv-import-review").getAttribute("aria-busy")).toBe("true");
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Reading column names/);
  expect(container.querySelector("#csv-map-company")).toBeNull();

  await act(async () => pending.resolve(serverHeaders));
  await flush();
  expect(container.querySelector(".csv-import-review").getAttribute("aria-busy")).toBe("false");
  expect(container.querySelector("#csv-map-company")).not.toBeNull();
});

test("every row is previewed; invalid rows show errors and cannot be selected", async () => {
  await render();
  await mapRequiredFields();
  await previewRows();

  const rows = [...container.querySelectorAll(".csv-preview-table tbody tr")];
  expect(rows.length).toBe(3);
  expect(rows[1].textContent).toContain("Applied on is not a valid date");
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());
  expect(rows[2].textContent).toContain("Acme — Engineer (existing)");

  const checkboxes = [...container.querySelectorAll('.csv-preview-table input[type="checkbox"]')];
  expect(checkboxes[1].disabled).toBe(true);
  expect(checkboxes[0].disabled).toBe(false);
  expect(checkboxes[0].getAttribute("aria-label")).toBe("Import row 1");

  await act(async () => checkboxes[0].click());
  expect(checkboxes[0].checked).toBe(true);
  expect(button("Import 1 selected row").disabled).toBe(false);
});

test("a flagged row needs explicit acknowledgement before it can be imported", async () => {
  const confirmPayloads = [];
  await render({ onConfirm: async (payload) => { confirmPayloads.push(payload); return { createdRows: 2, skippedRows: 0 }; } });
  await mapRequiredFields();
  await previewRows();

  await act(async () => button("Select all valid rows").click());
  expect(button("Import 2 selected rows").disabled).toBe(true);
  expect(container.textContent).toMatch(/Review the possible matches for row\(s\) 3/i);

  const review = buttonMatching(/Review 1 possible match for row 3/);
  expect(review.getAttribute("aria-expanded")).toBe("false");
  await act(async () => review.click());
  const group = container.querySelector('[role="group"][aria-label="Possible matches for row 3"]');
  expect(group).not.toBeNull();
  expect(group.textContent).toContain("Nothing here overwrites an existing application");
  const keep = container.querySelector("#csv-keep-3");
  expect(container.querySelector('label[for="csv-keep-3"]').textContent).toMatch(/Keep this row/);
  expect(container.querySelector('label[for="csv-skip-3"]').textContent).toMatch(/Skip this row/);

  await act(async () => keep.click());
  expect(button("Import 2 selected rows").disabled).toBe(false);
  await act(async () => button("Import 2 selected rows").click());
  await flush();

  expect(confirmPayloads.length).toBe(1);
  expect(confirmPayloads[0].selectedRows).toEqual([1, 3]);
  expect(confirmPayloads[0].mapping).toEqual({ company: 0, role: 1, status: 2 });
  expect(confirmPayloads[0].duplicateAcknowledgements).toEqual({
    3: { decision: "keep", matchKey: "sha256:opaque-review-fingerprint" },
  });
  expect(confirmPayloads[0].operationId).toMatch(uuidPattern);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
});

test("choosing skip removes the flagged row from the selection", async () => {
  await render();
  await mapRequiredFields();
  await previewRows();
  await act(async () => button("Select all valid rows").click());
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());

  await act(async () => container.querySelector("#csv-skip-3").click());
  expect(container.querySelector("#csv-row-3").checked).toBe(false);
  expect(button("Import 1 selected row").disabled).toBe(false);
  expect(container.textContent).toContain("Skipped");
});

test("confirm failure is announced and retry repeats the identical payload and operation id", async () => {
  const payloads = [];
  let attempt = 0;
  await render({
    onConfirm: async (payload) => {
      payloads.push(payload);
      attempt += 1;
      if (attempt === 1) throw new Error("Import failed before any row was created");
      return { createdRows: 1, skippedRows: 0 };
    },
  });
  await mapRequiredFields();
  await previewRows();
  await act(async () => button("Select all valid rows").click());
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());
  await act(async () => container.querySelector("#csv-keep-3").click());
  await act(async () => button("Import 2 selected rows").click());
  await flush();

  expect(container.querySelector('[role="alert"]').textContent).toContain("Import failed before any row was created");
  const retry = button("Retry this import");
  expect(retry).not.toBeNull();
  await act(async () => retry.click());
  await flush();

  expect(payloads.length).toBe(2);
  expect(payloads[0].operationId).toMatch(uuidPattern);
  expect(payloads[1]).toEqual(payloads[0]);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
});

test("confirm refuses to run when the browser cannot mint a secure operation id", async () => {
  const confirmCalls = [];
  const originalCrypto = globalThis.crypto;
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, "crypto");
  const stub = Object.create(originalCrypto);
  Object.defineProperty(stub, "randomUUID", { value: undefined, configurable: true });
  Object.defineProperty(globalThis, "crypto", { value: stub, configurable: true, writable: true });
  try {
    await render({ onConfirm: async (payload) => { confirmCalls.push(payload); return { createdRows: 1, skippedRows: 0 }; } });
    await mapRequiredFields();
    await previewRows();
    await act(async () => container.querySelector("#csv-row-1").click());
    await act(async () => button("Import 1 selected row").click());
    await flush();

    expect(confirmCalls.length).toBe(0);
    expect(container.querySelector('[role="alert"]').textContent).toMatch(/secure import ID/i);
    expect(button("Retry this import")).toBeUndefined();
  } finally {
    Object.defineProperty(globalThis, "crypto", descriptor);
  }
});

test("preview failure offers a retry with the same request", async () => {
  const requests = [];
  let attempt = 0;
  await render({
    onPreview: async (request) => {
      requests.push(request);
      attempt += 1;
      if (attempt === 1) throw new Error("Preview unavailable");
      return makePreview();
    },
  });
  await mapRequiredFields();
  await previewRows();

  expect(container.querySelector('[role="alert"]').textContent).toContain("Preview unavailable");
  await act(async () => button("Try preview again").click());
  await flush();

  expect(requests.length).toBe(2);
  expect(requests[1]).toEqual(requests[0]);
  expect(container.querySelectorAll(".csv-preview-table tbody tr").length).toBe(3);
});

test("loading states announce themselves and mark the region busy", async () => {
  const pending = deferred();
  await render({ onPreview: () => pending.promise });
  await mapRequiredFields();
  await act(async () => button("Preview every row").click());

  expect(container.querySelector(".csv-import-review").getAttribute("aria-busy")).toBe("true");
  expect(container.querySelector('[role="status"]').textContent).toMatch(/Reading and checking every CSV row/);
  expect(button("Preview every row")).toBeUndefined();

  await act(async () => pending.resolve(makePreview()));
  await flush();
  expect(container.querySelector(".csv-import-review").getAttribute("aria-busy")).toBe("false");
  expect(container.querySelectorAll(".csv-preview-table tbody tr").length).toBe(3);
});

test("a changed server match key invalidates an earlier acknowledgement", async () => {
  const sharedPreview = makePreview();
  await render({ onPreview: async () => sharedPreview });
  await mapRequiredFields();
  await previewRows();
  await act(async () => button("Select all valid rows").click());
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());
  await act(async () => container.querySelector("#csv-keep-3").click());
  expect(button("Import 2 selected rows").disabled).toBe(false);

  sharedPreview.rows[2].matchKey = "sha256:a-different-fingerprint";
  sharedPreview.rows[2].possibleMatches = [{ id: "existing-2", label: "A different existing application" }];
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());
  expect(button("Import 2 selected rows").disabled).toBe(true);
  expect(container.textContent).toMatch(/Review the possible matches for row\(s\) 3/i);
});

test("file and delimiter changes notify the caller and reset stale review state", async () => {
  const changes = [];
  const headerRequests = [];
  await render({
    onDelimiterChange: (value) => changes.push(["delimiter", value]),
    onFileChange: (value) => changes.push(["file", value]),
    onHeaders: async (request) => { headerRequests.push(request); return serverHeaders; },
  });
  await mapRequiredFields();
  await previewRows();
  expect(container.querySelectorAll(".csv-preview-table tbody tr").length).toBe(3);

  await act(async () => setValue(container.querySelector("#csv-delimiter"), "|"));
  await flush();
  expect(changes).toEqual([["delimiter", "|"]]);
  expect(headerRequests.length).toBe(2);
  expect(headerRequests[1].delimiter).toBe("|");
  expect(container.querySelector(".csv-preview-table")).toBeNull();
  // The new headers are read and matched again; nothing from the old preview stays.
  expect(button("Preview every row").disabled).toBe(false);

  const replacement = makeFile("Company|Role\nGlobex|Designer\n");
  const input = container.querySelector("#csv-file");
  await act(async () => {
    Object.defineProperty(input, "files", { value: [replacement], configurable: true });
    input.dispatchEvent(new browser.Event("change", { bubbles: true }));
  });
  await flush();
  expect(changes.at(-1)).toEqual(["file", replacement]);
  expect(headerRequests.at(-1).file).toBe(replacement);
  expect([...container.querySelector("#csv-delimiter").options].map((option) => option.value)).toContain("|");
});

test("a stale review is discarded so a fresh preview must be confirmed with a new operation id", async () => {
  const payloads = [];
  const previewRequests = [];
  let attempt = 0;
  await render({
    onPreview: async (request) => { previewRequests.push(request); return makePreview(); },
    onConfirm: async (payload) => {
      payloads.push(payload);
      attempt += 1;
      if (attempt === 1) throw new CSVImportStaleError();
      return { createdRows: 1, skippedRows: 0 };
    },
  });
  await mapRequiredFields();
  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/Preview this file again/i);
  expect(container.querySelector(".csv-preview-table")).toBeNull();
  expect(button("Retry this import")).toBeUndefined();
  expect(button("Preview every row")).not.toBeUndefined();

  await previewRows();
  expect(previewRequests.length).toBe(2);
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();

  expect(payloads.length).toBe(2);
  expect(payloads[1].operationId).toMatch(uuidPattern);
  expect(payloads[1].operationId).not.toBe(payloads[0].operationId);
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
});

test("start over clears the preview so the next confirmation gets a fresh operation id", async () => {
  const payloads = [];
  const mappingChanges = [];
  await render({
    onConfirm: async (payload) => { payloads.push(payload); return { createdRows: 1, skippedRows: 0 }; },
    onMappingChange: (value) => mappingChanges.push(value),
  });
  await mapRequiredFields();
  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();

  await act(async () => button("Import another file").click());
  await flush();
  expect(container.querySelector("#csv-file").files.length).toBe(0);
  expect(container.querySelector(".csv-preview-table")).toBeNull();
  expect(mappingChanges.at(-1)).toEqual({});

  const input = container.querySelector("#csv-file");
  await act(async () => {
    Object.defineProperty(input, "files", { value: [csvFile], configurable: true });
    input.dispatchEvent(new browser.Event("change", { bubbles: true }));
  });
  await flush();
  await mapRequiredFields();
  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();

  expect(payloads.length).toBe(2);
  expect(payloads[0].operationId).toMatch(uuidPattern);
  expect(payloads[1].operationId).toMatch(uuidPattern);
  expect(payloads[1].operationId).not.toBe(payloads[0].operationId);
});

function assertSamePayload(actual, expected) {
  expect(actual.operationId).toBe(expected.operationId);
  expect(actual.delimiter).toBe(expected.delimiter);
  expect(actual.mapping).toEqual(expected.mapping);
  expect(actual.selectedRows).toEqual(expected.selectedRows);
  expect(actual.duplicateAcknowledgements).toEqual(expected.duplicateAcknowledgements);
}

function makeRecord(scope, overrides = {}) {
  return {
    version: 1,
    scope,
    savedAt: Date.now(),
    operationId: "op-saved",
    delimiter: ",",
    content: "company,role,status\nAcme,Engineer,saved\n",
    fileName: "applications.csv",
    fileType: "text/csv",
    mapping: { company: 0, role: 1 },
    selectedRows: [1],
    acknowledgements: {},
    ...overrides,
  };
}

test("a pending confirm is saved before dispatch and resumes with the exact id and payload after a lost response", async () => {
  const firstGate = deferred();
  const confirmations = [];
  await render({
    onConfirm: async (payload) => { confirmations.push(payload); return firstGate.promise; },
  });
  await mapRequiredFields();
  await previewRows();
  await act(async () => button("Select all valid rows").click());
  await act(async () => buttonMatching(/Review 1 possible match for row 3/).click());
  await act(async () => container.querySelector("#csv-keep-3").click());
  await act(async () => button("Import 2 selected rows").click());

  expect(confirmations.length).toBe(1);
  const saved = storedPending();
  expect(saved).not.toBeNull();
  expect(saved.operationId).toBe(confirmations[0].operationId);
  expect(saved.operationId).toMatch(uuidPattern);
  expect(saved.content).toBe(await csvFile.text());
  expect(saved.mapping).toEqual({ company: 0, role: 1, status: 2 });
  expect(saved.selectedRows).toEqual([1, 3]);
  expect(saved.acknowledgements).toEqual({ 3: { decision: "keep", matchKey: "sha256:opaque-review-fingerprint" } });

  await act(async () => firstGate.reject(new Error("The network timed out")));
  await flush();
  expect(container.querySelector('[role="alert"]').textContent).toContain("timed out");
  expect(storedPending()).not.toBeNull();

  const resumeGate = deferred();
  await remount({
    initialFile: null,
    onConfirm: async (payload) => { confirmations.push(payload); return resumeGate.promise; },
  });
  expect(button("Resume this import")).not.toBeNull();
  expect(container.querySelector("#csv-file")).toBeNull();
  await act(async () => button("Resume this import").click());
  expect(confirmations.length).toBe(2);
  assertSamePayload(confirmations[1], confirmations[0]);
  expect(await confirmations[1].file.text()).toBe(await confirmations[0].file.text());
  await act(async () => resumeGate.resolve({ createdRows: 2, skippedRows: 0 }));
  await flush();
  expect(container.querySelector(".success-message").textContent).toMatch(/Import complete/);
  expect(storedPending()).toBeNull();
});

test("pending imports are isolated to the authenticated session scope", async () => {
  const scopeA = "session-alice/owner-alice";
  const scopeB = "session-bob/owner-bob";
  const record = makeRecord(scopeA, { operationId: "alice-op", selectedRows: [2] });
  expect(writePending(record)).toBe(true);

  await render({ storageScope: scopeB, initialFile: null });
  expect(button("Resume this import")).toBeUndefined();
  expect(container.querySelector("#csv-file")).not.toBeNull();
  expect(storedPending(scopeA)).toEqual(record);
  expect(storedPending(scopeB)).toBeNull();
});

test("a storage quota failure refuses to submit instead of losing the operation", async () => {
  const confirmations = [];
  const originalSetItem = globalThis.sessionStorage.setItem;
  Object.defineProperty(globalThis.sessionStorage, "setItem", {
    value: () => { throw new Error("QuotaExceededError"); },
    configurable: true,
    writable: true,
  });
  try {
    await render({ onConfirm: async (payload) => { confirmations.push(payload); return { createdRows: 1, skippedRows: 0 }; } });
    await mapRequiredFields();
    await previewRows();
    await act(async () => container.querySelector("#csv-row-1").click());
    await act(async () => button("Import 1 selected row").click());
    await flush();

    expect(confirmations.length).toBe(0);
    expect(container.querySelector('[role="alert"]').textContent).toMatch(/could not save/i);
    expect(storedPending()).toBeNull();
  } finally {
    Object.defineProperty(globalThis.sessionStorage, "setItem", {
      value: originalSetItem, configurable: true, writable: true,
    });
  }
});

test("a saved import older than seven days is discarded instead of resumed", async () => {
  const scope = "session-old/owner-old";
  const record = makeRecord(scope, { savedAt: Date.now() - 8 * 24 * 60 * 60 * 1000 });
  expect(writePending(record)).toBe(true);

  await render({ storageScope: scope, initialFile: null });
  expect(button("Resume this import")).toBeUndefined();
  expect(storedPending(scope)).toBeNull();
  expect(container.textContent).toMatch(/seven days/i);

  const fresh = makeRecord(scope, { savedAt: Date.now() - 6 * 24 * 60 * 60 * 1000 });
  expect(writePending(fresh)).toBe(true);
  await remount({ storageScope: scope, initialFile: null });
  expect(button("Resume this import")).not.toBeNull();
});

test("an operation_conflict clears the saved import and requires a fresh preview", async () => {
  const confirmations = [];
  let attempt = 0;
  await render({
    onConfirm: async (payload) => {
      confirmations.push(payload);
      attempt += 1;
      if (attempt === 1) throw new CSVImportConflictError();
      return { createdRows: 1, skippedRows: 0 };
    },
  });
  await mapRequiredFields();
  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();

  expect(container.querySelector('[role="alert"]').textContent).toMatch(/different data/i);
  expect(storedPending()).toBeNull();
  expect(button("Retry this import")).toBeUndefined();
  expect(container.querySelector(".csv-preview-table")).toBeNull();
  expect(button("Preview every row")).not.toBeUndefined();

  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await flush();
  expect(confirmations.length).toBe(2);
  expect(confirmations[1].operationId).not.toBe(confirmations[0].operationId);
  expect(container.querySelector(".success-message")).not.toBeNull();
});

test("an unknown outcome disables a second import until it is explicitly resolved", async () => {
  const gate = deferred();
  await render({ onConfirm: () => gate.promise });
  await mapRequiredFields();
  await previewRows();
  await act(async () => container.querySelector("#csv-row-1").click());
  await act(async () => button("Import 1 selected row").click());
  await act(async () => gate.reject(new Error("Failed to fetch")));
  await flush();

  const importButton = buttonMatching(/Import 1 selected row/);
  expect(importButton.disabled).toBe(true);
  expect(importButton.hasAttribute("aria-pressed")).toBe(false);
  const describedBy = importButton.getAttribute("aria-describedby");
  expect(describedBy).toBeTruthy();
  expect(document.getElementById(describedBy).textContent).toMatch(/still waiting/i);

  await act(async () => button("Discard this import").click());
  expect(storedPending()).toBeNull();
  expect(buttonMatching(/Import 1 selected row/).disabled).toBe(false);
});

test("a restored import can be explicitly discarded without sending a request", async () => {
  const confirmations = [];
  const scope = "session-carol/owner-carol";
  expect(writePending(makeRecord(scope))).toBe(true);
  await render({
    storageScope: scope,
    initialFile: null,
    onConfirm: async (payload) => { confirmations.push(payload); return { createdRows: 1, skippedRows: 0 }; },
  });
  expect(button("Resume this import")).not.toBeNull();
  await act(async () => button("Discard this import").click());
  expect(storedPending(scope)).toBeNull();
  expect(container.querySelector("#csv-file")).not.toBeNull();
  expect(confirmations.length).toBe(0);
});
