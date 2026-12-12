"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { SignOutButton, useSession } from "@clerk/nextjs";
import { listAllApplications, listAllContacts, stageLabel } from "@/lib/api";
import type { Application, Contact } from "@/lib/api";
import { groupByCompany } from "@/lib/recommendations";
import type { CompanyGroup } from "@/lib/recommendations";
import { formatDateOnly } from "@/lib/tasks";
import { InsightsPanel } from "./InsightsPanel";
import { RecommendationsPanel } from "./RecommendationsPanel";
import { SignInPanel } from "./SignInPanel";
import { ThemeControl } from "./ThemeControl";

type Session = NonNullable<ReturnType<typeof useSession>["session"]>;

export function CompaniesView({ session }: { session: Session | null }) {
  if (!session) return <SignInPanel />;
  return <CompaniesList session={session} />;
}

function CompaniesList({ session }: { session: Session }) {
  const [applications, setApplications] = useState<Application[] | null>(null);
  const [contacts, setContacts] = useState<Contact[]>([]);
  const [contactsTruncated, setContactsTruncated] = useState(false);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const email = session.user?.emailAddresses?.[0]?.emailAddress ?? "";

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const token = await session.getToken();
        if (!token) throw new Error("Your session could not be verified. Sign in again.");
        const all = await listAllApplications(token);
        // Contacts only add detail, so a failure to read them leaves the
        // company list intact.
        const people = await listAllContacts(token).catch(() => ({ items: [], truncated: false }));
        if (!cancelled) {
          setApplications(all);
          setContacts(people.items);
          setContactsTruncated(people.truncated);
        }
      } catch (caught) {
        if (!cancelled) setError(caught instanceof Error ? caught.message : "Your companies could not be loaded.");
      }
    })();
    return () => { cancelled = true; };
  }, [session]);

  // Grouping depends on the data, not the search text, so typing in the search
  // box only filters the memoised groups.
  const contactsByApplication = useMemo(() => {
    const byApplication = new Map<string, Contact[]>();
    for (const contact of contacts) {
      const list = byApplication.get(contact.application_id);
      if (list) list.push(contact);
      else byApplication.set(contact.application_id, [contact]);
    }
    return byApplication;
  }, [contacts]);
  const allGroups = useMemo(() => (applications ? groupByCompany(applications) : []), [applications]);
  const needle = query.trim().toLowerCase();
  const groups: CompanyGroup[] = needle ? allGroups.filter((group) => group.company.toLowerCase().includes(needle)) : allGroups;
  const getToken = useCallback(async () => {
    const token = await session.getToken();
    if (!token) throw new Error("Your session could not be verified. Sign in again.");
    return token;
  }, [session]);

  return (
    <main className="page-shell">
      <a className="skip-link" href="#main-content">Skip to main content</a>
      <header className="topbar">
        <Link className="wordmark" href="/" aria-label="Hireloop home"><span className="brand-mark">H</span>hireloop</Link>
        <div className="account-menu">
          <span className="account-email" title={email}>{email}</span>
          <ThemeControl />
          <SignOutButton><button className="button quiet" type="button">Sign out</button></SignOutButton>
        </div>
      </header>

      <section className="welcome-row" id="main-content" tabIndex={-1}>
        <div>
          <p className="eyebrow">Your job search</p>
          <h1>Companies</h1>
          <p className="muted">Every application to the same employer in one place, however it was added.</p>
        </div>
        <Link className="button quiet" href="/">Back to applications</Link>
      </section>

      {error && <p className="message error-message" role="alert">{error}</p>}
      {!error && applications === null && <p className="loading" role="status">Loading your companies…</p>}

      {applications !== null && (
        <>
          <RecommendationsPanel applications={applications} scope="all" getToken={getToken} />
          <InsightsPanel applications={applications} />
          {contactsTruncated && (
            <p className="muted" role="status">Only your first 2,000 contacts are shown here. Open an application to see all of its contacts.</p>
          )}
          <div className="field">
            <label htmlFor="company-search">Search companies</label>
            <input id="company-search" type="search" value={query} maxLength={100} onChange={(event) => setQuery(event.target.value)} />
          </div>
          {groups.length === 0 ? (
            <p className="muted" role="status">{applications.length === 0 ? "No applications yet." : "No company matches that search."}</p>
          ) : (
            <ul className="company-list">
              {groups.map((group) => (
                <li key={group.company.toLowerCase()} className="company-card">
                  <h2>{group.company}</h2>
                  <p className="muted">
                    {group.applications.length} {group.applications.length === 1 ? "application" : "applications"}, {group.activeCount} still open
                  </p>
                  <ul>
                    {group.applications.map((application) => (
                      <li key={application.id}>
                        <Link href={`/applications/${application.id}`}>{application.role}</Link>
                        {" "}— {stageLabel(application.status)}
                        {application.source ? `, via ${application.source}` : ""}
                        {application.applied_on ? `, applied ${formatDateOnly(application.applied_on)}` : ""}
                        {(contactsByApplication.get(application.id) ?? []).map((contact) => (
                          <p key={contact.id} className="company-contact">
                            Contact: {contact.name}{contact.title ? ` (${contact.title})` : ""}
                            {contact.email && <>{" · "}<a href={`mailto:${contact.email}`}>{contact.email}</a></>}
                          </p>
                        ))}
                        {application.notes && (
                          <details className="company-notes">
                            <summary>Notes</summary>
                            <p>{application.notes}</p>
                          </details>
                        )}
                      </li>
                    ))}
                  </ul>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </main>
  );
}
