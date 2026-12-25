"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import type { ChangeEvent } from "react";
import { isCSVImportConflictError, isCSVImportRejectedError, isCSVImportStaleError } from "@/lib/api";
import {
  clearPending, pendingFile, readPending, writePending,
} from "@/lib/csvImportPending";
import type { CSVImportPendingRecord } from "@/lib/csvImportPending";

export type CSVDelimiter = "," | ";" | "\t" | "|";

export interface CSVImportDelimiter {
  value: CSVDelimiter;
  label: string;
}

export interface CSVImportField {
  key: string;
  label: string;
  required?: boolean;
}

export interface CSVPossibleMatch {
  /** Opaque identifier of a possible existing record. Never used to overwrite it. */
  id: string;
  /** Human-readable summary shown to the reviewer. */
  label: string;
}

export interface CSVImportRow {
  /** 1-based CSV data row number (the header is not a data row). */
  rowIndex: number;
  values: Record<string, string>;
  validationErrors: string[];
  possibleMatches: CSVPossibleMatch[];
  /** Opaque fingerprint from the server preview; never derived from match IDs. */
  matchKey: string;
}

export interface CSVImportPreview {
  headers: string[];
  /** Every parsed row, including rows with validation errors and flagged rows. */
  rows: CSVImportRow[];
}

export interface CSVImportHeadersRequest {
  file: File;
  delimiter: CSVDelimiter;
}

export interface CSVImportPreviewRequest {
  file: File;
  delimiter: CSVDelimiter;
  /** Arbitrary target field key -> zero-based CSV column index. */
  mapping: Record<string, number>;
}

export type CSVRowDecision = "keep" | "skip";

export interface CSVImportAcknowledgement {
  decision: CSVRowDecision;
  /** Exact fingerprint supplied by the preview for the matches the reviewer saw. */
  matchKey: string;
}

export interface CSVImportConfirmPayload {
  /** Fresh for each intentional confirmation; reused verbatim on retry. */
  operationId: string;
  file: File;
  delimiter: CSVDelimiter;
  mapping: Record<string, number>;
  selectedRows: number[];
  duplicateAcknowledgements: Record<number, CSVImportAcknowledgement>;
}

export interface CSVImportResult {
  createdRows: number;
  skippedRows: number;
  errors?: string[];
}

export interface CSVImportReviewProps {
  /** Arbitrary target fields. Only these keys are ever mapped or sent back. */
  fields: CSVImportField[];
  /** Session/owner scope for replay state. Empty means no state may be saved. */
  storageScope: string;
  initialFile?: File | null;
  initialDelimiter?: CSVDelimiter;
  delimiters?: CSVImportDelimiter[];
  /**
   * Reads column names through the server. The caller POSTs to
   * POST /api/applications/csv/headers with `{ delimiter, content: await file.text() }`
   * and returns `data.headers`. The component never parses or truncates the file itself.
   */
  onHeaders: (request: CSVImportHeadersRequest) => Promise<string[]>;
  onFileChange?: (file: File | null) => void;
  onDelimiterChange?: (delimiter: CSVDelimiter) => void;
  onMappingChange?: (mapping: Record<string, number>) => void;
  onPreview: (request: CSVImportPreviewRequest) => Promise<CSVImportPreview>;
  onConfirm: (payload: CSVImportConfirmPayload) => Promise<CSVImportResult>;
  onCancel?: () => void;
}

type Phase = "idle" | "headers" | "mapping" | "previewing" | "review" | "confirming" | "confirmed";
type ErrorScope = "headers" | "preview" | "confirm";

// Preselects columns whose header is the field's name or label, ignoring case,
// punctuation and any hint in brackets. The reviewer can change every one.
function matchHeaders(fields: CSVImportField[], headers: string[]): Record<string, number> {
  const plain = (value: string) => value.replace(/\(.*?\)/g, "").toLowerCase().replace(/[^a-z0-9]/g, "");
  const names = headers.map(plain);
  const found: Record<string, number> = {};
  for (const field of fields) {
    const index = names.findIndex((name) => name !== "" && (name === plain(field.key) || name === plain(field.label)));
    if (index >= 0 && !Object.values(found).includes(index)) found[field.key] = index;
  }
  return found;
}

interface ImportError {
  scope: ErrorScope;
  message: string;
}

