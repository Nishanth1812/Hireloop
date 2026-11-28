export type ApplicationStatus = "saved" | "applied" | "interviewing" | "offer" | "accepted" | "rejected" | "withdrawn";
export type ApplicationChannel = "campus" | "off-campus";

// The workflow's stage order, shared by the capture, edit and list selects.
// rejected/withdrawn are terminal outcomes available from any stage.
export const STAGE_CHOICES: ApplicationStatus[] = [
  "saved", "applied", "interviewing", "offer", "accepted", "rejected", "withdrawn",
];

export function stageLabel(status: ApplicationStatus): string {
  switch (status) {
    case "interviewing": return "Interviewing";
    case "offer": return "Offer";
    case "accepted": return "Accepted";
    case "rejected": return "Rejected";
    case "withdrawn": return "Withdrawn";
    default: return status.charAt(0).toUpperCase() + status.slice(1);
  }
}

export type Application = {
  id: string;
  company: string;
  role: string;
  status: ApplicationStatus;
  source: string;
  address: string;
  url: string;
  // "" means the candidate did not record a channel; the API only stores the
  // two agreed values.
  channel: "" | ApplicationChannel;
  // job_id and applied_on keep the API's field names so the client stays a
  // thin, literal view of the wire format. applied_on is date-only.
  job_id: string;
  applied_on: string;
  // Optional, user-entered address used on the application. Unverified: it
  // opens no inbox and is never used to deliver notifications.
  application_email: string;
  notes: string;
};

export type ApplicationInput = Pick<Application, "company" | "role" | "status"> &
  Partial<Pick<Application, "source" | "address" | "url" | "channel" | "job_id" | "applied_on" | "application_email" | "notes">> &
  // stage_note is optional and only meaningful with a status change: the API
  // rejects a note without one.
  { stage_note?: string };
export type ApplicationPatch = Partial<ApplicationInput>;

export type ApplicationFilters = {
  q: string;
  status: "" | ApplicationStatus;
  channel: "" | ApplicationChannel;
};

export type ApplicationCounts = {
  saved: number;
  applied: number;
  interviewing: number;
  offer: number;
  accepted: number;
  rejected: number;
  withdrawn: number;
};

// ApplicationPage is the API's bounded keyset page. Field names mirror the
// wire format exactly, including snake_case. Total and Counts describe every
// matching row, so the UI never infers totals from a single page. next_cursor
// is an opaque position returned by the API, or null on the last page.
export type ApplicationPage = {
  items: Application[];
  page_size: number;
  total: number;
  counts: ApplicationCounts;
  next_cursor: string | null;
};

async function authenticatedResponse(path: string, token: string, init: RequestInit = {}): Promise<Response> {
  // No request may be sent without a verified session token. Callers resolve
  // the token before reading a file, so an expired session cannot upload CSV
  // bytes or read another owner's data.
  if (!token) throw new Error("Your session is unavailable. Please sign in again.");
  try {
    return await fetch(path, {
      ...init,
      headers: {
        ...init.headers,
        Authorization: `Bearer ${token}`,
      },
    });
  } catch {
    // A thrown fetch (offline, DNS/connection refused, CORS) is a transport
    // failure, not an application error. Surface the same honest message as a
    // 503 so the UI never shows a raw "Failed to fetch".
    throw new Error("The API or database is unavailable. Check that the API is running and configured.");
  }
}

function throwRequestError(response: Response): void {
  if (response.status === 400) throw new Error("The API rejected these values. Check the highlighted fields and try again.");
  if (response.status === 401) throw new Error("Your session has expired. Sign out and sign in again.");
  if (response.status === 503) throw new Error("The API or database is unavailable. Check that the API is running and configured.");
  if (!response.ok) throw new Error(`Could not complete the request (${response.status}).`);
}

