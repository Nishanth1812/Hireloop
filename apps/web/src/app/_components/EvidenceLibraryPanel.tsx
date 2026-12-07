"use client";

import { useEffect, useState } from "react";
import type { FormEvent } from "react";
import {
  EVIDENCE_TYPES,
  evidenceFieldsIssue,
  parseEvidenceSkills,
  toEvidenceType,
} from "@/lib/api";
import type {
  EvidenceAttachment, EvidenceInput, EvidenceItem, EvidenceList, EvidencePatch, EvidenceType,
} from "@/lib/api";

export interface EvidenceLibraryPanelProps {
  onList: (limit: number) => Promise<EvidenceList>;
  onCreate: (input: EvidenceInput) => Promise<EvidenceItem>;
  onUpdate: (id: string, patch: EvidencePatch) => Promise<EvidenceItem>;
  onRemove: (id: string) => Promise<void>;
}

const LIMIT = 50;

type EvidenceForm = {
  type: EvidenceType;
  title: string;
  description: string;
  dates: string;
  skills: string;
  link: string;
  attachmentName: string;
  attachmentSize: string;
  attachmentType: string;
};

function messageOf(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

function emptyForm(): EvidenceForm {
  return {
    type: "other", title: "", description: "", dates: "", skills: "", link: "",
    attachmentName: "", attachmentSize: "", attachmentType: "",
  };
}

function formFrom(item: EvidenceItem): EvidenceForm {
  return {
    type: item.type,
    title: item.title,
    description: item.description,
    dates: item.dates,
    skills: item.skills.join(", "),
    link: item.link,
    attachmentName: item.attachment?.file_name ?? "",
    attachmentSize: String(item.attachment?.size_bytes ?? ""),
    attachmentType: item.attachment?.content_type ?? "",
  };
}

function attachmentFrom(form: EvidenceForm): EvidenceAttachment | null {
  const name = form.attachmentName.trim();
  const size = form.attachmentSize.trim();
  const contentType = form.attachmentType.trim();
  if (!name && !size && !contentType) return null;
  return { file_name: name, size_bytes: Number(size), content_type: contentType };
}

function inputFrom(form: EvidenceForm): EvidenceInput {
  const attachment = attachmentFrom(form);
  return {
    type: form.type,
    title: form.title.trim(),
    description: form.description.trim(),
    dates: form.dates.trim(),
    skills: parseEvidenceSkills(form.skills),
    link: form.link.trim(),
    ...(attachment ? { attachment } : {}),
  };
}

function sameSkills(left: string[], right: string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

function sameAttachment(left: EvidenceAttachment | null | undefined, right: EvidenceAttachment | null | undefined): boolean {
  if (!left && !right) return true;
  if (!left || !right) return false;
  return left.file_name === right.file_name &&
    left.size_bytes === right.size_bytes &&
    left.content_type === right.content_type;
}

function patchFrom(form: EvidenceForm, original: EvidenceItem): EvidencePatch {
  const next = inputFrom(form);
  const patch: EvidencePatch = {};
  if (next.type !== original.type) patch.type = next.type;
  if (next.title !== original.title) patch.title = next.title;
  if (next.description !== original.description) patch.description = next.description;
  if (next.dates !== original.dates) patch.dates = next.dates;
  if (!sameSkills(next.skills, original.skills)) patch.skills = next.skills;
  if (next.link !== original.link) patch.link = next.link;
  // An item whose metadata fields were cleared sends an explicit null, so the
  // API removes the metadata instead of silently keeping it.
  if (!sameAttachment(next.attachment, original.attachment)) patch.attachment = next.attachment ?? null;
  return patch;
}

function EvidenceFields({ value, onChange, prefix }: {
  value: EvidenceForm;
  onChange: (patch: Partial<EvidenceForm>) => void;
  prefix: string;
}) {
  return (
    <>
      <label htmlFor={`${prefix}-type`}>Type</label>
      <select id={`${prefix}-type`} value={value.type} onChange={(event) => onChange({ type: toEvidenceType(event.target.value) })}>
        {EVIDENCE_TYPES.map((type) => <option key={type} value={type}>{type}</option>)}
      </select>
      <label htmlFor={`${prefix}-title`}>Title</label>
      <input id={`${prefix}-title`} value={value.title} onChange={(event) => onChange({ title: event.target.value })} />
      <label htmlFor={`${prefix}-description`}>Description</label>
      <textarea id={`${prefix}-description`} rows={3} value={value.description}
        onChange={(event) => onChange({ description: event.target.value })} />
      <label htmlFor={`${prefix}-dates`}>Dates</label>
      <input id={`${prefix}-dates`} value={value.dates} onChange={(event) => onChange({ dates: event.target.value })} />
      <label htmlFor={`${prefix}-skills`}>Skills (separate with commas)</label>
      <input id={`${prefix}-skills`} value={value.skills} onChange={(event) => onChange({ skills: event.target.value })} />
      <label htmlFor={`${prefix}-link`}>Optional link (http or https)</label>
      <input id={`${prefix}-link`} value={value.link} onChange={(event) => onChange({ link: event.target.value })} />
      <fieldset className="evidence-attachment">
        <legend>Attachment metadata (optional)</legend>
        <p className="field-hint">Describe a file you already hold. No bytes are uploaded, stored, opened or parsed.</p>
        <label htmlFor={`${prefix}-attachment-name`}>File name</label>
        <input id={`${prefix}-attachment-name`} value={value.attachmentName}
          onChange={(event) => onChange({ attachmentName: event.target.value })} />
        <label htmlFor={`${prefix}-attachment-size`}>Size in bytes</label>
        <input id={`${prefix}-attachment-size`} type="number" min={1} value={value.attachmentSize}
          onChange={(event) => onChange({ attachmentSize: event.target.value })} />
        <label htmlFor={`${prefix}-attachment-type`}>Content type (for example text/plain)</label>
        <input id={`${prefix}-attachment-type`} value={value.attachmentType}
          onChange={(event) => onChange({ attachmentType: event.target.value })} />
      </fieldset>
    </>
  );
}

/**
 * Owner-authored evidence library. Only explicitly separated skills, an
 * optional http(s) link and attachment metadata are collected; no file bytes
 * are read or uploaded, and every list error keeps its own retry.
 */
export function EvidenceLibraryPanel({ onList, onCreate, onUpdate, onRemove }: EvidenceLibraryPanelProps) {
  const [items, setItems] = useState<EvidenceItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState(false);
  const [busyID, setBusyID] = useState("");
  const [formOpen, setFormOpen] = useState(false);
  const [editingID, setEditingID] = useState("");
  const [form, setForm] = useState<EvidenceForm>(emptyForm);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [reloadKey, setReloadKey] = useState(0);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      setLoading(true);
      setLoadError(false);
      try {
        const result = await onList(LIMIT);
        if (!cancelled) setItems(result.items);
      } catch (caught) {
        if (!cancelled) {
          setItems([]);
          setLoadError(true);
          setError(messageOf(caught, "The evidence library could not be loaded."));
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => { cancelled = true; };
  }, [onList, reloadKey]);

  function reload() {
    setReloadKey((key) => key + 1);
  }

  function openAdd() {
    setError("");
    setNotice("");
    setEditingID("");
    setForm(emptyForm());
    setFormOpen(true);
  }

  function openEdit(item: EvidenceItem) {
    setError("");
    setNotice("");
    setFormOpen(false);
    setBusyID("");
    setEditingID(item.id);
    setForm(formFrom(item));
  }

  function change(patch: Partial<EvidenceForm>) {
    setForm((previous) => ({ ...previous, ...patch }));
  }

  async function saveAdd(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busyID) return;
    const input = inputFrom(form);
    const issue = evidenceFieldsIssue(input);
    if (issue) {
      setError(issue);
      return;
    }
    setBusyID("new");
    setError("");
    setNotice("");
    try {
      await onCreate(input);
      setForm(emptyForm());
      setFormOpen(false);
      setNotice("Evidence item added to your library.");
      reload();
    } catch (caught) {
      setError(messageOf(caught, "This evidence item could not be added."));
    } finally {
      setBusyID("");
    }
  }

  async function saveEdit(event: FormEvent<HTMLFormElement>, original: EvidenceItem) {
    event.preventDefault();
    if (busyID) return;
    const patch = patchFrom(form, original);
    const issue = evidenceFieldsIssue(patch);
    if (issue) {
      setError(issue);
      return;
    }
    if (Object.keys(patch).length === 0) {
      setEditingID("");
      setNotice("No changes to save.");
      return;
    }
    setBusyID(original.id);
    setError("");
    setNotice("");
    try {
      await onUpdate(original.id, patch);
      setEditingID("");
      setNotice("Evidence item updated.");
      reload();
    } catch (caught) {
      setError(messageOf(caught, "This evidence item could not be updated."));
    } finally {
      setBusyID("");
    }
  }

  async function remove(item: EvidenceItem) {
    if (busyID || !window.confirm(`Delete the evidence item “${item.title}”?`)) return;
    setBusyID(item.id);
    setError("");
    setNotice("");
    try {
      await onRemove(item.id);
      setEditingID("");
      setNotice("Evidence item deleted.");
      reload();
    } catch (caught) {
      setError(messageOf(caught, "This evidence item could not be deleted."));
    } finally {
      setBusyID("");
    }
  }

  const staleItem = /not found/i.test(error);

  return (
    <section className="evidence-panel" aria-labelledby="evidence-heading" aria-busy={loading}>
      <h2 id="evidence-heading">Evidence library</h2>
      <p className="muted">
        Add your own projects, internships, coursework, certifications and other work as plain, bounded
        records. Skills use an explicit separator; a link must be a full http(s) URL. Attachment fields
        describe metadata you already hold — no file bytes are uploaded, stored, opened or parsed.
      </p>

      {error && <p className="message error-message" role="alert" aria-live="assertive">{error}</p>}
      {notice && <p className="message success-message" role="status" aria-live="polite">{notice}</p>}

      <div className="evidence-actions">
        <button className="button quiet" type="button" aria-expanded={formOpen} aria-controls="evidence-add-form"
          onClick={openAdd}>
          Add evidence
        </button>
        <button className="button quiet" type="button" disabled={loading} onClick={reload}>Reload library</button>
      </div>

      {formOpen && (
        <form className="evidence-form" id="evidence-add-form" onSubmit={(event) => void saveAdd(event)}>
          <h3>Add an evidence item</h3>
          <EvidenceFields value={form} onChange={change} prefix="evidence" />
          <button className="button primary" type="submit" disabled={busyID !== ""}>
            {busyID === "new" ? "Saving…" : "Save evidence"}
          </button>
          <button className="button quiet" type="button" disabled={busyID !== ""} onClick={() => setFormOpen(false)}>
            Cancel
          </button>
        </form>
      )}

      {loading && <p role="status">Loading evidence…</p>}
      {!loading && loadError && (
        <p className="empty-state" role="status">
          The evidence library could not be loaded.
          <button className="button quiet" type="button" onClick={reload}>Try again</button>
        </p>
      )}
      {!loading && !loadError && items.length === 0 && (
        <p className="empty-state" role="status">No evidence items yet. Add one above to start your library.</p>
      )}

      <ul className="evidence-list">
        {items.map((item) => (
          <li className="evidence-card" key={item.id}>
            <p className="evidence-card-meta"><strong>{item.title}</strong><span>{item.type}</span></p>
            {item.description && <p className="muted">{item.description}</p>}
            {item.dates && <p className="muted">Dates: {item.dates}</p>}
            {item.skills.length > 0 && <p className="muted">Skills: {item.skills.join(", ")}</p>}
            {item.link && <p className="muted">Link: {item.link}</p>}
            {item.attachment && (
              <p className="muted">
                Attachment metadata: {item.attachment.file_name} · {item.attachment.content_type} ·
                {" "}{item.attachment.size_bytes} bytes
              </p>
            )}
            <p className="muted">Saved {item.updated_at}. No attachment content is implied by this record.</p>
            <div className="evidence-actions">
              <button className="button quiet" type="button" aria-label={`Edit ${item.title}`}
                disabled={busyID !== "" || editingID === item.id} onClick={() => openEdit(item)}>
                Edit
              </button>
              <button className="button delete-button" type="button" aria-label={`Delete ${item.title}`}
                disabled={busyID !== ""} onClick={() => void remove(item)}>
                Delete
              </button>
            </div>

            {editingID === item.id && (
              <form className="evidence-form" onSubmit={(event) => void saveEdit(event, item)}>
                <h3>Edit evidence item</h3>
                <EvidenceFields value={form} onChange={change} prefix={`edit-${item.id}`} />
                <button className="button primary" type="submit" disabled={busyID !== ""}>
                  {busyID === item.id ? "Saving…" : "Save changes"}
                </button>
                <button className="button quiet" type="button" disabled={busyID !== ""} onClick={() => setEditingID("")}>
                  Cancel
                </button>
              </form>
            )}
          </li>
        ))}
      </ul>

      {staleItem && (
        <p className="field-hint">This item may have been changed or removed elsewhere.</p>
      )}
      <p className="field-hint">This library shows up to {LIMIT} items. Nothing here changes an application.</p>
    </section>
  );
}
