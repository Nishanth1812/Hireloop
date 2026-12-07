// Job discovery client. Listings come only from configured sources; this module
// never builds an application-submitting link. Every listing URL is a read-only
// view of the source posting and is opened in a new tab by the UI.

export type DiscoveryRemotePolicy = "" | "on_site" | "hybrid" | "remote" | "unspecified";

export type DiscoveryAttribution = {
  source_id: string;
  source_name: string;
  fetched_at: string;
  listing_url: string;
};

export type DiscoveryListing = {
  id: string;
  source_id: string;
  source_name: string;
  title: string;
  company: string;
  location: string;
  remote_policy: DiscoveryRemotePolicy;
  salary_min?: number | null;
  salary_max?: number | null;
  salary_currency?: string;
  visa_sponsorship: "yes" | "no" | "unspecified";
  posted_at?: string | null;
  fetched_at: string;
  freshness_at: string;
  listing_url: string;
  keywords: string[];
  duplicate_count: number;
  attributions: DiscoveryAttribution[];
  freshness: "fresh" | "stale";
  match_reasons?: string[];
};

export type DiscoverySource = {
  id: string;
  name: string;
  health: "healthy" | "degraded" | "removed";
};

export type DiscoveryPreferences = {
  role_keywords: string[];
  locations: string[];
  remote_policy: DiscoveryRemotePolicy;
  visa_required: boolean;
  salary_min?: number | null;
  hidden_sources: string[];
  stamp: string;
  updated_at?: string;
};

export type DiscoveryPage = {
  items: DiscoveryListing[];
  sources: DiscoverySource[];
  degraded_sources: DiscoverySource[];
  no_sources_configured: boolean;
  preferences: DiscoveryPreferences;
};

export type DiscoverySaveResult = {
  application: { id: string; company: string; role: string; status: string };
  attribution: DiscoveryAttribution[];
  already_saved: boolean;
};

export type DiscoveryPreferencesInput = Omit<DiscoveryPreferences, "stamp" | "updated_at"> & { stamp: string };

// The server bounds these lists; the client rejects the same values before a
// request is sent so the owner sees the reason next to the field.
export const DISCOVERY_MAX_LIST_ITEMS = 50;
export const DISCOVERY_MAX_VALUE_LENGTH = 100;

// DiscoveryHTTPError carries the status so the UI can tell a stale preference
// stamp (409) from an unavailable feature (503) without parsing messages.
export class DiscoveryHTTPError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = "DiscoveryHTTPError";
    this.status = status;
  }
}

function messageForStatus(status: number): string {
  if (status === 400) return "The API rejected these values. Check the highlighted fields and try again.";
  if (status === 401) return "Your session has expired. Sign out and sign in again.";
  if (status === 404) return "That listing is no longer available.";
  if (status === 409) return "These preferences changed in another window. Reload them, then save again.";
  if (status === 503) return "Job discovery is unavailable right now. Your tracker is unaffected.";
  return `Could not complete the request (${status}).`;
}

async function discoveryRequest<T>(path: string, token: string, init: RequestInit = {}): Promise<T> {
  if (!token) throw new Error("Your session is unavailable. Please sign in again.");
  let response: Response;
  try {
    response = await fetch(path, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } });
  } catch {
    throw new DiscoveryHTTPError(503, messageForStatus(503));
  }
  if (!response.ok) throw new DiscoveryHTTPError(response.status, messageForStatus(response.status));
  return response.json() as Promise<T>;
}

export function listDiscovery(token: string): Promise<DiscoveryPage> {
  return discoveryRequest<DiscoveryPage>("/api/discovery", token);
}

export function saveDiscoveryPreferences(token: string, input: DiscoveryPreferencesInput): Promise<DiscoveryPreferences> {
  return discoveryRequest<DiscoveryPreferences>("/api/discovery/preferences", token, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
}

// saveDiscoveryListing sends only the confirmed listing ID. The server creates
// a SAVED tracker entry and nothing else.
export function saveDiscoveryListing(token: string, listingID: string): Promise<DiscoverySaveResult> {
  return discoveryRequest<DiscoverySaveResult>(`/api/discovery/listings/${encodeURIComponent(listingID)}/save`, token, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ confirm: true }),
  });
}

export function remotePolicyLabel(policy: DiscoveryRemotePolicy): string | null {
  switch (policy) {
    case "on_site": return "On site";
    case "hybrid": return "Hybrid";
    case "remote": return "Remote";
    default: return null;
  }
}

// openableListingURL accepts only an absolute HTTPS URL. Anything else is shown
// as text without a link.
export function openableListingURL(raw: string): string | null {
  try {
    const url = new URL(raw);
    return url.protocol === "https:" && url.username === "" && url.password === "" ? url.toString() : null;
  } catch {
    return null;
  }
}

// freshnessLabel states what the timestamp means: a posting date when the source
// provided one, otherwise the day it was last checked. Stale listings are labelled,
// never presented as confirmed open.
export function freshnessLabel(listing: Pick<DiscoveryListing, "freshness" | "posted_at" | "fetched_at">, now: Date): string {
  if (listing.freshness === "stale") return "May be expired. Check the posting before you rely on it.";
  const when = listing.posted_at ?? listing.fetched_at;
  const days = Math.floor((now.getTime() - Date.parse(when)) / 86_400_000);
  const ago = !Number.isFinite(days) || days < 1 ? "today" : days === 1 ? "1 day ago" : `${days} days ago`;
  return listing.posted_at ? `Posted ${ago}` : `Checked ${ago}`;
}

// splitListInput turns a comma-separated field into unique, trimmed values,
// keeping the first spelling of each case-insensitive match.
export function splitListInput(value: string): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const part of value.split(",")) {
    const item = part.trim().replace(/\s+/g, " ");
    const key = item.toLowerCase();
    if (item && !seen.has(key)) {
      seen.add(key);
      result.push(item);
    }
  }
  return result;
}

export function listInputIssue(values: string[], label: string): string | null {
  if (values.length > DISCOVERY_MAX_LIST_ITEMS) return `${label}: use at most ${DISCOVERY_MAX_LIST_ITEMS} values.`;
  if (values.some((value) => value.length > DISCOVERY_MAX_VALUE_LENGTH)) return `${label}: each value must be ${DISCOVERY_MAX_VALUE_LENGTH} characters or fewer.`;
  return null;
}

// parseSalaryMinimum returns null for a blank field and an error message for a
// value the server would reject.
export function parseSalaryMinimum(value: string): { salary: number | null; issue: string | null } {
  const trimmed = value.trim();
  if (trimmed === "") return { salary: null, issue: null };
  const salary = Number(trimmed);
  if (!/^\d+$/.test(trimmed) || !Number.isSafeInteger(salary)) {
    return { salary: null, issue: "Minimum salary must be a whole number of 0 or more." };
  }
  return { salary, issue: null };
}