async function request<T>(path: string, token: string, init: RequestInit = {}): Promise<T> {
  const response = await authenticatedResponse(path, token, init);
  throwRequestError(response);
  if (response.status === 204) return undefined as T;
  return response.json();
}

export async function exportAccount(token: string): Promise<Blob> {
  const response = await authenticatedResponse("/api/account/export", token);
  if (response.status !== 200) {
    throwRequestError(response);
    throw new Error("The account export response was not recognized.");
  }
  return response.blob();
}

export async function deleteAccount(token: string): Promise<"deleted" | "pending"> {
  const response = await authenticatedResponse("/api/account", token, { method: "DELETE" });
  if (response.status === 204) return "deleted";
  if (response.status === 202) return "pending";
  throwRequestError(response);
  throw new Error("The account deletion response was not recognized.");
}

// toChannel narrows a form value to the two channels the API accepts; anything
// else is recorded as "not recorded" instead of being sent and rejected.
export function toChannel(value: string): Application["channel"] {
  return value === "campus" || value === "off-campus" ? value : "";
}

// listApplications fetches one keyset page. cursor is the API's opaque
// next_cursor; null (or omitted) requests the first page. Filters are sent
// together with the cursor so the API can reject a token minted for a
// different filter set instead of silently skipping rows.
export function listApplications(token: string, filters: ApplicationFilters, cursor: string | null = null): Promise<ApplicationPage> {
  const params = new URLSearchParams();
  if (cursor) params.set("cursor", cursor);
  if (filters.q.trim()) params.set("q", filters.q.trim());
  if (filters.status) params.set("status", filters.status);
  if (filters.channel) params.set("channel", filters.channel);
  const query = params.toString();
  return request(`/api/applications${query ? `?${query}` : ""}`, token);
}