const DEFAULT_DELIMITERS: CSVImportDelimiter[] = [
  { value: ",", label: "Comma (,)" },
  { value: ";", label: "Semicolon (;)" },
  { value: "\t", label: "Tab" },
  { value: "|", label: "Pipe (|)" },
];

/** Returns null when the browser cannot mint a secure operation identifier. */
function newOperationId(): string | null {
  return typeof globalThis.crypto?.randomUUID === "function" ? globalThis.crypto.randomUUID() : null;
}

function messageOf(caught: unknown, fallback: string): string {
  return caught instanceof Error && caught.message ? caught.message : fallback;
}

function payloadFromRecord(record: CSVImportPendingRecord): CSVImportConfirmPayload | null {
  try {
    return {
      operationId: record.operationId,
      file: pendingFile(record),
      delimiter: record.delimiter as CSVDelimiter,
      mapping: { ...record.mapping },
      selectedRows: [...record.selectedRows],
      duplicateAcknowledgements: Object.fromEntries(
        Object.entries(record.acknowledgements).map(([row, acknowledgement]) => [
          Number(row), { decision: acknowledgement.decision, matchKey: acknowledgement.matchKey },
        ]),
      ),
    };
  } catch {
    return null;
  }
}

/**
 * Accessible, self-contained review step for a bounded CSV import.
 *
 * The component owns file/delimiter/mapping/selection state but delegates all
 * data access to `onHeaders`, `onPreview` and `onConfirm`. It never merges,
 * overwrites or invents a backend response: possible matches are only shown to
 * the reviewer, and each flagged row must be explicitly kept or skipped before
 * confirmation. Match fingerprints come from the server preview and are sent
 * back verbatim. A confirm is saved before dispatch so a lost response can be
 * replayed with the same operation id and the same bytes after a reload.
 */
