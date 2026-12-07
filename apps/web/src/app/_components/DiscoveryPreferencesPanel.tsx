"use client";

import { useState } from "react";
import type { FormEvent } from "react";
import { listInputIssue, parseSalaryMinimum, splitListInput } from "@/lib/discovery";
import type { DiscoveryPreferences, DiscoveryPreferencesInput, DiscoveryRemotePolicy, DiscoverySource } from "@/lib/discovery";

type Props = {
  preferences: DiscoveryPreferences;
  sources: DiscoverySource[];
  saving: boolean;
  error: string;
  conflict: boolean;
  onSave: (input: DiscoveryPreferencesInput) => void;
  onReload: () => void;
};

const POLICY_CHOICES: { value: DiscoveryRemotePolicy; label: string }[] = [
  { value: "", label: "Any" },
  { value: "on_site", label: "On site" },
  { value: "hybrid", label: "Hybrid" },
  { value: "remote", label: "Remote" },
];

// The form is keyed by the preferences stamp by its parent, so a reload always
// starts from the saved values instead of stale local edits.
export function DiscoveryPreferencesPanel({ preferences, sources, saving, error, conflict, onSave, onReload }: Props) {
  const [roles, setRoles] = useState(preferences.role_keywords.join(", "));
  const [locations, setLocations] = useState(preferences.locations.join(", "));
  const [policy, setPolicy] = useState<DiscoveryRemotePolicy>(preferences.remote_policy === "unspecified" ? "" : preferences.remote_policy);
  const [visa, setVisa] = useState(preferences.visa_required);
  const [salary, setSalary] = useState(preferences.salary_min == null ? "" : String(preferences.salary_min));
  const [hidden, setHidden] = useState<string[]>(preferences.hidden_sources);
  const [issue, setIssue] = useState("");

  function toggleSource(id: string, visible: boolean) {
    setHidden((current) => visible ? current.filter((item) => item !== id) : [...current, id]);
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const roleList = splitListInput(roles);
    const locationList = splitListInput(locations);
    const salaryValue = parseSalaryMinimum(salary);
    const problem = listInputIssue(roleList, "Role keywords") ?? listInputIssue(locationList, "Locations") ?? salaryValue.issue;
    setIssue(problem ?? "");
    if (problem) return;
    onSave({
      role_keywords: roleList,
      locations: locationList,
      remote_policy: policy,
      visa_required: visa,
      salary_min: salaryValue.salary,
      hidden_sources: hidden,
      stamp: preferences.stamp,
    });
  }

  return (
    <section className="discovery-preferences" aria-labelledby="discovery-preferences-heading">
      <h3 id="discovery-preferences-heading">Your preferences</h3>
      <p className="muted">Matches are explained from these preferences only. Nothing is inferred about you or the employer.</p>
      <form className="application-form discovery-preferences-form" onSubmit={submit} noValidate>
        <label htmlFor="discovery-roles">Role keywords</label>
        <input id="discovery-roles" value={roles} disabled={saving} onChange={(event) => setRoles(event.target.value)} placeholder="e.g. Go, backend engineer" aria-describedby="discovery-roles-help" />
        <p id="discovery-roles-help" className="muted discovery-help">Separate with commas. Up to 50 values, 100 characters each.</p>
        <label htmlFor="discovery-locations">Locations</label>
        <input id="discovery-locations" value={locations} disabled={saving} onChange={(event) => setLocations(event.target.value)} placeholder="e.g. Bengaluru, Remote" />
        <label htmlFor="discovery-policy">Remote policy</label>
        <select id="discovery-policy" value={policy} disabled={saving} onChange={(event) => setPolicy(event.target.value as DiscoveryRemotePolicy)}>
          {POLICY_CHOICES.map((choice) => <option key={choice.value || "any"} value={choice.value}>{choice.label}</option>)}
        </select>
        <label htmlFor="discovery-salary">Minimum salary <span className="optional">optional, whole number</span></label>
        <input id="discovery-salary" inputMode="numeric" value={salary} disabled={saving} onChange={(event) => setSalary(event.target.value)} />
        <div className="discovery-check">
          <input id="discovery-visa" type="checkbox" checked={visa} disabled={saving} onChange={(event) => setVisa(event.target.checked)} />
          <label htmlFor="discovery-visa">Only show roles that state visa sponsorship</label>
        </div>
        {sources.length > 0 && (
          <fieldset className="discovery-sources">
            <legend>Sources</legend>
            <p className="muted discovery-help">Hiding a source only removes its listings from your view. It does not stop fetching for anyone else.</p>
            {sources.map((source) => (
              <div className="discovery-check" key={source.id}>
                <input
                  id={`discovery-source-${source.id}`}
                  type="checkbox"
                  checked={!hidden.includes(source.id)}
                  disabled={saving}
                  onChange={(event) => toggleSource(source.id, event.target.checked)}
                />
                <label htmlFor={`discovery-source-${source.id}`}>Show listings from {source.name}</label>
              </div>
            ))}
          </fieldset>
        )}
        <button className="button primary" type="submit" disabled={saving}>{saving ? "Saving…" : "Save preferences"}</button>
      </form>
      {issue && <p className="message error-message" role="alert">{issue}</p>}
      {error && (
        <p className="message error-message" role="alert">
          {error}
          {conflict && (
            <>
              {" "}
              <button className="button quiet" type="button" onClick={onReload}>Reload preferences</button>
            </>
          )}
        </p>
      )}
    </section>
  );
}
