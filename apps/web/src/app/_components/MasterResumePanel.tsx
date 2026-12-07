"use client";

import { useEffect, useState } from "react";
import type { ChangeEvent, FormEvent } from "react";
import { isResumeStaleError, readResumeFile } from "@/lib/api";
import type { ResumeEntry, ResumeExtractInput, ResumeMaster, ResumeSections } from "@/lib/api";

export interface MasterResumePanelProps {
  /** Offline extraction preview. Nothing is saved by this call. */
  onExtract: (input: ResumeExtractInput) => Promise<ResumeSections>;
  /** Reads the reviewed master, or null when none has been saved. */
  onLoadMaster: () => Promise<ResumeMaster | null>;
  /** Writes only with an explicit confirmation and the fresh expected stamp. */
  onSave: (sections: ResumeSections, expectedUpdatedAt: string) => Promise<ResumeMaster>;
}

const entrySections = [
  { key: "experience", label: "Experience" },
  { key: "education", label: "Education" },
  { key: "projects", label: "Projects" },
  { key: "certifications", label: "Certifications" },
] as const;
type EntrySection = (typeof entrySections)[number]["key"];

function messageOf(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

// Blank lines the user is still typing are kept in the editor and dropped only
// when the review is sent, so a trailing newline does not glue two lines together.
function splitLines(value: string): string[] {
  return value.split(/\r?\n/);
}
function joinLines(values: string[] | undefined): string {
  return (values ?? []).join("\n");
}
function cleanLines(values: string[] | undefined): string[] {
  return (values ?? []).map((value) => value.trim()).filter(Boolean);
}
function cleanEntries(entries: ResumeEntry[] | undefined): ResumeEntry[] {
  return (entries ?? [])
    .map((entry) => ({
      title: entry.title.trim(),
      subtitle: (entry.subtitle ?? "").trim(),
      dates: (entry.dates ?? "").trim(),
      details: cleanLines(entry.details),
    }))
    .filter((entry) => entry.title !== "");
}
function cleanSections(sections: ResumeSections): ResumeSections {
  return {
    summary: sections.summary.trim(),
    experience: cleanEntries(sections.experience),
    education: cleanEntries(sections.education),
    projects: cleanEntries(sections.projects),
    skills: cleanLines(sections.skills),
    certifications: cleanEntries(sections.certifications),
    other: cleanLines(sections.other),
  };
}

/**
 * Paste or read a .txt/.md file, review deterministic extraction section by
 * section, and save only after a second, explicit confirmation. Extraction
 * invents nothing, stores nothing and leaves unplaced text in Other.
 */
export function MasterResumePanel({ onExtract, onLoadMaster, onSave }: MasterResumePanelProps) {
  const [text, setText] = useState("");
  const [fileName, setFileName] = useState("");
  const [master, setMaster] = useState<ResumeMaster | null>(null);
  const [expectedStamp, setExpectedStamp] = useState("");
  const [draft, setDraft] = useState<ResumeSections | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [loadingMaster, setLoadingMaster] = useState(true);
  const [extracting, setExtracting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [stale, setStale] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const next = await onLoadMaster();
        if (cancelled) return;
        setMaster(next);
        setExpectedStamp(next?.updated_at ?? "");
      } catch (caught) {
        if (!cancelled) setError(messageOf(caught, "The saved master could not be read."));
      } finally {
        if (!cancelled) setLoadingMaster(false);
      }
    })();
    return () => { cancelled = true; };
  }, [onLoadMaster]);

  async function chooseFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0] ?? null;
    setError("");
    setNotice("");
    if (!file) {
      setFileName("");
      return;
    }
    try {
      const input = await readResumeFile(file);
      setText(input.text);
      setFileName(input.file_name ?? "");
      setDraft(null);
      setConfirming(false);
      setStale(false);
    } catch (caught) {
      setFileName("");
      setError(messageOf(caught, "This file could not be read."));
    }
  }

  async function preview(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!text.trim() || extracting) return;
    setExtracting(true);
    setError("");
    setNotice("");
    setDraft(null);
    setConfirming(false);
    setStale(false);
    try {
      const input: ResumeExtractInput = { text, ...(fileName ? { file_name: fileName } : {}) };
      const sections = await onExtract(input);
      setDraft(cleanSections(sections));
      // The stamp comes from the last master read, never from this preview.
      setExpectedStamp(master?.updated_at ?? "");
      setNotice("Preview only. Nothing has been saved; review and correct each section.");
      document.getElementById("resume-summary")?.focus();
    } catch (caught) {
      setError(messageOf(caught, "This text could not be extracted."));
    } finally {
      setExtracting(false);
    }
  }

  function editSaved() {
    if (!master) return;
    setDraft(cleanSections(master.sections));
    setExpectedStamp(master.updated_at);
    setConfirming(false);
    setStale(false);
    setError("");
    setNotice("Editing the saved master. Nothing changes until you confirm.");
    document.getElementById("resume-summary")?.focus();
  }

  function setEntry(section: EntrySection, index: number, patch: Partial<ResumeEntry>) {
    setDraft((previous) => previous ? {
      ...previous,
      [section]: previous[section].map((entry, position) => position === index ? { ...entry, ...patch } : entry),
    } : previous);
  }

  function addEntry(section: EntrySection) {
    setDraft((previous) => previous ? {
      ...previous,
      [section]: [...previous[section], { title: "", subtitle: "", dates: "", details: [] }],
    } : previous);
  }

  function removeEntry(section: EntrySection, index: number) {
    setDraft((previous) => previous ? {
      ...previous,
      [section]: previous[section].filter((_, position) => position !== index),
    } : previous);
  }

  async function confirmSave() {
    if (!draft || saving || stale) return;
    setSaving(true);
    setError("");
    setNotice("");
    try {
      const saved = await onSave(cleanSections(draft), expectedStamp);
      setMaster(saved);
      setExpectedStamp(saved.updated_at);
      setDraft(cleanSections(saved.sections));
      setConfirming(false);
      setNotice("Master résumé saved. The saved version is shown below.");
    } catch (caught) {
      if (isResumeStaleError(caught)) {
        setStale(true);
        setError(`${messageOf(caught, "The saved master changed since this review.")} Reload the master and review it again.`);
      } else {
        setError(messageOf(caught, "The master could not be saved. Nothing was changed."));
      }
      setConfirming(false);
    } finally {
      setSaving(false);
    }
  }

  async function reloadMaster() {
    setLoadingMaster(true);
    setError("");
    setNotice("");
    try {
      const next = await onLoadMaster();
      setMaster(next);
      setExpectedStamp(next?.updated_at ?? "");
      setDraft(next ? cleanSections(next.sections) : null);
      setConfirming(false);
      setStale(false);
      setNotice(next
        ? "Reloaded the latest saved master. Review it again before saving."
        : "No master is saved now. Preview your text again before saving.");
    } catch (caught) {
      setError(messageOf(caught, "The saved master could not be reloaded."));
    } finally {
      setLoadingMaster(false);
    }
  }

  const busy = loadingMaster || extracting || saving;

  return (
    <section className="resume-panel" aria-labelledby="resume-heading" aria-busy={busy}>
      <h2 id="resume-heading">Master résumé</h2>
      <p className="muted">
        Extraction is deterministic and offline: it recognises only known headings, invents no role,
        employer or date, and saves nothing. Text it cannot place stays visible in <strong>Other</strong>
        for you to move. Nothing is stored until you confirm the review.
      </p>
      <p className="muted">
        Paste text or choose a <code>.txt</code> / <code>.md</code> file (up to 1 MiB). PDF and DOCX files
        are not supported here.
      </p>

      {error && <p className="message error-message" role="alert" aria-live="assertive">{error}</p>}
      {notice && <p className="message success-message" role="status" aria-live="polite">{notice}</p>}

      <form onSubmit={(event) => void preview(event)}>
        <label htmlFor="resume-text">Résumé text</label>
        <textarea
          id="resume-text"
          rows={10}
          value={text}
          onChange={(event) => {
            setText(event.target.value);
            setFileName("");
            setError("");
            setNotice("");
          }}
          placeholder="Paste your résumé text, including section headings."
        />
        <label htmlFor="resume-file">Or choose a .txt / .md file</label>
        <input
          id="resume-file"
          type="file"
          accept=".txt,.md,text/plain"
          onChange={(event) => void chooseFile(event)}
        />
        {fileName && <p className="muted">Selected file: {fileName}</p>}
        <button className="button primary" type="submit" disabled={busy || !text.trim()}>
          {extracting ? "Extracting…" : "Preview extraction"}
        </button>
      </form>

      <div className="resume-master-state" role="status" aria-live="polite">
        {loadingMaster ? "Loading the saved master…" : master
          ? <>A reviewed master is saved (updated {master.updated_at}).</>
          : "No master has been saved yet."}
      </div>
      <div className="resume-actions">
        <button className="button quiet" type="button" disabled={busy || !master} onClick={editSaved}>
          Edit saved master
        </button>
        <button className="button quiet" type="button" disabled={loadingMaster} onClick={() => void reloadMaster()}>
          Reload master
        </button>
      </div>

      {draft && (
        <div className="resume-review" aria-labelledby="resume-review-heading">
          <h3 id="resume-review-heading">Review extracted sections</h3>
          <p className="field-hint">Correct any section below. Nothing is saved until you confirm.</p>

          <label htmlFor="resume-summary">Summary</label>
          <textarea
            id="resume-summary"
            rows={4}
            value={draft.summary}
            onChange={(event) => setDraft({ ...draft, summary: event.target.value })}
          />

          {entrySections.map(({ key, label }) => (
            <fieldset className="resume-entry-group" key={key}>
              <legend>{label}</legend>
              {draft[key].length === 0 && <p className="muted">No {label.toLowerCase()} entries were placed.</p>}
              {draft[key].map((entry, index) => (
                <div className="resume-entry" key={`${key}-${index}`}>
                  <label htmlFor={`resume-${key}-title-${index}`}>Title</label>
                  <input
                    id={`resume-${key}-title-${index}`}
                    value={entry.title}
                    onChange={(event) => setEntry(key, index, { title: event.target.value })}
                  />
                  <label htmlFor={`resume-${key}-subtitle-${index}`}>Subtitle</label>
                  <input
                    id={`resume-${key}-subtitle-${index}`}
                    value={entry.subtitle ?? ""}
                    onChange={(event) => setEntry(key, index, { subtitle: event.target.value })}
                  />
                  <label htmlFor={`resume-${key}-dates-${index}`}>Dates</label>
                  <input
                    id={`resume-${key}-dates-${index}`}
                    value={entry.dates ?? ""}
                    onChange={(event) => setEntry(key, index, { dates: event.target.value })}
                  />
                  <label htmlFor={`resume-${key}-details-${index}`}>Details (one per line)</label>
                  <textarea
                    id={`resume-${key}-details-${index}`}
                    rows={3}
                    value={joinLines(entry.details)}
                    onChange={(event) => setEntry(key, index, { details: splitLines(event.target.value) })}
                  />
                  <button
                    className="button quiet"
                    type="button"
                    aria-label={`Remove ${label} entry ${index + 1}`}
                    onClick={() => removeEntry(key, index)}
                  >
                    Remove entry
                  </button>
                </div>
              ))}
              <button className="button quiet" type="button" onClick={() => addEntry(key)}>Add {label.toLowerCase()} entry</button>
            </fieldset>
          ))}

          <label htmlFor="resume-skills">Skills (one per line)</label>
          <textarea
            id="resume-skills"
            rows={4}
            value={joinLines(draft.skills)}
            onChange={(event) => setDraft({ ...draft, skills: splitLines(event.target.value) })}
          />

          <label htmlFor="resume-other">Other — unplaced text, kept verbatim (one line per entry)</label>
          <textarea
            id="resume-other"
            rows={5}
            value={joinLines(draft.other)}
            onChange={(event) => setDraft({ ...draft, other: splitLines(event.target.value) })}
          />

          {confirming ? (
            <div className="resume-confirm">
              <p className="field-hint" id="resume-confirm-help">
                This saves the reviewed sections as your master. The stamp from the last master read is
                sent with the confirmation; if the master changed meanwhile, the save is rejected.
              </p>
              <button
                className="button primary"
                type="button"
                disabled={saving || stale}
                aria-describedby="resume-confirm-help"
                onClick={() => void confirmSave()}
              >
                {saving ? "Saving…" : "Confirm save"}
              </button>
              <button className="button quiet" type="button" disabled={saving} onClick={() => setConfirming(false)}>
                Keep editing
              </button>
            </div>
          ) : (
            <div className="resume-actions">
              <button className="button primary" type="button" disabled={saving || stale}
                onClick={() => { setError(""); setConfirming(true); }}>
                Review &amp; confirm
              </button>
              <button className="button quiet" type="button" disabled={saving} onClick={() => { setDraft(null); setConfirming(false); }}>
                Discard review
              </button>
            </div>
          )}
          {stale && (
            <button className="button quiet" type="button" disabled={loadingMaster} onClick={() => void reloadMaster()}>
              Reload master and review again
            </button>
          )}
        </div>
      )}
    </section>
  );
}
