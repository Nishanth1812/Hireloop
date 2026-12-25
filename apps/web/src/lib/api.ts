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

export type ForwardingAlias = {
  id: string;
  masked: string;
  status: string;
  created_at: string;
  retired_at?: string;
};
export type ForwardingAliasResponse = { alias: ForwardingAlias; address?: string };

export type EmailIdentity = {
  id: string;
  email_address: string;
  label: string;
  verified: boolean;
  created_at: string;
  verified_at?: string;
};

async function emailIdentityRequest<T>(path: string, token: string, init?: RequestInit): Promise<T> {
  const response = await authenticatedResponse(path, token, init);
  if (!response.ok) {
    if (response.status === 401) throw new Error("Your session has expired. Sign out and sign in again.");
    if (response.status === 400) {
      const detail = await response.text();
      throw new Error(detail.includes("verification code")
        ? "That verification code is invalid or expired. Request a new code and try again."
        : "The email address or label is invalid. Check the values and try again.");
    }
    if (response.status === 409) throw new Error("This email address is already verified.");
    if (response.status === 429) throw new Error("Verification email rate limit reached. Wait before requesting another code.");
    if (response.status === 503) throw new Error("Email verification is unavailable right now. Try again later.");
    if (response.status === 404) throw new Error("This email identity could not be found. Reload the page and try again.");
    throw new Error(`Could not update the email identity (${response.status}).`);
  }
  return response.json();
}

export async function listEmailIdentities(token: string): Promise<EmailIdentity[]> {
  const result = await emailIdentityRequest<{ items: EmailIdentity[] }>("/api/account/email-identities", token);
  if (!Array.isArray(result.items)) throw new Error("Email verification status is unavailable. Reload the page and try again.");
  return result.items;
}

export function addEmailIdentity(token: string, email_address: string, label: string): Promise<EmailIdentity> {
  return emailIdentityRequest("/api/account/email-identities", token, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email_address, label }),
  });
}

export function verifyEmailIdentity(token: string, id: string, code: string): Promise<EmailIdentity> {
  return emailIdentityRequest(`/api/account/email-identities/${encodeURIComponent(id)}/verify`, token, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code }),
  });
}

export function resendEmailIdentityVerification(token: string, id: string): Promise<EmailIdentity> {
  return emailIdentityRequest(`/api/account/email-identities/${encodeURIComponent(id)}/resend`, token, { method: "POST" });
}

export async function getForwardingAlias(token: string): Promise<ForwardingAliasResponse | null> {
  const response = await authenticatedResponse("/api/intake/alias", token);
  if (response.status === 404) return null;
  throwRequestError(response);
  return response.json();
}

export function createForwardingAlias(token: string): Promise<ForwardingAliasResponse> {
  return request("/api/intake/alias", token, { method: "POST" });
}

export function rotateForwardingAlias(token: string): Promise<ForwardingAliasResponse> {
  return request("/api/intake/alias/rotate", token, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ confirm: true }),
  });
}

export function revokeForwardingAlias(token: string): Promise<void> {
  return request("/api/intake/alias/revoke", token, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ confirm: true }),
  });
}

// Whole-account reads (every application, contact or open task) walk many
// pages, and the dashboard and Companies page both need them. A short-lived,
// per-account cache shares one walk between views. Any write sent through this
// module clears it, so a view never shows data older than its own last change.
const ACCOUNT_CACHE_TTL_MS = 20_000;
const accountCache = new Map<string, { expires: number; value: Promise<unknown> }>();

// accountKey scopes cached data to the signed-in user. The JWT subject is read
// without verification: it only selects a cache slot for a token this browser
// already holds, and the API still verifies every request. A token that is
// not a JWT is used whole, which is never shared between users.
function accountKey(token: string): string {
  const payload = token.split(".")[1];
  if (payload) {
    try {
      const claims = JSON.parse(atob(payload.replace(/-/g, "+").replace(/_/g, "/")));
      if (typeof claims?.sub === "string" && claims.sub) return `sub:${claims.sub}`;
    } catch {
      // Fall through to the raw token.
    }
  }
  return `token:${token}`;
}