export function createApplication(token: string, input: ApplicationInput): Promise<Application> {
  return request("/api/applications", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

export function patchApplication(token: string, id: string, input: ApplicationPatch): Promise<Application> {
  return request(`/api/applications/${encodeURIComponent(id)}`, token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

export function deleteApplication(token: string, id: string): Promise<void> {
  return request(`/api/applications/${encodeURIComponent(id)}`, token, { method: "DELETE" });
}

// CSV import uses the bounded preview/confirm contract in
// docs/csv-review-confirm-api.md. Column indexes come straight from the review
// component's mapping step; the client never guesses a header alias.

export type CSVHeadersResponse = { headers: string[] };
export type CSVPossibleMatch = { id: string; label: string };
export type CSVPreviewRow = {
  raw_row_number: number;
  application: Record<string, string>;
  valid: boolean;
  possible_matches: CSVPossibleMatch[];
  match_key: string;
};
export type CSVPreviewResponse = {
  rows: CSVPreviewRow[];
  valid_count: number;
  invalid_count: number;
};
export type CSVConfirmResponse = {
  operation_id: string;
  created_rows: number;
  skipped_rows: number;
  replayed: boolean;
  ids: string[];
  retry_window_seconds: number;
};
export type CSVImportConfirmClientPayload = {
  operationId: string;
  file: File;
  delimiter: string;
  mapping: Record<string, number>;
  selectedRows: number[];
  duplicateAcknowledgements: Record<number, { decision: "keep" | "skip"; matchKey: string }>;
};

// The parser's authoritative limit is 1 MiB of UTF-8. The browser's File.text()
// replaces malformed bytes instead of failing, so read the bytes and decode
// strictly: invalid UTF-8 is rejected before any network request.
export const CSV_IMPORT_MAX_BYTES = 1 << 20;

// A definite rejection means the operation can never be replayed successfully:
// the server either refused it for good (400/401) or has permanently claimed
// the operation id (409). Transport failures, 503 and other 5xx are *not*
// definite: the batch may have committed even though the response was lost.
export class CSVImportRejectedError extends Error {
  readonly csvImportRejected = true;

  constructor(message: string) {
    super(message);
    this.name = "CSVImportRejectedError";
  }
}

export class CSVImportStaleError extends CSVImportRejectedError {
  readonly csvStaleReview = true;
  readonly csvImportCode = "stale_review";

  constructor(message = "Possible matches changed since this review. Preview this file again before importing.") {
    super(message);
    this.name = "CSVImportStaleError";
  }
}

export class CSVImportConflictError extends CSVImportRejectedError {
  readonly csvImportConflict = true;
  readonly csvImportCode = "operation_conflict";

  constructor(message = "This import id was already used with different data. Nothing was changed; preview the file again to start a new import.") {
    super(message);
    this.name = "CSVImportConflictError";
  }
}

export function isCSVImportRejectedError(error: unknown): boolean {
  return error instanceof Error && (error as Error & { csvImportRejected?: boolean }).csvImportRejected === true;
}

export function isCSVImportStaleError(error: unknown): boolean {
  return error instanceof Error && (error as Error & { csvStaleReview?: boolean }).csvStaleReview === true;
}

export function isCSVImportConflictError(error: unknown): boolean {
  return error instanceof Error && (error as Error & { csvImportConflict?: boolean }).csvImportConflict === true;
}

async function confirmRejection(response: Response): Promise<CSVImportRejectedError> {
  let body = "";
  try {
    body = await response.text();
  } catch {
    // An unread body still tells us the operation id is burnt.
  }
  let code = body.trim();
  try {
    const parsed = JSON.parse(body) as { code?: unknown; error?: unknown };
    code = String(parsed.code ?? parsed.error ?? "");
  } catch {
    // Older servers answered 409 with plain text.
  }
  const normalised = code.toLowerCase();
  if (normalised.includes("stale") || /possible matches changed/i.test(body)) return new CSVImportStaleError();
  if (normalised.includes("conflict") || /different data/i.test(body)) return new CSVImportConflictError();
  return new CSVImportRejectedError("This import was rejected and cannot be retried. Preview the file again to start a new import.");
}

async function csvFileContent(file: File): Promise<string> {
  const bytes = await file.arrayBuffer();
  if (bytes.byteLength > CSV_IMPORT_MAX_BYTES) {
    throw new Error("This CSV file is too large. The limit is 1 MiB.");
  }
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    throw new Error("This CSV file is not valid UTF-8. Save it as UTF-8 and try again.");
  }
}

export async function csvHeaders(token: string, file: File, delimiter: string): Promise<CSVHeadersResponse> {
  const content = await csvFileContent(file);
  return request("/api/applications/csv/headers", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ delimiter, content }),
  });
}

export async function csvPreview(
  token: string,
  file: File,
  delimiter: string,
  mapping: Record<string, number>,
): Promise<CSVPreviewResponse> {
  const content = await csvFileContent(file);
  return request("/api/applications/csv/preview", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ delimiter, content, field_mapping: mapping }),
  });
}

