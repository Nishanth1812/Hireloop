"use client";

import { useCallback, useEffect, useState } from "react";
import type { FormEvent } from "react";
import { createContact, deleteContact, listContacts, patchContact } from "@/lib/api";
import type { Contact } from "@/lib/api";

type Props = { applicationId: string; getToken: () => Promise<string> };

const EMPTY = { name: "", title: "", email: "", link: "", notes: "" };

// ContactsPanel records the people the owner has dealt with for one application
// (recruiter, referrer, interviewer). Every value is typed by the owner and
// stays in their account; nothing is looked up or contacted from here.
export function ContactsPanel({ applicationId, getToken }: Props) {
  const [contacts, setContacts] = useState<Contact[] | null>(null);
  const [draft, setDraft] = useState(EMPTY);
  const [editingId, setEditingId] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setContacts(await listContacts(await getToken(), applicationId));
  }, [applicationId, getToken]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const items = await listContacts(await getToken(), applicationId);
        if (!cancelled) setContacts(items);
      } catch (caught) {
        if (!cancelled) setError(caught instanceof Error ? caught.message : "Contacts could not be loaded.");
      }
    })();
    return () => { cancelled = true; };
  }, [applicationId, getToken]);

  function field(name: keyof typeof EMPTY) {
    return { value: draft[name], onChange: (event: { target: { value: string } }) => setDraft((current) => ({ ...current, [name]: event.target.value })) };
  }

  async function run(action: () => Promise<void>) {
    setBusy(true);
    setError("");
    try {
      await action();
      await load();
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : "The request could not be completed.");
    } finally {
      setBusy(false);
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft.name.trim()) {
      setError("Enter a name for this contact.");
      return;
    }
    await run(async () => {
      const token = await getToken();
      if (editingId) await patchContact(token, editingId, draft);
      else await createContact(token, applicationId, draft);
      setDraft(EMPTY);
      setEditingId("");
    });
  }

  function startEdit(contact: Contact) {
    setEditingId(contact.id);
    setDraft({ name: contact.name, title: contact.title, email: contact.email, link: contact.link, notes: contact.notes });
    setError("");
  }

  function cancelEdit() {
    setEditingId("");
    setDraft(EMPTY);
  }

  return (
    <section className="contacts-panel" aria-labelledby="contacts-heading" aria-busy={busy}>
      <h2 id="contacts-heading">Contacts</h2>
      <p className="muted">People you have dealt with for this application. Only you can see them, and they are included in your account export and erased with your account.</p>
      {error && <p className="message error-message" role="alert">{error}</p>}
      {contacts === null && !error && <p role="status">Loading contacts…</p>}
      {contacts !== null && contacts.length === 0 && <p className="muted">No contacts yet.</p>}
      {contacts !== null && contacts.length > 0 && (
        <ul className="contact-list">
          {contacts.map((contact) => (
            <li key={contact.id} className="contact">
              <p className="contact-name"><strong>{contact.name}</strong>{contact.title ? ` — ${contact.title}` : ""}</p>
              {contact.email && <p><a href={`mailto:${contact.email}`}>{contact.email}</a></p>}
              {contact.link && <p><a href={contact.link} target="_blank" rel="noopener noreferrer">{contact.link}</a></p>}
              {contact.notes && <p className="contact-notes">{contact.notes}</p>}
              <div className="resume-actions">
                <button className="button quiet" type="button" disabled={busy} aria-label={`Edit ${contact.name}`} onClick={() => startEdit(contact)}>Edit</button>
                <button className="button quiet" type="button" disabled={busy} aria-label={`Remove ${contact.name}`}
                  onClick={() => void run(async () => {
                    await deleteContact(await getToken(), contact.id);
                    if (editingId === contact.id) cancelEdit();
                  })}>Remove</button>
              </div>
            </li>
          ))}
        </ul>
      )}
      <form onSubmit={(event) => void submit(event)}>
        <h3>{editingId ? "Edit contact" : "Add a contact"}</h3>
        <div className="field"><label htmlFor="contact-name">Name</label><input id="contact-name" maxLength={120} required {...field("name")} /></div>
        <div className="field"><label htmlFor="contact-title">Role or title (optional)</label><input id="contact-title" maxLength={120} {...field("title")} /></div>
        <div className="field"><label htmlFor="contact-email">Email (optional)</label><input id="contact-email" type="email" maxLength={254} {...field("email")} /></div>
        <div className="field"><label htmlFor="contact-link">Profile link (optional)</label><input id="contact-link" type="url" pattern="[Hh][Tt][Tt][Pp][Ss]?://.*" title="Start with http:// or https://" maxLength={2048} {...field("link")} /></div>
        <div className="field"><label htmlFor="contact-notes">Notes (optional)</label><textarea id="contact-notes" rows={3} maxLength={1000} {...field("notes")} /></div>
        <div className="resume-actions">
          <button className="button primary" type="submit" disabled={busy}>{editingId ? "Save contact" : "Add contact"}</button>
          {editingId && <button className="button quiet" type="button" disabled={busy} onClick={cancelEdit}>Cancel</button>}
        </div>
      </form>
    </section>
  );
}