function cachedAccountRead<T>(name: string, token: string, load: () => Promise<T>): Promise<T> {
  const key = `${accountKey(token)}|${name}`;
  const now = Date.now();
  const hit = accountCache.get(key);
  if (hit && hit.expires > now) return hit.value as Promise<T>;
  const value = load();
  accountCache.set(key, { expires: now + ACCOUNT_CACHE_TTL_MS, value });
  // A failed read is not kept, so the next view retries instead of repeating
  // the error for the rest of the window.
  value.catch(() => {
    if (accountCache.get(key)?.value === value) accountCache.delete(key);
  });
  return value;
}

// invalidateAccountCache drops every cached whole-account read. Writes made
// through this module call it automatically; callers that write through
// another client (job discovery) call it themselves.
export function invalidateAccountCache(): void {
  accountCache.clear();
}

async function authenticatedResponse(path: string, token: string, init: RequestInit = {}): Promise<Response> {
  // No request may be sent without a verified session token. Callers resolve
  // the token before reading a file, so an expired session cannot upload CSV
  // bytes or read another owner's data.
  if (!token) throw new Error("Your session is unavailable. Please sign in again.");
  const method = (init.method ?? "GET").toUpperCase();
  if (method !== "GET" && method !== "HEAD") invalidateAccountCache();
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
  if (response.status === 400) throw new Error("The API rejected these values. Check what you entered and try again.");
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

// A rejected CSV names the line or mapping at fault in the caller's own file,
// so that answer is shown instead of the general one.
async function csvRequest<T>(path: string, token: string, init: RequestInit): Promise<T> {
  const response = await authenticatedResponse(path, token, init);
  if (response.status === 400) throw new Error(`The file was rejected: ${(await response.text()).trim()}`);
  throwRequestError(response);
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

// isWebURL guards link rendering so a stored value can only open a web page.
export function isWebURL(value: string): boolean {
  return /^https?:\/\//i.test(value);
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
export function listApplications(token: string, filters: ApplicationFilters, cursor: string | null = null, pageSize?: number): Promise<ApplicationPage> {
  const params = new URLSearchParams();
  if (cursor) params.set("cursor", cursor);
  if (pageSize) params.set("page_size", String(pageSize));
  if (filters.q.trim()) params.set("q", filters.q.trim());
  if (filters.status) params.set("status", filters.status);
  if (filters.channel) params.set("channel", filters.channel);
  const query = params.toString();
  return request(`/api/applications${query ? `?${query}` : ""}`, token);
}

const ALL_APPLICATIONS_PAGE_SIZE = 50;
// shortcut: cap whole-account reads at 40 pages (2,000 applications); raise it if a real account exceeds that.
const ALL_APPLICATIONS_MAX_PAGES = 40;

// listAllApplications walks every page of the caller's applications for views
// that group across the whole account. It stops with an error rather than
// returning a silently partial list when the API repeats a cursor or exceeds
// the page cap.
export function listAllApplications(token: string): Promise<Application[]> {
  return cachedAccountRead("applications", token, () => walkAllApplications(token));
}

// The walk asks the API to skip the total and stage counts (counts=none):
// it needs only the rows, so no page re-runs the count aggregate.
async function walkAllApplications(token: string): Promise<Application[]> {
  const collected: Application[] = [];
  const seen = new Set<string>();
  let cursor: string | null = null;
  for (let page = 0; page < ALL_APPLICATIONS_MAX_PAGES; page += 1) {
    const params = new URLSearchParams({ page_size: String(ALL_APPLICATIONS_PAGE_SIZE), counts: "none" });
    if (cursor) params.set("cursor", cursor);
    const result: Pick<ApplicationPage, "items" | "next_cursor"> = await request(`/api/applications?${params}`, token);
    collected.push(...result.items);
    if (!result.next_cursor) return collected;
    if (seen.has(result.next_cursor)) throw new Error("Your applications could not be read completely: the API repeated a page cursor.");
    seen.add(result.next_cursor);
    cursor = result.next_cursor;
  }
  throw new Error(`Your applications could not be read completely: more than ${ALL_APPLICATIONS_MAX_PAGES} pages.`);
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

// Contacts are people the owner has dealt with at an employer, recorded per
// application. Every value is typed by the owner.
export type Contact = {
  id: string;
  application_id: string;
  name: string;
  title: string;
  email: string;
  link: string;
  notes: string;
  created_at: string;
  updated_at: string;
};
export type ContactInput = Partial<Pick<Contact, "title" | "email" | "link" | "notes">> & Pick<Contact, "name">;
export type ContactPatch = Partial<ContactInput>;

export async function listContacts(token: string, applicationId: string): Promise<Contact[]> {
  const page = await request<{ items: Contact[] }>(`/api/applications/${encodeURIComponent(applicationId)}/contacts`, token);
  return page.items;
}

// listAllContacts reads every contact the owner has recorded, across all
// applications, for views that group by company.
// ContactList is every contact the API returned. truncated means the account
// has more than the API's whole-account cap, so the list is not complete.
export type ContactList = { items: Contact[]; truncated: boolean };

export function listAllContacts(token: string): Promise<ContactList> {
  return cachedAccountRead("contacts", token, async () => {
    const page = await request<{ items: Contact[]; truncated?: boolean }>("/api/contacts", token);
    return { items: page.items, truncated: page.truncated === true };
  });
}

export function createContact(token: string, applicationId: string, input: ContactInput): Promise<Contact> {
  return request(`/api/applications/${encodeURIComponent(applicationId)}/contacts`, token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

export function patchContact(token: string, id: string, patch: ContactPatch): Promise<Contact> {
  return request(`/api/contacts/${encodeURIComponent(id)}`, token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(patch),
  });
}

export function deleteContact(token: string, id: string): Promise<void> {
  return request(`/api/contacts/${encodeURIComponent(id)}`, token, { method: "DELETE" });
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
  /** Which values the API rejects, by field name. */
  invalid_fields?: string[];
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
  return csvRequest("/api/applications/csv/headers", token, {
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
  return csvRequest("/api/applications/csv/preview", token, {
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
  suppress_reason?: "completed" | "cancelled" | "deleted" | "rescheduled" | "disabled" | "deadline_passed";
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

const ALL_TASKS_MAX_PAGES = 40;

// listAllOpenTasks walks every page of open tasks. Like listAllApplications it
// fails loudly rather than return a partial list that would look complete.
export function listAllOpenTasks(token: string): Promise<Task[]> {
  return cachedAccountRead("open-tasks", token, async () => {
    const collected: Task[] = [];
    const seen = new Set<string>();
    let cursor: string | null = null;
    for (let page = 0; page < ALL_TASKS_MAX_PAGES; page += 1) {
      const result: TaskPage = await listTasks(token, false, cursor);
      collected.push(...result.items);
      if (!result.next_cursor) return collected;
      if (seen.has(result.next_cursor)) throw new Error("Your tasks could not be read completely: the API repeated a page cursor.");
      seen.add(result.next_cursor);
      cursor = result.next_cursor;
    }
    throw new Error(`Your tasks could not be read completely: more than ${ALL_TASKS_MAX_PAGES} pages.`);
  });
}

// listTasksByApplication fetches every task linked to the application: the
// API verifies the application belongs to the caller before returning rows,
// and "all" includes done and cancelled actions, which a detail surface
// should show.
// fetchAllPages reads one record's whole list. It fails loudly rather than
// return a partial list that would look complete.
type CursorPage<T> = { items: T[]; next_cursor: string | null };
// shortcut: cap detail fetches at 100 pages; increase if legitimate records exceed it.
const MAX_DETAIL_PAGES = 100;

export async function fetchAllPages<T>(fetchPage: (cursor: string | null) => Promise<CursorPage<T>>): Promise<T[]> {
  const collected: T[] = [];
  const seenCursors = new Set<string>();
  let cursor: string | null = null;
  let pageCount = 0;
  while (true) {
    const result = await fetchPage(cursor);
    pageCount += 1;
    collected.push(...result.items);
    const next = result.next_cursor;
    if (!next) return collected;
    if (pageCount >= MAX_DETAIL_PAGES) {
      throw new Error(`The record could not be read completely: the API exceeded the ${MAX_DETAIL_PAGES}-page limit.`);
    }
    if (seenCursors.has(next)) {
      throw new Error("The record could not be read completely: the API returned a repeated page cursor.");
    }
    seenCursors.add(next);
    cursor = next;
  }
}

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
export type IntakeSourceType = "paste" | "upload" | "forwarded";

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
  /** Before a decision, the task a reschedule or cancellation would change. */
  task_id?: string;
  /** That task as it is now: its title and current deadline. */
  task_title?: string;
  task_due?: string;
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
  "application_id" | "event_type" | "title" | "new_company" | "new_role" | "task_id">> & Partial<ReviewDeadline>;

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

// Résumé foundations stay offline in this phase: extraction is deterministic,
// a master is saved only after an explicit confirmation carrying the stamp from
// the preceding read, and evidence holds only metadata the caller already has.
// Field names mirror the API exactly; no owner is ever sent by this client.

export type ResumeEntry = {
  title: string;
  subtitle?: string;
  dates?: string;
  details?: string[];
};

export type ResumeSections = {
  summary: string;
  experience: ResumeEntry[];
  education: ResumeEntry[];
  projects: ResumeEntry[];
  skills: string[];
  certifications: ResumeEntry[];
  other: string[];
};

export type ResumeMaster = { sections: ResumeSections; updated_at: string };

export type JobSnapshot = { id: string; application_id: string; text: string; source_kind: string; fetched_at: string };
export type TailoringSuggestion = {
  id: string; request_id: string;
  suggestion: { type: string; section: string; original: string; proposed: string; evidence_refs: string[]; matched_keywords: string[]; confidence: string; reason: string };
  decision?: { decision: string; edited_proposed?: string };
};
export type TailoringRequest = { id: string; generated_at: string; suggestions: TailoringSuggestion[] };
export type TailoredVersion = { id: string; request_id: string; created_at: string; sections: ResumeSections };
export type TailoringEstimate = { estimate_id: string; provider_id: string; model: string; tokens_in: number; tokens_out: number; units: number; cost_display: string; expires_at: string };
export type TailoringProvider = { id: string; model: string; available: boolean; operations: { operation: string; enabled: boolean }[] };
export type AIBudget = { month: string; limit_units: number; spent_units: number };

export function getTailoringProviders(token: string) { return request<{ providers: TailoringProvider[]; job_fetch_enabled: boolean }>('/api/resume/providers', token); }
export function setTailoringConsent(token: string, provider: string, operation: string, enabled: boolean) {
  return request(`/api/resume/providers/${encodeURIComponent(provider)}/operations/${encodeURIComponent(operation)}/consent`, token, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled }) });
}
export function getAIBudget(token: string) { return request<AIBudget>('/api/resume/budget', token); }
export function setAIBudget(token: string, month: string, limit_units: number) {
  return request<AIBudget>('/api/resume/budget', token, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ month, limit_units }) });
}
export function createJobSnapshot(token: string, application_id: string, text: string) {
  return request<JobSnapshot>('/api/resume/jobs/snapshot', token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ application_id, source: 'paste', text, confirm: true }) });
}
export function createJobSnapshotFromSavedURL(token: string, application_id: string, confirm: boolean) {
  return request<JobSnapshot>('/api/resume/jobs/snapshot', token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ application_id, source: 'application_url', confirm }) });
}
export function createTailoringEstimate(token: string, application_id: string, snapshot_id: string, master_updated_at: string) {
  return request<TailoringEstimate>('/api/resume/tailoring/estimate', token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ application_id, snapshot_id, master_updated_at }) });
}
export function generateTailoring(token: string, estimate_id: string, application_id: string, snapshot_id: string) {
  return request<TailoringRequest>('/api/resume/tailoring/generate', token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ estimate_id, consent: true, application_id, snapshot_id }) });
}
export function listTailoringRequests(token: string, application_id: string) {
  return request<{ items: TailoringRequest[] }>(`/api/resume/tailoring/requests?application_id=${encodeURIComponent(application_id)}`, token);
}
export function decideTailoringSuggestion(token: string, id: string, decision: 'accepted' | 'rejected' | 'edited', edited_proposed = '') {
  return request<TailoringSuggestion>(`/api/resume/tailoring/suggestions/${encodeURIComponent(id)}/decision`, token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ decision, edited_proposed, confirm: true }) });
}
export function createTailoredVersion(token: string, request_id: string) {
  return request<TailoredVersion>('/api/resume/tailoring/versions', token, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ request_id, confirm: true }) });
}
export function listTailoredVersions(token: string, application_id: string) {
  return request<{ items: TailoredVersion[] }>(`/api/resume/tailoring/versions?application_id=${encodeURIComponent(application_id)}`, token);
}
export async function downloadTailoredMarkdown(token: string, id: string): Promise<Blob> {
  const response = await authenticatedResponse(`/api/resume/tailoring/versions/${encodeURIComponent(id)}/markdown`, token);
  if (response.status !== 200) { throwRequestError(response); throw new Error('The Markdown export could not be read.'); }
  return response.blob();
}
export async function downloadTailoredPDF(token: string, id: string): Promise<Blob> {
  const response = await authenticatedResponse(`/api/resume/tailoring/versions/${encodeURIComponent(id)}/pdf`, token);
  if (response.status !== 200) { throwRequestError(response); throw new Error('The PDF export could not be read.'); }
  return response.blob();
}
export type ResumeExtractInput = { text: string; file_name?: string };

