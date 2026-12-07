// Durable replay state for one unconfirmed CSV import.
//
// The server keeps an operation id for 7 days so a lost response can be replayed
// with the exact same payload. The browser keeps its copy in sessionStorage,
// keyed by the signed-in session/owner: a different account in the same tab can
// never read it, closing the tab discards it, and no token is ever stored.
// Only CSV content and the reviewer's explicit decisions are kept, because the
// exact bytes are needed to replay the operation safely.

export type CSVImportPendingDecision = "keep" | "skip";

export interface CSVImportPendingRecord {
  version: 1;
  scope: string;
  savedAt: number;
  operationId: string;
  delimiter: string;
  content: string;
  fileName: string;
  fileType: string;
  /** Preserves the exact File passed to onConfirm, not just its content. */
  lastModified?: number;
  mapping: Record<string, number>;
  selectedRows: number[];
  acknowledgements: Record<number, { decision: CSVImportPendingDecision; matchKey: string }>;
}

export const CSV_IMPORT_RETRY_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;

const KEY_PREFIX = "hireloop:csv-import:pending:v1:";

export function csvImportPendingKey(scope: string): string {
  return `${KEY_PREFIX}${scope}`;
}

function storage(): Storage | null {
  try {
    return globalThis.sessionStorage ?? null;
  } catch {
    // Accessing sessionStorage throws in privacy modes and sandboxed frames.
    return null;
  }
}

function isRecord(value: unknown, scope: string): value is CSVImportPendingRecord {
  if (!value || typeof value !== "object") return false;
  const record = value as Partial<CSVImportPendingRecord>;
  if (record.version !== 1 || record.scope !== scope) return false;
  if (typeof record.savedAt !== "number" || !Number.isFinite(record.savedAt)) return false;
  if (typeof record.operationId !== "string" || !record.operationId) return false;
  if (typeof record.delimiter !== "string" || typeof record.content !== "string") return false;
  if (typeof record.fileName !== "string" || typeof record.fileType !== "string") return false;
  if (record.lastModified !== undefined && (typeof record.lastModified !== "number" || !Number.isFinite(record.lastModified))) return false;
  if (!record.mapping || typeof record.mapping !== "object" || Array.isArray(record.mapping)) return false;
  if (!Object.values(record.mapping).every((index) => typeof index === "number" && Number.isInteger(index))) return false;
  if (!Array.isArray(record.selectedRows) || !record.selectedRows.every((row) => typeof row === "number")) return false;
  if (!record.acknowledgements || typeof record.acknowledgements !== "object" || Array.isArray(record.acknowledgements)) return false;
  return Object.values(record.acknowledgements).every((ack) => (
    !!ack && typeof ack === "object"
    && (ack.decision === "keep" || ack.decision === "skip")
    && typeof ack.matchKey === "string"
  ));
}

export type PendingRead = {
  record: CSVImportPendingRecord | null;
  outcome: "missing" | "ready" | "expired" | "invalid" | "unavailable";
};

export function readPending(scope: string): PendingRead {
  if (!scope) return { record: null, outcome: "unavailable" };
  const store = storage();
  if (!store) return { record: null, outcome: "unavailable" };
  let raw: string | null;
  try {
    raw = store.getItem(csvImportPendingKey(scope));
  } catch {
    return { record: null, outcome: "unavailable" };
  }
  if (raw === null) return { record: null, outcome: "missing" };
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    clearPending(scope);
    return { record: null, outcome: "invalid" };
  }
  if (!isRecord(parsed, scope)) {
    clearPending(scope);
    return { record: null, outcome: "invalid" };
  }
  if (Date.now() - parsed.savedAt > CSV_IMPORT_RETRY_WINDOW_MS) {
    clearPending(scope);
    return { record: null, outcome: "expired" };
  }
  return { record: parsed, outcome: "ready" };
}

/** Writes before dispatch and returns false when the replay state was not saved. */
export function writePending(record: CSVImportPendingRecord): boolean {
  if (!record.scope) return false;
  const store = storage();
  if (!store) return false;
  let serialised: string;
  try {
    serialised = JSON.stringify(record);
    store.setItem(csvImportPendingKey(record.scope), serialised);
  } catch {
    return false;
  }
  try {
    // Verify the write rather than trusting a silent quota failure.
    if (store.getItem(csvImportPendingKey(record.scope)) !== serialised) {
      store.removeItem(csvImportPendingKey(record.scope));
      return false;
    }
  } catch {
    return false;
  }
  return true;
}

export function clearPending(scope: string): void {
  if (!scope) return;
  try {
    storage()?.removeItem(csvImportPendingKey(scope));
  } catch {
    // Nothing useful to do: the stored copy stays scope-isolated and expires.
  }
}

/** Rebuild the exact File the reviewer saw; never fetched from another source. */
export function pendingFile(record: CSVImportPendingRecord): File {
  return new File([record.content], record.fileName || "import.csv", {
    type: record.fileType || "text/csv",
    ...(record.lastModified === undefined ? {} : { lastModified: record.lastModified }),
  });
}
