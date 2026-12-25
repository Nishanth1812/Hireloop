"use client";

import { useEffect, useState } from "react";
import type { ChangeEvent, FormEvent } from "react";
import { readIntakeFile } from "@/lib/api";
import type { IntakeCapturePayload, IntakeEvidence } from "@/lib/api";

export interface IntakePanelProps {
  /** Sends bounded content to the capture endpoint with the session token. */
  onCapture: (payload: IntakeCapturePayload) => Promise<IntakeEvidence>;
  /** Reads the owner's recent, unexpired evidence. */
  onList: () => Promise<IntakeEvidence[]>;
}

function messageOf(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

function EvidenceCard({ evidence }: { evidence: IntakeEvidence }) {
  return (
    <li className="intake-evidence">
      <p className="intake-evidence-meta">
        <strong>{evidence.subject || "No subject"}</strong>
        <span>{evidence.source_type === "upload" ? "Uploaded file" : evidence.source_type === "forwarded" ? "Forwarded email" : "Pasted text"}</span>
      </p>
      {(evidence.from_address || evidence.date_header || evidence.message_id) && (
        <p className="muted">
          {[evidence.from_address, evidence.date_header, evidence.message_id].filter(Boolean).join(" · ")}
        </p>
      )}
      {/* Always rendered as text. Email content is untrusted and never becomes markup. */}
      <blockquote className="intake-excerpt">{evidence.excerpt}</blockquote>
      <p className="muted">
        {evidence.metadata.attachments_ignored ? "Attachment parts were skipped. " : ""}
        Kept until {evidence.retention_until}.
      </p>
    </li>
  );
}

/**
 * Capture-only intake. It never proposes a match, stage change, deadline or
 * task, and it never renders submitted HTML: every field is a React text node.
 */
export function IntakePanel({ onCapture, onList }: IntakePanelProps) {
  const [content, setContent] = useState("");
  const [fileName, setFileName] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [saving, setSaving] = useState(false);
  const [result, setResult] = useState<IntakeEvidence | null>(null);
  const [recent, setRecent] = useState<IntakeEvidence[]>([]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const items = await onList();
        if (!cancelled) setRecent(items);
      } catch {
        // A failed read must not block capture; it only leaves the list empty.
      }
    })();
    return () => { cancelled = true; };
  }, [onList]);

  async function chooseFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0] ?? null;
    setError("");
    setNotice("");
    if (!file) {
      setFileName("");
      return;
    }
    try {
      const text = await readIntakeFile(file);
      setContent(text);
      setFileName(file.name);
    } catch (caught) {
      setFileName("");
      setError(messageOf(caught, "This file could not be read."));
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    setNotice("");
    if (!content.trim()) {
      setError("Paste an email or choose a file first.");
      return;
    }
    setSaving(true);
    const payload: IntakeCapturePayload = {
      content,
      source_type: fileName ? "upload" : "paste",
      ...(fileName ? { file_name: fileName } : {}),
    };
    try {
      const captured = await onCapture(payload);
      setResult(captured);
      setContent("");
      setFileName("");
      setNotice("Evidence captured for review. Nothing was applied to your applications.");
      try {
        setRecent(await onList());
      } catch {
        // The capture already succeeded; a stale list is not an error to show.
      }
    } catch (caught) {
      setError(messageOf(caught, "The update could not be captured. Please try again."));
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="intake-panel" aria-labelledby="intake-heading">
      <h2 id="intake-heading">Capture an update</h2>
      <p className="muted">
        Paste an email or upload a <code>.eml</code> or plain text file. Hireloop keeps a short,
        sanitized excerpt for review only. It never changes an application, stage, deadline or
        reminder without your approval. No files are stored; text without attachment markers is
        treated as message text. Files are limited to 100 KB.
      </p>
      <form onSubmit={(event) => void submit(event)}>
        <label htmlFor="intake-content">Email or update text</label>
        <textarea
          id="intake-content"
          rows={8}
          value={content}
          onChange={(event) => {
            setContent(event.target.value);
            setFileName("");
            setError("");
            setNotice("");
          }}
          placeholder="Paste the message here, including headers if you have them."
        />
        <label htmlFor="intake-file">Or choose a .eml / text file</label>
        <input
          id="intake-file"
          type="file"
          accept=".eml,.txt,.text,message/rfc822,text/plain"
          onChange={(event) => void chooseFile(event)}
        />
        {fileName && <p className="muted">Selected file: {fileName}</p>}
        <button className="button primary" type="submit" disabled={saving || !content.trim()}>
          {saving ? "Capturing…" : "Capture evidence"}
        </button>
      </form>

      {error && <p className="message error-message" role="alert" aria-live="assertive">{error}</p>}
      {notice && <p className="message success-message" role="status" aria-live="polite">{notice}</p>}

      {result && (
        <div aria-live="polite">
          <h3>Captured evidence</h3>
          <ol className="intake-list">
            <EvidenceCard evidence={result} />
          </ol>
        </div>
      )}
      {recent.length > 0 && (
        <div>
          <h3>Recent evidence</h3>
          <ol className="intake-list">
            {recent.map((item) => <EvidenceCard key={item.id} evidence={item} />)}
          </ol>
        </div>
      )}
    </section>
  );
}