export const RESUME_MAX_BYTES = 1 << 20;
const RESUME_MAX_FILE_NAME = 200;
const RESUME_MAX_LINES = 2000;
const RESUME_MAX_LINE = 2000;
const RESUME_MAX_SUMMARY = 4000;
const RESUME_MAX_TITLE = 300;
const RESUME_MAX_SUBTITLE = 300;
const RESUME_MAX_DATES = 200;
const RESUME_MAX_DETAIL = 1000;
const RESUME_MAX_DETAILS = 40;
const RESUME_MAX_ENTRIES = 100;
const RESUME_MAX_SKILL = 100;
const RESUME_MAX_SKILLS = 200;
const RESUME_MAX_OTHER = 2000;
const RESUME_MAX_SECTIONS_BYTES = 1 << 20;
const EVIDENCE_MAX_DESCRIPTION = 4000;
const EVIDENCE_MAX_TAGS = 50;
const EVIDENCE_MAX_LINK = 2000;
const EVIDENCE_MAX_ATTACHMENT_BYTES = 20 << 20;

function byteLength(value: string): number {
  return new TextEncoder().encode(value).byteLength;
}

export function emptyResumeSections(): ResumeSections {
  return { summary: "", experience: [], education: [], projects: [], skills: [], certifications: [], other: [] };
}