export async function csvConfirm(token: string, payload: CSVImportConfirmClientPayload): Promise<CSVConfirmResponse> {
  const content = await csvFileContent(payload.file);
  const acknowledgements = Object.entries(payload.duplicateAcknowledgements)
    .map(([row, acknowledgement]) => ({
      row_number: Number(row),
      decision: acknowledgement.decision,
      match_key: acknowledgement.matchKey,
    }))
    .sort((left, right) => left.row_number - right.row_number);
  const body = {
    operation_id: payload.operationId,
    delimiter: payload.delimiter,
    content,
    field_mapping: { ...payload.mapping },
    selected_rows: [...payload.selectedRows],
    acknowledgements,
  };
  const response = await authenticatedResponse("/api/applications/csv/confirm", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  // A 409 means the operation id is permanently claimed: either the possible
  // matches changed (fresh preview required) or the id was reused with a
  // different payload. Replaying the same bytes cannot succeed in either case.
  if (response.status === 409) throw await confirmRejection(response);
  if (response.status === 400 || response.status === 401) {
    // Neither response can hide a committed batch, so the saved replay state
    // must be cleared rather than offered to the reviewer again.
    throw new CSVImportRejectedError(
      response.status === 401
        ? "Your session has expired. Sign in again to import."
        : "The API rejected this import. Nothing was created. Check the file and preview it again.",
    );
  }
  throwRequestError(response);
  return response.json();
}

// getApplication fetches one owner-scoped application by id for its detail
// page.
export function getApplication(token: string, id: string): Promise<Application> {
  return request(`/api/applications/${encodeURIComponent(id)}`, token);
}

// ApplicationEvent is one row of the application's owner-scoped stage
// history. The field names mirror the wire format; a "created" event starts
// the record and a "stage_changed" event follows each successful stage
// change. A stage change may carry a short note and from/to statuses; edits
// to other fields never create events.
export type ApplicationEvent = {
  id: string;
  application_id: string;
  event_type: "created" | "stage_changed" | "evidence_confirmed";
  from_status: "" | ApplicationStatus;
  to_status: "" | ApplicationStatus;
  note: string;
  occurred_at: string;
  /** Set on a confirmed event that replaces an earlier event. */
  supersedes_event_id?: string;
  /** True on an earlier event that a later confirmed event supersedes. */
  superseded: boolean;
};

// ApplicationEventPage mirrors the tasks page envelope: the API returns
// newest-first (occurred_at DESC, id DESC) with an opaque next_cursor, or
// null on the last page.
export type ApplicationEventPage = {
  items: ApplicationEvent[];
  page_size: number;
  next_cursor: string | null;
};

export function listEvents(token: string, id: string, cursor: string | null = null): Promise<ApplicationEventPage> {
  const params = new URLSearchParams();
  if (cursor) params.set("cursor", cursor);
  const query = params.toString();
  return request(`/api/applications/${encodeURIComponent(id)}/events${query ? `?${query}` : ""}`, token);
}

export type TaskStatus = "open" | "done" | "cancelled";
export type TaskPrecision = "none" | "date" | "instant";
// Only these two categories are stored. "" means uncategorized: the Today view
// derives Must-do and Upcoming (7 days) from the deadline instead.
export type TaskCategory = "" | "review_needed" | "waiting_on_employer";

export function toCategory(value: string): TaskCategory {
  return value === "review_needed" || value === "waiting_on_employer" ? value : "";
}

// A task keeps its deadline precision on the wire. Date-only deadlines have a
// due_date and no time or zone; exact deadlines have a UTC due_at plus the
// original IANA time_zone and the wall time (due_local) that produced it.
// reminder_zone is separate from time_zone: it is the browser zone captured
// for approximate date-only reminders and is never a cutoff or a deadline.
export type Task = {
  id: string;
  application_id: string;
  title: string;
  status: TaskStatus;
  category: TaskCategory;
  today_group?: "must_do" | "review_needed" | "upcoming" | "waiting_on_employer" | "other";
  due_precision: TaskPrecision;
  due_date: string;
  due_local: string;
  due_at: string;
  time_zone: string;
  reminder_zone: string;
  created_at: string;
};

export type ReminderJobStatus = {
  timing: "24h_before" | "2h_before" | "at_deadline" | "day_before_approx" | "morning_of_approx";
  state: "scheduled" | "leased" | "accepted" | "delivered" | "uncertain" | "failed" | "exhausted" | "suppressed" | "permanent_failed";
  suppress_reason?: "completed" | "cancelled" | "deleted" | "rescheduled" | "disabled";
};

export type TaskInput = {
  application_id: string;
  title: string;
  category?: TaskCategory;
  due_precision: TaskPrecision;
  due_date?: string;
  due_local?: string;
  time_zone?: string;
  reminder_zone?: string;
};

export type TaskPatch = Partial<Pick<Task, "title" | "status" | "category" | "due_precision" | "due_date" | "due_local" | "time_zone" | "reminder_zone">>;

// TaskPage is the API's bounded keyset page. total counts every row matching
// the view (open only by default), so the Today panel never treats one page
// as the whole list. group_counts counts every Today group for the whole view,
// not just this page, so a category with no rows here is still discoverable.
// next_cursor is an opaque position or null on the last page.
export type TaskPage = {
  items: Task[];
  page_size: number;
  total: number;
  next_cursor: string | null;
  group_counts: Record<string, number>;
  reminder_status?: Record<string, ReminderJobStatus[]>;
};

// listTasks fetches one page. The cursor is the API's opaque next_cursor;
// null (or omitted) requests the first page. The view and group are sent with
// the cursor so the API can reject a token minted for a different filter set.
// group is last to keep older three-argument callers working unchanged.
export function listTasks(token: string, showAll = false, cursor: string | null = null, group = ""): Promise<TaskPage> {
  const params = new URLSearchParams();
  if (cursor) params.set("cursor", cursor);
  if (showAll) params.set("filter", "all");
  if (group) params.set("group", group);
  const query = params.toString();
  return request(`/api/tasks${query ? `?${query}` : ""}`, token);
}

// listTasksByApplication fetches every task linked to the application: the
// API verifies the application belongs to the caller before returning rows,
// and "all" includes done and cancelled actions, which a detail surface
// should show.
export function listTasksByApplication(token: string, applicationID: string, cursor: string | null = null): Promise<TaskPage> {
  const params = new URLSearchParams();
  params.set("application_id", applicationID);
  params.set("filter", "all");
  if (cursor) params.set("cursor", cursor);
  return request(`/api/tasks?${params.toString()}`, token);
}

export function createTask(token: string, input: TaskInput): Promise<Task> {
  return request("/api/tasks", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

export function patchTask(token: string, id: string, input: TaskPatch): Promise<Task> {
  return request(`/api/tasks/${encodeURIComponent(id)}`, token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

// taskIcsUrl is the URL serving a task's .ics calendar export. The API route
// is owner-scoped and returns the calendar as text/calendar.
export function taskIcsUrl(id: string): string {
  return `/api/tasks/${encodeURIComponent(id)}/ics`;
}

// NotificationSettings is the API's owner-scoped preference envelope. The
// field name mirrors the wire format (snake_case); there is no delivery claim
// in it — it records the preference only.
export type NotificationSettings = {
  reminders_enabled: boolean;
};

export function getNotificationSettings(token: string): Promise<NotificationSettings> {
  return request("/api/notification-settings", token);
}

// Manual Phase 2 intake is capture-only: the server stores a bounded excerpt
// and metadata, never a proposal or a critical state change. Field names
// mirror the wire format exactly.
export type IntakeSourceType = "paste" | "upload";

export type IntakeCapturePayload = {
  content: string;
  source_type: IntakeSourceType;
  file_name?: string;
};

export type IntakeEvidence = {
  id: string;
  source_type: IntakeSourceType;
  subject: string;
  from_address: string;
  date_header: string;
  message_id: string;
  excerpt: string;
  content_hash: string;
  metadata: {
    source_kind: "email" | "text";
    file_name: string;
    attachments_ignored: boolean;
  };
  retention_until: string;
  created_at: string;
  // Set only by an explicit review decision. Capture never advances it.
  review_status: "CAPTURED" | "SOURCE_VERIFIED_BY_USER" | "DISMISSED";
};

export type IntakeEvidenceList = { items: IntakeEvidence[]; count: number };

// The server's authoritative bound. The browser rejects larger files before a
// request is sent, and decodes strictly so malformed bytes are never guessed.
export const INTAKE_MAX_BYTES = 100 << 10;

export async function readIntakeFile(file: File): Promise<string> {
  const name = file.name.toLowerCase();
  const textFile = /\.(eml|txt|text)$/.test(name)
    || file.type === "message/rfc822"
    || file.type === "text/plain";
  if (!textFile) {
    throw new Error("Only .eml files and plain text files can be captured.");
  }
  const bytes = await file.arrayBuffer();
  if (bytes.byteLength > INTAKE_MAX_BYTES) {
    throw new Error("This file is too large. The limit is 100 KB.");
  }
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    throw new Error("This file is not valid UTF-8. Save it as UTF-8 and try again.");
  }
}

export function captureIntakeEvidence(token: string, payload: IntakeCapturePayload): Promise<IntakeEvidence> {
  return request("/api/intake/evidence", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

export function listIntakeEvidence(token: string): Promise<IntakeEvidenceList> {
  return request("/api/intake/evidence", token);
}

// Review is explicitly separate from capture. Preparing a proposal records a
// position only; an event, task and reminder exist only after a confirmed
// approval. Field names mirror the wire format exactly.
export type ReviewConfidence = "high" | "ambiguous" | "none";
export type ReviewEventType = "interview" | "offer" | "rejection" | "reschedule" | "cancellation" | "update";
export type ReviewStatus = "proposed" | "approved" | "dismissed";

export type ReviewSignal = { name: string; detail: string };
export type ReviewMatch = { application_id: string; signals: ReviewSignal[] };
export type ReviewDeadline = {
  due_precision: "none" | "date" | "instant";
  due_date: string;
  due_local: string;
  time_zone: string;
  reminder_zone: string;
};

export type ReviewProposal = {
  id: string;
  evidence_id: string;
  evidence_subject: string;
  evidence_excerpt: string;
  status: ReviewStatus;
  kind: "match" | "new";
  confidence: ReviewConfidence;
  reason: string;
  event_type: ReviewEventType;
  title: string;
  application_id: string;
  matches: ReviewMatch[];
  new_company: string;
  new_role: string;
  deadline: ReviewDeadline;
  event_id?: string;
  task_id?: string;
  /** Existing event this proposal would supersede, when one was identified. */
  supersedes_event_id?: string;
  created_at: string;
  decided_at?: string;
};

export type ReviewProposalPage = {
  items: ReviewProposal[];
  page_size: number;
  next_cursor: string | null;
};

export function prepareIntakeProposal(token: string, evidenceID: string): Promise<ReviewProposal> {
  return request("/api/intake/proposals", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ evidence_id: evidenceID }),
  });
}

export function listIntakeProposals(token: string, cursor: string | null = null, status = "proposed"): Promise<ReviewProposalPage> {
  const params = new URLSearchParams();
  if (status) params.set("status", status);
  if (cursor) params.set("cursor", cursor);
  const query = params.toString();
  return request(`/api/intake/proposals${query ? `?${query}` : ""}`, token);
}

export type ReviewProposalPatch = Partial<Pick<ReviewProposal,
  "application_id" | "event_type" | "title" | "new_company" | "new_role">> & Partial<ReviewDeadline>;

export function editIntakeProposal(token: string, id: string, patch: ReviewProposalPatch): Promise<ReviewProposal> {
  return request(`/api/intake/proposals/${encodeURIComponent(id)}`, token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(patch),
  });
}

// The body is the explicit confirmation. A bare POST is rejected by the API.
export function approveIntakeProposal(token: string, id: string): Promise<ReviewProposal> {
  return request(`/api/intake/proposals/${encodeURIComponent(id)}/approve`, token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ confirm: true }),
  });
}

export function dismissIntakeProposal(token: string, id: string): Promise<ReviewProposal> {
  return request(`/api/intake/proposals/${encodeURIComponent(id)}/dismiss`, token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ confirm: true }),
  });
}

export function patchNotificationSettings(token: string, enabled: boolean): Promise<NotificationSettings> {
  return request("/api/notification-settings", token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ reminders_enabled: enabled }),
  });
}
