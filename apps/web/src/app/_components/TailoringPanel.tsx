"use client";

import { useCallback, useEffect, useState } from "react";
import {
  createJobSnapshot, createJobSnapshotFromSavedURL, createTailoredVersion, createTailoringEstimate, decideTailoringSuggestion,
  downloadTailoredMarkdown, downloadTailoredPDF, generateTailoring, getAIBudget, getResumeMaster, getTailoringProviders,
  listResumeEvidence, listTailoredVersions, listTailoringRequests, setAIBudget, setTailoringConsent,
  type AIBudget, type ResumeSections, type TailoredVersion, type TailoringEstimate, type TailoringProvider,
  type TailoringRequest, type TailoringSuggestion,
} from "@/lib/api";
import { matchJobToResume } from "@/lib/jobMatch";

export function TailoringPanel({ applicationId, getToken }: { applicationId: string; getToken: () => Promise<string> }) {
  const [provider, setProvider] = useState<TailoringProvider | null>(null);
  const [jobFetchEnabled, setJobFetchEnabled] = useState(false);
  const [budget, setBudget] = useState<AIBudget | null>(null);
  const [masterUpdatedAt, setMasterUpdatedAt] = useState("");
  const [masterSections, setMasterSections] = useState<ResumeSections | null>(null);
  const [evidenceText, setEvidenceText] = useState<string[]>([]);
  const [evidenceTitles, setEvidenceTitles] = useState<Record<string, string>>({});
  const [versions, setVersions] = useState<TailoredVersion[]>([]);
  const [requests, setRequests] = useState<TailoringRequest[]>([]);
  const [jobText, setJobText] = useState("");
  const [confirmURLFetch, setConfirmURLFetch] = useState(false);
  const [estimate, setEstimate] = useState<TailoringEstimate | null>(null);
  const [snapshotId, setSnapshotId] = useState("");
  const [budgetDraft, setBudgetDraft] = useState("");
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const reload = useCallback(async () => {
    const token = await getToken();
    const [providers, nextBudget, master, nextRequests, nextVersions] = await Promise.all([
      getTailoringProviders(token), getAIBudget(token), getResumeMaster(token),
      listTailoringRequests(token, applicationId), listTailoredVersions(token, applicationId),
    ]);
    setProvider(providers.providers.find((item) => item.operations.some((operation) => operation.operation === "tailor_resume")) ?? null);
    setJobFetchEnabled(providers.job_fetch_enabled);
    setBudget(nextBudget);
    setBudgetDraft(String(nextBudget.limit_units));
    setMasterUpdatedAt(master?.updated_at ?? "");
    setMasterSections(master?.sections ?? null);
    // Evidence only widens the local keyword match, so a failure to read it
    // leaves the match based on the master résumé alone.
    const evidence = await listResumeEvidence(token, 100).catch(() => null);
    setEvidenceText(evidence ? evidence.items.flatMap((item) => [item.title, item.description, ...item.skills]) : []);
    setEvidenceTitles(Object.fromEntries((evidence?.items ?? []).map((item) => [item.id, item.title])));
    setRequests(nextRequests.items);
    setVersions(nextVersions.items);
  }, [applicationId, getToken]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try { await reload(); }
      catch (caught) { if (!cancelled) setError(caught instanceof Error ? caught.message : "Tailoring could not be loaded."); }
      finally { if (!cancelled) setLoading(false); }
    })();
    return () => { cancelled = true; };
  }, [reload]);

  const jobMatch = masterSections && jobText.trim() ? matchJobToResume(jobText, masterSections, evidenceText) : null;
  const operation = provider?.operations.find((item) => item.operation === "tailor_resume");
  const estimatedCost = estimate?.units ?? Number.POSITIVE_INFINITY;
  const canGenerate = !!provider?.available && !!operation?.enabled && !!estimate && !!snapshotId &&
    !!budget && budget.spent_units + estimatedCost <= budget.limit_units;

  async function refreshRequests(token: string) {
    setRequests((await listTailoringRequests(token, applicationId)).items);
  }

  // refresh reads back only what the action can have changed.
  async function run(action: (token: string) => Promise<unknown>, success: string, refresh?: (token: string) => Promise<unknown>) {
    setBusy(true); setError(""); setNotice("");
    try { const token = await getToken(); await action(token); await refresh?.(token); setNotice(success); }
    catch (caught) { setError(caught instanceof Error ? caught.message : "The request could not be completed."); }
    finally { setBusy(false); }
  }

  async function estimateCost() {
    if (!jobText.trim() || !masterUpdatedAt || !provider || !operation?.enabled) return;
    setBusy(true); setError(""); setNotice(""); setEstimate(null); setSnapshotId("");
    try {
      const token = await getToken();
      const snapshot = await createJobSnapshot(token, applicationId, jobText);
      const nextEstimate = await createTailoringEstimate(token, applicationId, snapshot.id, masterUpdatedAt);
      setSnapshotId(snapshot.id); setEstimate(nextEstimate);
      setNotice("Estimate ready. Review the provider-unit estimate and expiry before generating.");
    } catch (caught) { setError(caught instanceof Error ? caught.message : "The estimate could not be created."); }
    finally { setBusy(false); }
  }

  async function estimateFromSavedURL() {
    if (!confirmURLFetch || !masterUpdatedAt || !provider || !operation?.enabled || !jobFetchEnabled) return;
    setBusy(true); setError(""); setNotice(""); setEstimate(null); setSnapshotId("");
    try {
      const token = await getToken();
      const snapshot = await createJobSnapshotFromSavedURL(token, applicationId, true);
      const nextEstimate = await createTailoringEstimate(token, applicationId, snapshot.id, masterUpdatedAt);
      setSnapshotId(snapshot.id); setEstimate(nextEstimate);
      setNotice("Saved job posting fetched. Review the provider-unit estimate and expiry before generating.");
    } catch (caught) { setError(caught instanceof Error ? caught.message : "The estimate could not be created."); }
    finally { setBusy(false); }
  }

  async function generate() {
    if (!estimate || !canGenerate) return;
    if (Date.parse(estimate.expires_at) <= Date.now()) {
      setEstimate(null);
      setSnapshotId("");
      setError("This estimate expired. Create a new estimate before generating.");
      return;
    }
    const estimateId = estimate.estimate_id;
    await run(
      async (token) => { const result = await generateTailoring(token, estimateId, applicationId, snapshotId); setEstimate(null); setRequests((current) => [result, ...current]); },
      "Suggestions generated. Review each one and choose an action.",
      async (token) => { await Promise.all([refreshRequests(token), getAIBudget(token).then(setBudget)]); },
    );
  }

  function decide(id: string, decision: "accepted" | "rejected" | "edited", success: string, text?: string) {
    void run((token) => decideTailoringSuggestion(token, id, decision, text), success, refreshRequests);
  }

  async function saveVersion(requestId: string) {
    await run((token) => createTailoredVersion(token, requestId), "Tailored version saved. It is separate from your master résumé.",
      async (token) => setVersions((await listTailoredVersions(token, applicationId)).items));
  }

  async function download(version: TailoredVersion, format: "markdown" | "pdf") {
    setError("");
    try {
      const blob = format === "pdf"
        ? await downloadTailoredPDF(await getToken(), version.id)
        : await downloadTailoredMarkdown(await getToken(), version.id);
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement("a"); anchor.href = url; anchor.download = `tailored-resume.${format === "pdf" ? "pdf" : "md"}`; anchor.click();
      // Revoking right after the click can cancel the download.
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (caught) { setError(caught instanceof Error ? caught.message : "The export could not be downloaded."); }
  }

  if (loading) return <section className="resume-panel" aria-busy="true"><h2>Tailor résumé</h2><p role="status">Loading tailoring settings…</p></section>;

  return <section className="resume-panel" aria-labelledby="tailoring-heading" aria-busy={busy}>
    <h2 id="tailoring-heading">Tailor résumé for this role</h2>
    <p className="muted">Paste a job description to create a private snapshot. Job text and résumé evidence may be sent to the configured provider only after you enable consent and review an estimate. No application is submitted and your master résumé is never changed.</p>
    {error && <p className="message error-message" role="alert">{error}</p>}
    {notice && <p className="message success-message" role="status">{notice}</p>}
    {!provider?.available && <p className="message" role="status">Tailoring is unavailable: no provider is configured. No provider calls can be made.</p>}
    {provider?.available && <>
      <h3>Provider consent and monthly budget</h3>
      <p>{provider.id} · {provider.model}</p>
      <label><input type="checkbox" checked={operation?.enabled ?? false} disabled={busy} onChange={(event) => {
        // Read now: React resets the box before run() has fetched the token.
        const enabled = event.target.checked;
        void run((token) => setTailoringConsent(token, provider.id, "tailor_resume", enabled), enabled ? "Provider consent enabled." : "Provider consent disabled.", async (token) => {
          const next = await getTailoringProviders(token);
          setProvider(next.providers.find((item) => item.operations.some((entry) => entry.operation === "tailor_resume")) ?? null);
        });
      }} /> Allow this provider to tailor my résumé for this operation</label>
      <p className="muted">Consent is saved for this provider and operation. The estimate is still required for every generation.</p>
      <form onSubmit={(event) => { event.preventDefault(); const limit = Number(budgetDraft); if (Number.isSafeInteger(limit) && limit >= 0) void run(async (token) => { const next = await setAIBudget(token, budget?.month ?? "", limit); setBudget(next); }, "Monthly budget saved."); else setError("Enter a non-negative whole number of provider units."); }}>
        <label htmlFor="tailoring-budget">Monthly budget (provider units)</label>
        <input id="tailoring-budget" type="number" min="0" step="1" value={budgetDraft} onChange={(event) => setBudgetDraft(event.target.value)} />
        <p className="muted">Spent this month: {budget?.spent_units ?? 0} units · Limit: {budget?.limit_units ?? 0} units</p>
        <button className="button quiet" type="submit" disabled={busy}>Save budget</button>
      </form>
    </>}
    <h3>Job description</h3>
    {!masterUpdatedAt && <p className="message" role="status">Save a master résumé before creating a tailoring estimate.</p>}
    <label htmlFor="tailoring-job-text">Paste job description</label>
    <textarea id="tailoring-job-text" rows={8} maxLength={262144} value={jobText} onChange={(event) => { setJobText(event.target.value); setEstimate(null); setSnapshotId(""); }} placeholder="Paste the job description here." />
    {jobMatch && <div className="message job-match" aria-live="polite">
      <h4>Keyword match (checked in your browser)</h4>
      {jobMatch.percent === null ? <p>No distinctive keywords were found in this text.</p> : <>
        <p><strong>{jobMatch.percent}%</strong> of this posting&apos;s top keywords already appear in your master résumé or evidence library.</p>
        <p>Found: {jobMatch.matched.length ? jobMatch.matched.join(", ") : "none"}</p>
        <p>Not found: {jobMatch.missing.length ? jobMatch.missing.join(", ") : "none"}</p>
        <p className="muted">This is a reading aid, not a hiring prediction. Add a missing keyword only if it is true for you.</p>
      </>}
    </div>}
    <button className="button primary" type="button" disabled={busy || !provider?.available || !operation?.enabled || !masterUpdatedAt || !jobText.trim()} onClick={() => void estimateCost()}>Get cost estimate</button>
    {jobFetchEnabled ? <div className="resume-actions">
      <label><input id="tailoring-url-confirm" type="checkbox" checked={confirmURLFetch} disabled={busy} onChange={(event) => setConfirmURLFetch(event.target.checked)} /> I confirm Hireloop may fetch the posting link saved to this application and save its text as a private snapshot.</label>
      <button className="button quiet" type="button" disabled={busy || !provider?.available || !operation?.enabled || !masterUpdatedAt || !confirmURLFetch} onClick={() => void estimateFromSavedURL()}>Fetch saved job posting</button>
    </div> : <p className="muted">Fetching saved job links is disabled by server configuration. You can paste the job description instead.</p>}
    {estimate && <div className="message" aria-live="polite"><p><strong>Estimate: {estimate.cost_display}</strong></p><p>{estimate.tokens_in} input and {estimate.tokens_out} output tokens · Expires {new Date(estimate.expires_at).toLocaleString()}</p><p>This is an estimate in provider units, not a real price.</p></div>}
    {estimate && budget && budget.spent_units + estimate.units > budget.limit_units && <p className="message" role="status">This estimate exceeds the remaining monthly budget. Raise the budget before generating.</p>}
    <button className="button primary" type="button" disabled={busy || !canGenerate} onClick={() => void generate()}>Generate suggestions</button>

    <h3>Suggestions</h3>
    {requests.length === 0 && <p className="muted">No suggestions generated for this application yet.</p>}
    {requests.map((request) => <section key={request.id} aria-labelledby={`tailoring-request-${request.id}`}>
      <h4 id={`tailoring-request-${request.id}`}>Review from {new Date(request.generated_at).toLocaleString()}</h4>
      {request.suggestions.map((item: TailoringSuggestion) => <article className="resume-review" key={item.id}>
        <h4>{item.suggestion.section}: {item.suggestion.type.replaceAll("_", " ")}</h4>
        {item.suggestion.original && <p><strong>Current:</strong> {item.suggestion.original}</p>}
        <p><strong>Suggested:</strong> {item.suggestion.proposed}</p>
        <p>{item.suggestion.reason}</p>
        <p><strong>Evidence:</strong> {item.suggestion.evidence_refs.map((ref) => evidenceTitles[ref] ?? ref).join(", ")}</p>
        <p><strong>Matched job keywords:</strong> {item.suggestion.matched_keywords.join(", ") || "None"} · Confidence: {item.suggestion.confidence} (advisory)</p>
        {item.decision ? <p role="status">Decision: {item.decision.decision}{item.decision.edited_proposed ? ` — ${item.decision.edited_proposed}` : ""}</p> : <>
          <label htmlFor={`suggestion-edit-${item.id}`}>Edit suggested text before accepting (optional)</label>
          <textarea id={`suggestion-edit-${item.id}`} rows={3} value={edits[item.id] ?? item.suggestion.proposed} onChange={(event) => setEdits((current) => ({ ...current, [item.id]: event.target.value }))} />
          <div className="resume-actions">
            <button className="button primary" disabled={busy} onClick={() => decide(item.id, "accepted", "Suggestion accepted.")}>Accept</button>
            <button className="button quiet" disabled={busy} onClick={() => decide(item.id, "edited", "Edited suggestion saved.", edits[item.id] ?? item.suggestion.proposed)}>Save edit</button>
            <button className="button quiet" disabled={busy} onClick={() => decide(item.id, "rejected", "Suggestion rejected.")}>Reject</button>
          </div>
        </>}
      </article>)}
      {request.suggestions.every((item) => !!item.decision) && request.suggestions.some((item) => item.decision?.decision !== "rejected") &&
        !versions.some((version) => version.request_id === request.id) && <button className="button primary" disabled={busy} onClick={() => void saveVersion(request.id)}>Save tailored version</button>}
    </section>)}

    <h3>Saved tailored versions</h3>
    {versions.length === 0 ? <p className="muted">No tailored versions saved yet.</p> : <ul>{versions.map((version) => <li key={version.id}>Saved {new Date(version.created_at).toLocaleString()} <button className="button quiet" type="button" onClick={() => void download(version, "markdown")}>Download Markdown</button> <button className="button quiet" type="button" onClick={() => void download(version, "pdf")}>Download PDF</button></li>)}</ul>}
  </section>;
}