function resumeSectionsIssue(sections: ResumeSections): string | null {
  if (!sections || typeof sections !== "object") return "The résumé sections are missing.";
  if (byteLength(sections.summary ?? "") > RESUME_MAX_SUMMARY) return "The summary is too long (4,000 characters maximum).";
  for (const key of ["experience", "education", "projects", "certifications"] as const) {
    const entries = sections[key];
    if (!Array.isArray(entries) || entries.length > RESUME_MAX_ENTRIES) return `Too many ${key} entries (100 maximum).`;
    for (const entry of entries) {
      if (!entry || typeof entry.title !== "string" || !entry.title.trim() || byteLength(entry.title) > RESUME_MAX_TITLE) {
        return `Each ${key} entry needs a title of at most 300 characters.`;
      }
      if (byteLength(entry.subtitle ?? "") > RESUME_MAX_SUBTITLE || byteLength(entry.dates ?? "") > RESUME_MAX_DATES) {
        return `A ${key} subtitle or date is too long.`;
      }
      const details = entry.details ?? [];
      if (!Array.isArray(details) || details.length > RESUME_MAX_DETAILS) return `Too many details in a ${key} entry.`;
      for (const detail of details) {
        if (!detail.trim() || byteLength(detail) > RESUME_MAX_DETAIL) return `A ${key} detail must be non-empty and at most 1,000 characters.`;
      }
    }
  }
  if (!Array.isArray(sections.skills) || sections.skills.length > RESUME_MAX_SKILLS) return "Too many skills (200 maximum).";
  for (const skill of sections.skills) {
    if (!skill.trim() || byteLength(skill) > RESUME_MAX_SKILL) return "A skill must be non-empty and at most 100 characters.";
  }
  if (!Array.isArray(sections.other) || sections.other.length > RESUME_MAX_OTHER) return "Too many unplaced lines (2,000 maximum).";
  for (const line of sections.other) {
    if (!line.trim() || byteLength(line) > RESUME_MAX_LINE) return "An unplaced line must be non-empty and at most 2,000 characters.";
  }
  if (byteLength(JSON.stringify(sections)) > RESUME_MAX_SECTIONS_BYTES) return "This résumé is too large to save (1 MiB maximum).";
  return null;
}