export function CSVImportReview({
  fields,
  storageScope,
  initialFile = null,
  initialDelimiter = ",",
  delimiters = DEFAULT_DELIMITERS,
  onHeaders,
  onFileChange,
  onDelimiterChange,
  onMappingChange,
  onPreview,
  onConfirm,
  onCancel,
}: CSVImportReviewProps) {
  const [file, setFile] = useState<File | null>(initialFile);
  const [delimiter, setDelimiter] = useState<CSVDelimiter>(initialDelimiter);
  const [headers, setHeaders] = useState<string[]>([]);
  const [mapping, setMapping] = useState<Record<string, number>>({});
  const [phase, setPhase] = useState<Phase>(initialFile ? "headers" : "idle");
  const [error, setError] = useState<ImportError | null>(null);
  const [headerAttempt, setHeaderAttempt] = useState(0);
  const [preview, setPreview] = useState<CSVImportPreview | null>(null);
  const [selected, setSelected] = useState<Set<number>>(new Set());
  const [acknowledgements, setAcknowledgements] = useState<Record<number, CSVImportAcknowledgement>>({});
  const [openReview, setOpenReview] = useState<number | null>(null);
  const [result, setResult] = useState<CSVImportResult | null>(null);
  // Read replay state once on mount (lazily, so no effect has to set state).
  // The read is scoped to this session/owner, never another account in the tab.
  // An unresolved operation locks the review: its saved payload, not any newer
  // selection, is the one that may still be replayed on the server.
  const [recovery] = useState(() => readPending(storageScope));
  const [pending, setPending] = useState<CSVImportPendingRecord | null>(recovery.record);
  const [restoredPending, setRestoredPending] = useState(recovery.record !== null);
  const [notice, setNotice] = useState(() => (
    recovery.outcome === "expired"
      ? "A saved import was older than seven days and was cleared. Preview the file again to import."
      : recovery.outcome === "invalid"
        ? "A saved import could not be read and was cleared. Preview the file again to import."
        : ""
  ));
  const operationId = useRef<string | null>(null);
  const lastHeadersRequest = useRef<CSVImportHeadersRequest | null>(null);
  const lastPreviewRequest = useRef<CSVImportPreviewRequest | null>(null);
  const headersCallback = useRef(onHeaders);
  useEffect(() => { headersCallback.current = onHeaders; }, [onHeaders]);
  const fieldsRef = useRef(fields);
  useEffect(() => { fieldsRef.current = fields; }, [fields]);

  const busy = phase === "headers" || phase === "previewing" || phase === "confirming";
  const locked = pending !== null && phase !== "confirmed";
  const lockedRef = useRef(locked);
  useEffect(() => { lockedRef.current = locked; }, [locked]);
  const missingRequired = fields.filter((field) => field.required && mapping[field.key] === undefined);

  // Header discovery is the only asynchronous effect; all synchronous resets
  // happen in the event handlers that change the file or delimiter. The initial
  // phase already starts at "headers" when a file is supplied.
  useEffect(() => {
    if (!file || lockedRef.current) return;
    let cancelled = false;
    const request: CSVImportHeadersRequest = { file, delimiter };
    lastHeadersRequest.current = request;
    Promise.resolve()
      .then(() => headersCallback.current(request))
      .then((nextHeaders) => {
        if (cancelled) return;
        if (!Array.isArray(nextHeaders) || nextHeaders.length === 0) {
          setError({ scope: "headers", message: "This file has no column headers. Check the file and try again." });
          setPhase("idle");
          return;
        }
        setHeaders(nextHeaders);
        setMapping((current) => (Object.keys(current).length ? current : matchHeaders(fieldsRef.current, nextHeaders)));
        setPhase("mapping");
      })
      .catch((caught) => {
        if (cancelled) return;
        setError({
          scope: "headers",
          message: messageOf(caught, "We could not read the column names from this file. Choose another CSV file."),
        });
        setPhase("idle");
      });
    return () => { cancelled = true; };
  }, [file, delimiter, headerAttempt]);

  const flaggedSelectedRows = useMemo(
    () => preview?.rows.filter((row) => selected.has(row.rowIndex) && row.possibleMatches.length > 0) ?? [],
    [preview, selected],
  );

  const unresolvedRows = flaggedSelectedRows.filter((row) => {
    const acknowledgement = acknowledgements[row.rowIndex];
    return !acknowledgement
      || acknowledgement.decision !== "keep"
      || acknowledgement.matchKey !== row.matchKey;
  });

  const validRows = preview?.rows.filter((row) => row.validationErrors.length === 0) ?? [];
  const invalidCount = preview ? preview.rows.length - validRows.length : 0;

  function invalidateConfirm() {
    operationId.current = null;
    setError((current) => (current?.scope === "confirm" ? null : current));
  }

  function acknowledge(row: CSVImportRow, decision: CSVRowDecision) {
    if (locked) return;
    setAcknowledgements((current) => ({
      ...current,
      [row.rowIndex]: { decision, matchKey: row.matchKey },
    }));
    if (decision === "skip") {
      setSelected((current) => {
        const next = new Set(current);
        next.delete(row.rowIndex);
        return next;
      });
    }
    invalidateConfirm();
  }

  function isAcknowledged(row: CSVImportRow, decision: CSVRowDecision): boolean {
    const acknowledgement = acknowledgements[row.rowIndex];
    return Boolean(
      acknowledgement
      && acknowledgement.decision === decision
      && acknowledgement.matchKey === row.matchKey,
    );
  }

  function clearReviewState() {
    setPreview(null);
    setSelected(new Set());
    setAcknowledgements({});
    setOpenReview(null);
    setResult(null);
    setError(null);
    operationId.current = null;
    lastPreviewRequest.current = null;
  }

  function clearSourceState() {
    setHeaders([]);
    setMapping({});
    onMappingChange?.({});
    setPhase("headers");
    clearReviewState();
  }

  function changeFile(event: ChangeEvent<HTMLInputElement>) {
    if (locked) return;
    const next = event.target.files?.[0] ?? null;
    setFile(next);
    onFileChange?.(next);
    clearSourceState();
  }

  function changeDelimiter(value: CSVDelimiter) {
    if (locked) return;
    setDelimiter(value);
    onDelimiterChange?.(value);
    clearSourceState();
  }

  function changeMapping(fieldKey: string, value: string) {
    if (locked) return;
    const next = { ...mapping };
    if (value === "") delete next[fieldKey];
    else next[fieldKey] = Number(value);
    setMapping(next);
    onMappingChange?.(next);
    // A preview tied to the old mapping is no longer trustworthy.
    clearReviewState();
    setPhase(headers.length > 0 ? "mapping" : "idle");
  }

  function toggleRow(rowIndex: number) {
    if (locked) return;
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(rowIndex)) next.delete(rowIndex);
      else next.add(rowIndex);
      return next;
    });
    const row = preview?.rows.find((item) => item.rowIndex === rowIndex);
    if (row && row.possibleMatches.length > 0 && !selected.has(rowIndex)) setOpenReview(rowIndex);
    invalidateConfirm();
  }

  async function runPreview(request: CSVImportPreviewRequest) {
    lastPreviewRequest.current = request;
    setError(null);
    setPhase("previewing");
    try {
      const nextPreview = await onPreview(request);
      setPreview(nextPreview);
      setSelected(new Set());
      setAcknowledgements({});
      setOpenReview(null);
      setResult(null);
      setPhase("review");
    } catch (caught) {
      setError({ scope: "preview", message: messageOf(caught, "The CSV could not be previewed. Check the file and try again.") });
      setPhase("mapping");
    }
  }

  function startPreview() {
    if (!file || busy || locked || missingRequired.length > 0) return;
    void runPreview({ file, delimiter, mapping: { ...mapping } });
  }

  function retryPreview() {
    const request = lastPreviewRequest.current;
    if (!request || busy || locked) return;
    void runPreview(request);
  }

  // Save the exact replay state before a single byte is sent. If this fails,
  // no request is made: a lost response could not be retried safely.
  async function savePendingFor(payload: CSVImportConfirmPayload): Promise<boolean> {
    try {
      const record: CSVImportPendingRecord = {
        version: 1,
        scope: storageScope,
        // Keep the first save time: the retry horizon never grows with retries.
        savedAt: pending?.savedAt ?? Date.now(),
        operationId: payload.operationId,
        delimiter: payload.delimiter,
        content: await payload.file.text(),
        fileName: payload.file.name || "import.csv",
        fileType: payload.file.type || "text/csv",
        lastModified: payload.file.lastModified,
        mapping: { ...payload.mapping },
        selectedRows: [...payload.selectedRows],
        acknowledgements: Object.fromEntries(
          Object.entries(payload.duplicateAcknowledgements).map(([row, acknowledgement]) => [
            Number(row), { decision: acknowledgement.decision, matchKey: acknowledgement.matchKey },
          ]),
        ),
      };
      if (!writePending(record)) return false;
      setPending(record);
      setRestoredPending(false);
      return true;
    } catch {
      return false;
    }
  }

  const storageFailureMessage = "This browser could not save the import state, so nothing was submitted. Allow site storage (or use a current browser over HTTPS) and try the import again.";

  async function dispatchConfirm(payload: CSVImportConfirmPayload) {
    setError(null);
    setNotice("");
    setPhase("confirming");
    try {
      const nextResult = await onConfirm(payload);
      clearPending(storageScope);
      setPending(null);
      setRestoredPending(false);
      setResult(nextResult);
      setPhase("confirmed");
    } catch (caught) {
      if (isCSVImportRejectedError(caught)) {
        // A definite rejection cannot be replayed. Both 409 codes burn the
        // operation id; a stale review additionally needs a fresh preview.
        clearPending(storageScope);
        setPending(null);
        setRestoredPending(false);
        setPreview(null);
        setSelected(new Set());
        setAcknowledgements({});
        setOpenReview(null);
        setResult(null);
        operationId.current = null;
        lastPreviewRequest.current = null;
        const message = isCSVImportConflictError(caught)
          ? "This import id was already used with different data. Nothing was changed; preview the file again to start a new import."
          : isCSVImportStaleError(caught)
            ? "Possible matches changed since this review. Preview this file again before importing."
            : messageOf(caught, "This import was rejected. Preview the file again to start a new import.");
        setError({ scope: "confirm", message });
        setPhase("mapping");
        return;
      }
      // Transport failures, 503 and timeouts may hide a committed batch.
      // Keep the exact replay state and block a second, accidental import.
      setError({
        scope: "confirm",
        message: messageOf(caught, "The import outcome is unknown. Retry this import or discard it; do not start another."),
      });
      setPhase(restoredPending ? "idle" : "review");
    }
  }

  async function confirmImport() {
    if (!file || !preview || busy || locked || phase !== "review" || selected.size === 0 || unresolvedRows.length > 0) return;
    const id = operationId.current ?? newOperationId();
    if (id === null) {
      setError({ scope: "confirm", message: "This browser cannot create a secure import ID. Use a current browser over HTTPS, then try the import again." });
      return;
    }
    operationId.current = id;
    const payload: CSVImportConfirmPayload = {
      operationId: id,
      file,
      delimiter,
      mapping: { ...mapping },
      selectedRows: [...selected].sort((left, right) => left - right),
      duplicateAcknowledgements: Object.fromEntries(
        flaggedSelectedRows.map((row) => [row.rowIndex, acknowledgements[row.rowIndex]]),
      ),
    };
    if (!(await savePendingFor(payload))) {
      setError({ scope: "confirm", message: storageFailureMessage });
      return;
    }
    await dispatchConfirm(payload);
  }

  // Used by both the in-session retry and the post-reload resume button.
  async function retrySavedImport() {
    const record = pending;
    if (!record || busy) return;
    const payload = payloadFromRecord(record);
    if (!payload) {
      clearPending(storageScope);
      setPending(null);
      setRestoredPending(false);
      setError({ scope: "confirm", message: "The saved import could not be rebuilt. Preview the file again to import." });
      setPhase("mapping");
      return;
    }
    if (!(await savePendingFor(payload))) {
      setError({ scope: "confirm", message: storageFailureMessage });
      return;
    }
    await dispatchConfirm(payload);
  }

  function discardPending() {
    clearPending(storageScope);
    setPending(null);
    setRestoredPending(false);
    operationId.current = null;
    setError((current) => (current?.scope === "confirm" ? null : current));
    setNotice("Saved import state cleared. Check your applications before importing again.");
  }

  function startOver() {
    discardPending();
    setFile(null);
    onFileChange?.(null);
    setDelimiter(",");
    onDelimiterChange?.(",");
    setHeaders([]);
    setMapping({});
    onMappingChange?.({});
    clearReviewState();
    setNotice("");
    setPhase("idle");
  }

  function retryHeaders() {
    if (!lastHeadersRequest.current || busy || locked) return;
    setError(null);
    setPhase("headers");
    setHeaderAttempt((attempt) => attempt + 1);
  }

  const statusText = phase === "headers"
    ? "Reading column names…"
    : phase === "previewing"
      ? "Reading and checking every CSV row…"
      : phase === "confirming"
        ? "Importing the selected rows…"
        : "";

  return (
    <section className="notification-control csv-import-review" aria-labelledby="csv-import-title" aria-busy={busy}>
      <p className="eyebrow">CSV import</p>
      <h2 id="csv-import-title">Review a CSV import</h2>
      <p className="muted" id="csv-import-help">
        Map your columns, then review every row. Possible matches are suggestions only: nothing is merged or overwritten.
        You choose which valid rows to import and must explicitly keep or skip each flagged row.
      </p>
      {notice && <p className="message" role="status">{notice}</p>}

      {pending && phase !== "confirmed" && (
        <div className="message csv-pending" id="csv-import-pending" role="status">
          <p>
            {restoredPending
              ? "An import was interrupted and its result is unknown. Resume it to replay the exact same operation, or discard it."
              : "This import is still waiting: its result is unknown. Retry it, or discard it. Do not start another import while it is unresolved."}
            {" "}Operation {pending.operationId.slice(0, 8)} · {pending.selectedRows.length}
            {" "}{pending.selectedRows.length === 1 ? "row" : "rows"} · {pending.fileName}.
          </p>
          <div className="account-data-actions">
            <button className="button primary" type="button" disabled={busy} onClick={() => { void retrySavedImport(); }}>
              {restoredPending ? "Resume this import" : "Retry this import"}
            </button>
            <button className="button quiet" type="button" disabled={busy} onClick={discardPending}>
              Discard this import
            </button>
          </div>
        </div>
      )}

      {!restoredPending && (
        <>
          <div className="application-form">
            <label htmlFor="csv-file">CSV file</label>
            <input
              id="csv-file"
              name="csv-file"
              type="file"
              accept=".csv,text/csv"
              aria-describedby="csv-import-help"
              disabled={busy || locked || phase === "confirmed"}
              onChange={changeFile}
            />
            <label htmlFor="csv-delimiter">Column separator</label>
            <select
              id="csv-delimiter"
              name="csv-delimiter"
              value={delimiter}
              disabled={busy || locked || phase === "confirmed"}
              onChange={(event) => changeDelimiter(event.target.value as CSVDelimiter)}
            >
              {delimiters.map((option) => (
                <option key={option.value} value={option.value}>{option.label}</option>
              ))}
            </select>
          </div>

          {headers.length > 0 && (
            <fieldset className="application-form csv-mapping" disabled={busy || locked || phase === "confirmed"}>
              <legend>Map CSV columns to fields</legend>
              {fields.map((field) => (
                <div key={field.key}>
                  <label htmlFor={`csv-map-${field.key}`}>
                    {field.label} {field.required ? <span>(required)</span> : <span className="optional">optional</span>}
                  </label>
                  <select
                    id={`csv-map-${field.key}`}
                    name={`csv-map-${field.key}`}
                    value={mapping[field.key] ?? ""}
                    onChange={(event) => changeMapping(field.key, event.target.value)}
                  >
                    <option value="">Not mapped</option>
                    {headers.map((header, index) => (
                      <option key={index} value={index}>
                        {header ? `Column ${index + 1}: ${header}` : `Column ${index + 1} (unnamed)`}
                      </option>
                    ))}
                  </select>
                </div>
              ))}
            </fieldset>
          )}

          {busy && <p className="message" role="status">{statusText}</p>}
          {error && (
            <p className="message error-message" role="alert">
              {error.message}
            </p>
          )}

          {phase === "mapping" && (
            <div className="account-data-actions">
              <button className="button primary" type="button" disabled={missingRequired.length > 0 || locked} onClick={startPreview}>
                Preview every row
              </button>
              {missingRequired.length > 0 && (
                <span className="muted">Map the required fields first: {missingRequired.map((field) => field.label).join(", ")}.</span>
              )}
              {error?.scope === "preview" && !locked && (
                <button className="button quiet" type="button" onClick={retryPreview}>Try preview again</button>
              )}
            </div>
          )}

          {error?.scope === "headers" && (
            <div className="account-data-actions">
              <button className="button quiet" type="button" disabled={locked} onClick={retryHeaders}>
                Try reading the file again
              </button>
            </div>
          )}

          {preview && (
            <div className="csv-preview">
              <p className="results-summary" role="status">
                {preview.rows.length} rows · {validRows.length} valid · {invalidCount} with errors · {flaggedSelectedRows.length} selected rows with possible matches
              </p>
              <div className="account-data-actions">
                <button
                  className="button quiet"
                  type="button"
                  disabled={busy || locked || phase === "confirmed" || validRows.length === 0}
                  onClick={() => setSelected(new Set(validRows.map((row) => row.rowIndex)))}
                >
                  Select all valid rows
                </button>
                <button className="button quiet" type="button" disabled={busy || locked || phase === "confirmed" || selected.size === 0} onClick={() => setSelected(new Set())}>
                  Clear selection
                </button>
              </div>
              <table className="csv-preview-table">
                <caption className="visually-hidden">CSV rows, mapped values, validation errors and possible matches</caption>
                <thead>
                  <tr>
                    <th scope="col">Import</th>
                    <th scope="col">Row</th>
                    {fields.map((field) => <th scope="col" key={field.key}>{field.label}</th>)}
                    <th scope="col">Validation</th>
                    <th scope="col">Possible matches</th>
                  </tr>
                </thead>
                <tbody>
                  {preview.rows.map((row) => {
                    const invalid = row.validationErrors.length > 0;
                    const flagged = row.possibleMatches.length > 0;
                    return (
                      <tr key={row.rowIndex} className={invalid ? "row-invalid" : flagged ? "row-flagged" : undefined}>
                        <td>
                          <input
                            id={`csv-row-${row.rowIndex}`}
                            type="checkbox"
                            aria-label={`Import row ${row.rowIndex}`}
                            checked={selected.has(row.rowIndex)}
                            disabled={invalid || busy || locked || phase === "confirmed"}
                            onChange={() => toggleRow(row.rowIndex)}
                          />
                          <label className="visually-hidden" htmlFor={`csv-row-${row.rowIndex}`}>Import row {row.rowIndex}</label>
                        </td>
                        <td>{row.rowIndex}</td>
                        {fields.map((field) => <td key={field.key}>{row.values[field.key] ?? ""}</td>)}
                        <td>
                          {invalid ? (
                            <ul className="csv-errors">
                              {row.validationErrors.map((message, index) => <li key={index}>{message}</li>)}
                            </ul>
                          ) : "OK"}
                        </td>
                        <td>
                          {!flagged ? "None" : (
                            <>
                              <button
                                className="button quiet"
                                type="button"
                                aria-expanded={openReview === row.rowIndex}
                                aria-controls={`csv-match-${row.rowIndex}`}
                                disabled={busy || locked || phase === "confirmed"}
                                onClick={() => setOpenReview(openReview === row.rowIndex ? null : row.rowIndex)}
                              >
                                Review {row.possibleMatches.length} possible {row.possibleMatches.length === 1 ? "match" : "matches"} for row {row.rowIndex}
                              </button>
                              {isAcknowledged(row, "keep") && <span className="csv-ack">Kept</span>}
                              {isAcknowledged(row, "skip") && <span className="csv-ack">Skipped</span>}
                              {openReview === row.rowIndex && (
                                <div
                                  id={`csv-match-${row.rowIndex}`}
                                  className="csv-match-review"
                                  role="group"
                                  aria-label={`Possible matches for row ${row.rowIndex}`}
                                >
                                  <p className="muted">Possible matches only. Nothing here overwrites an existing application.</p>
                                  <ul>
                                    {row.possibleMatches.map((match) => <li key={match.id}>{match.label}</li>)}
                                  </ul>
                                  <fieldset disabled={busy || locked || phase === "confirmed"}>
                                    <legend>Choice for row {row.rowIndex}</legend>
                                    <input
                                      id={`csv-keep-${row.rowIndex}`}
                                      type="radio"
                                      name={`csv-decision-${row.rowIndex}`}
                                      value="keep"
                                      checked={isAcknowledged(row, "keep")}
                                      onChange={() => acknowledge(row, "keep")}
                                    />
                                    <label htmlFor={`csv-keep-${row.rowIndex}`}>Keep this row in the import</label>
                                    <input
                                      id={`csv-skip-${row.rowIndex}`}
                                      type="radio"
                                      name={`csv-decision-${row.rowIndex}`}
                                      value="skip"
                                      checked={isAcknowledged(row, "skip")}
                                      onChange={() => acknowledge(row, "skip")}
                                    />
                                    <label htmlFor={`csv-skip-${row.rowIndex}`}>Skip this row</label>
                                  </fieldset>
                                </div>
                              )}
                            </>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}

          {phase === "review" && (
            <div className="account-data-actions">
              <button
                className="button primary"
                type="button"
                disabled={selected.size === 0 || unresolvedRows.length > 0 || locked}
                aria-describedby={locked ? "csv-import-pending" : undefined}
                onClick={() => { void confirmImport(); }}
              >
                Import {selected.size} selected {selected.size === 1 ? "row" : "rows"}
              </button>
              <button className="button quiet" type="button" disabled={locked} onClick={startOver}>Start over</button>
              {onCancel && <button className="button quiet" type="button" onClick={onCancel}>Cancel</button>}
            </div>
          )}

          {phase === "review" && unresolvedRows.length > 0 && !locked && (
            <p className="message error-message" role="status">
              Review the possible matches for row(s) {unresolvedRows.map((row) => row.rowIndex).join(", ")} before importing.
              Choosing “skip” removes a row from the import; “keep” imports it without changing any existing application.
            </p>
          )}

          {phase === "confirmed" && result && (
            <div className="message success-message" role="status">
              Import complete. {result.createdRows} rows created, {result.skippedRows} rows skipped.
              {result.errors && result.errors.length > 0 && (
                <ul>{result.errors.map((message, index) => <li key={index}>{message}</li>)}</ul>
              )}
            </div>
          )}

          {phase === "confirmed" && (
            <div className="account-data-actions">
              <button className="button primary" type="button" onClick={startOver}>Import another file</button>
              {onCancel && <button className="button quiet" type="button" onClick={onCancel}>Close</button>}
            </div>
          )}
        </>
      )}
    </section>
  );
}

export default CSVImportReview;