// readResumeFile decodes bytes strictly. A malformed or oversized file is
// rejected before a request; PDF/DOCX fidelity is deliberately not attempted.
export async function readResumeFile(file: File): Promise<ResumeExtractInput> {
  const name = file.name;
  if (!/\.(txt|md)$/i.test(name) || name.length > RESUME_MAX_FILE_NAME || /[\\/]/.test(name)) {
    throw new Error("Only .txt and .md résumé files are supported.");
  }
  const bytes = await file.arrayBuffer();
  if (bytes.byteLength > RESUME_MAX_BYTES) throw new Error("This résumé file is too large. The limit is 1 MiB.");
  try {
    return { text: new TextDecoder("utf-8", { fatal: true }).decode(bytes), file_name: name };
  } catch {
    throw new Error("This file is not valid UTF-8. Save it as UTF-8 and try again.");
  }
}

export async function extractResumeSections(token: string, input: ResumeExtractInput): Promise<ResumeSections> {
  if (!input.text.trim()) throw new Error("Paste résumé text or choose a .txt/.md file first.");
  if (byteLength(input.text) > RESUME_MAX_BYTES) throw new Error("This résumé text is too large. The limit is 1 MiB.");
  const lines = input.text.split("\n");
  if (lines.length > RESUME_MAX_LINES || lines.some((line) => byteLength(line) > RESUME_MAX_LINE)) {
    throw new Error("This résumé text has too many lines or a line that is too long.");
  }
  if (input.file_name && (
    !/\.(txt|md)$/i.test(input.file_name) ||
    byteLength(input.file_name) > RESUME_MAX_FILE_NAME ||
    /[\\/]/.test(input.file_name)
  )) {
    throw new Error("Only .txt and .md résumé files are supported.");
  }
  return request("/api/resume/extract", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

// An unset master is answered with 404 by the API. That is an honest empty
// state, not a failure, and is the only 404 this read maps to null.
export async function getResumeMaster(token: string): Promise<ResumeMaster | null> {
  const response = await authenticatedResponse("/api/resume/master", token);
  if (response.status === 404) return null;
  throwRequestError(response);
  return response.json();
}

export class ResumeStaleError extends Error {
  readonly resumeStale = true;

  constructor(message = "The saved master changed since you reviewed it. Reload it and review again before saving.") {
    super(message);
    this.name = "ResumeStaleError";
  }
}

export function isResumeStaleError(error: unknown): boolean {
  if (error instanceof Error && (error as Error & { resumeStale?: boolean }).resumeStale === true) return true;
  return error instanceof Error && /stale|changed since/i.test(error.message);
}

export async function saveResumeMaster(
  token: string,
  sections: ResumeSections,
  expectedUpdatedAt: string,
): Promise<ResumeMaster> {
  const issue = resumeSectionsIssue(sections);
  if (issue) throw new Error(issue);
  const response = await authenticatedResponse("/api/resume/master", token, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      sections,
      confirm: true,
      expected_updated_at: String(expectedUpdatedAt ?? ""),
    }),
  });
  if (response.status === 409) throw new ResumeStaleError();
  throwRequestError(response);
  return response.json();
}

export const EVIDENCE_TYPES = ["project", "internship", "coursework", "certification", "other"] as const;
export type EvidenceType = (typeof EVIDENCE_TYPES)[number];

// Narrowing a form value to the closed set keeps unknown values out of the
// request instead of asking the API to reject a guess.
export function toEvidenceType(value: string): EvidenceType {
  return EVIDENCE_TYPES.includes(value as EvidenceType) ? value as EvidenceType : "other";
}

export type EvidenceAttachment = { file_name: string; size_bytes: number; content_type: string };
export type EvidenceInput = {
  type: EvidenceType;
  title: string;
  description: string;
  dates: string;
  skills: string[];
  link: string;
  attachment?: EvidenceAttachment | null;
};
export type EvidenceItem = EvidenceInput & { id: string; created_at: string; updated_at: string };
// A patch carries only changed keys; an explicit attachment: null clears the
// metadata the caller previously recorded.
export type EvidencePatch = Partial<Pick<EvidenceInput, "type" | "title" | "description" | "dates" | "skills" | "link">> & {
  attachment?: EvidenceAttachment | null;
};
export type EvidenceList = { items: EvidenceItem[]; count: number };

export function parseEvidenceSkills(value: string): string[] {
  return [...new Set(value.split(/[,;|·]/).map((part) => part.trim()).filter(Boolean))];
}

export function resumeLinkIssue(link: string): string | null {
  if (!link) return null;
  if (byteLength(link) > EVIDENCE_MAX_LINK || /[\u0000-\u001f\u007f]/.test(link)) {
    return "The link must be at most 2,000 characters and contain no control characters.";
  }
  try {
    const parsed = new URL(link);
    if (!parsed.host || (parsed.protocol !== "http:" && parsed.protocol !== "https:")) {
      return "The link must be a full http:// or https:// URL.";
    }
  } catch {
    return "The link must be a full http:// or https:// URL.";
  }
  return null;
}

export function evidenceFieldsIssue(fields: Partial<EvidenceInput>): string | null {
  if (fields.type !== undefined && !EVIDENCE_TYPES.includes(fields.type as EvidenceType)) {
    return "Choose one of the supported evidence types.";
  }
  if (fields.title !== undefined && (!fields.title.trim() || byteLength(fields.title) > RESUME_MAX_TITLE)) {
    return "Give this item a title of at most 300 characters.";
  }
  if (fields.description !== undefined && byteLength(fields.description) > EVIDENCE_MAX_DESCRIPTION) {
    return "The description is too long (4,000 characters maximum).";
  }
  if (fields.dates !== undefined && byteLength(fields.dates) > RESUME_MAX_DATES) {
    return "The dates are too long (200 characters maximum).";
  }
  if (fields.skills !== undefined) {
    if (!Array.isArray(fields.skills) || fields.skills.length > EVIDENCE_MAX_TAGS) return "Too many skills (50 maximum).";
    for (const skill of fields.skills) {
      if (!skill.trim() || byteLength(skill) > RESUME_MAX_SKILL) return "A skill must be non-empty and at most 100 characters.";
    }
  }
  if (fields.link !== undefined) {
    const issue = resumeLinkIssue(fields.link);
    if (issue) return issue;
  }
  if (fields.attachment !== undefined && fields.attachment !== null) {
    const attachment = fields.attachment;
    if (!attachment.file_name.trim() || byteLength(attachment.file_name) > 200 || /[\\/]/.test(attachment.file_name)) {
      return "The attachment file name must be a bare name of at most 200 characters.";
    }
    if (!Number.isInteger(attachment.size_bytes) || attachment.size_bytes < 1 || attachment.size_bytes > EVIDENCE_MAX_ATTACHMENT_BYTES) {
      return "The attachment size must be a whole number of bytes between 1 and 20 MiB.";
    }
    if (byteLength(attachment.content_type) < 3 || byteLength(attachment.content_type) > 100 ||
      !/^[A-Za-z0-9!#$&^_.+-]+\/[A-Za-z0-9!#$&^_.+-]+$/.test(attachment.content_type)) {
      return "The attachment content type must be a bare type/subtype such as text/plain.";
    }
  }
  return null;
}

// Evidence has no version stamp. A 404 on a write means the row was removed
// elsewhere, so the UI must reload rather than keep an outdated editor open.
async function evidenceRequest<T>(path: string, token: string, init: RequestInit = {}): Promise<T> {
  const response = await authenticatedResponse(path, token, init);
  if (response.status === 404) throw new Error("That evidence item was not found. Reload the library.");
  throwRequestError(response);
  if (response.status === 204) return undefined as T;
  return response.json();
}

export async function listResumeEvidence(token: string, limit = 50): Promise<EvidenceList> {
  if (!Number.isInteger(limit) || limit < 1 || limit > 100) {
    throw new Error("The evidence limit must be a whole number between 1 and 100.");
  }
  return evidenceRequest(`/api/resume/evidence?${new URLSearchParams({ limit: String(limit) })}`, token);
}

export function getResumeEvidence(token: string, id: string): Promise<EvidenceItem> {
  if (!id.trim()) throw new Error("Choose an evidence item first.");
  return evidenceRequest(`/api/resume/evidence/${encodeURIComponent(id)}`, token);
}

export async function createResumeEvidence(token: string, input: EvidenceInput): Promise<EvidenceItem> {
  const issue = evidenceFieldsIssue(input);
  if (issue) throw new Error(issue);
  return evidenceRequest("/api/resume/evidence", token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

export async function updateResumeEvidence(token: string, id: string, patch: EvidencePatch): Promise<EvidenceItem> {
  if (!id.trim()) throw new Error("Choose an evidence item first.");
  if (Object.keys(patch).length === 0) throw new Error("Change a field before saving this evidence item.");
  const issue = evidenceFieldsIssue(patch);
  if (issue) throw new Error(issue);
  return evidenceRequest(`/api/resume/evidence/${encodeURIComponent(id)}`, token, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(patch),
  });
}

export async function deleteResumeEvidence(token: string, id: string): Promise<void> {
  if (!id.trim()) throw new Error("Choose an evidence item first.");
  return evidenceRequest(`/api/resume/evidence/${encodeURIComponent(id)}`, token, { method: "DELETE" });
}
