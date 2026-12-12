import type { ResumeSections } from "./api";

// A keyword-overlap check between a pasted job description and the owner's
// master résumé. It runs entirely in the browser, needs no provider and is a
// reading aid, not a hiring prediction: it only shows which of the posting's
// frequent terms already appear in the résumé.

const STOPWORDS = new Set((
  "a about above across after all also an and any are as at be been being but by can could do does for from had has have " +
  "how if in into is it its may more most must new no not of on one or other our out over per should so some such than " +
  "that the their them then there these they this those through to up us use using via was we well were what when where " +
  "which while who will with within without would you your yours " +
  "ability able applicants apply benefits candidate candidates company concerns day deliver describe description " +
  "duties employer employment equal excellent experience familiarity from good great help including join knowledge " +
  "looking opportunity part plus position preferred qualifications required requirements responsibilities role skills " +
  "strong team teams time understanding wide work working years year"
).split(/\s+/));

const MAX_KEYWORDS = 25;

export type JobMatch = {
  matched: string[];
  missing: string[];
  // Whole-number share of the posting's keywords found in the résumé, or null
  // when the posting yields no keywords to compare.
  percent: number | null;
};

// termsOf splits text into lowercase terms, keeping the punctuation that is
// part of a technology name (c++, c#, node.js, .net) and dropping sentence dots.
// Letters from any script count, so "résumé" or "Müller" stay whole words. A
// single letter is kept only when written as the capital language names "C"
// or "R", so the "r" in a stray fragment never reads as a skill.
export function termsOf(text: string): string[] {
  const out: string[] = [];
  for (const raw of text.match(/[\p{L}.][\p{L}\p{N}+#.]*/gu) ?? []) {
    let term = raw.replace(/\.+$/, "").toLocaleLowerCase();
    if (term !== ".net") term = term.replace(/^\.+/, "");
    if ([...term].length < 2) {
      const bare = raw.replace(/\.+$/, "");
      if (bare !== "C" && bare !== "R") continue;
    }
    out.push(term);
  }
  return out;
}

export function resumeText(sections: ResumeSections): string {
  const entryText = (entries: ResumeSections["experience"]) =>
    entries.flatMap((entry) => [entry.title, entry.subtitle ?? "", ...(entry.details ?? [])]);
  return [
    sections.summary,
    ...entryText(sections.experience),
    ...entryText(sections.education),
    ...entryText(sections.projects),
    ...sections.skills,
    ...entryText(sections.certifications),
    ...sections.other,
  ].join("\n");
}

// jobKeywords returns the posting's most frequent meaningful terms, most
// frequent first, ties broken alphabetically so the result is stable.
export function jobKeywords(jobText: string): string[] {
  const counts = new Map<string, number>();
  for (const term of termsOf(jobText)) {
    if (STOPWORDS.has(term) || /^\d+$/.test(term)) continue;
    counts.set(term, (counts.get(term) ?? 0) + 1);
  }
  return [...counts.entries()]
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .slice(0, MAX_KEYWORDS)
    .map(([term]) => term);
}

// extraText is optional additional material the owner has recorded, such as
// evidence-library titles, descriptions and skills, so work that is not on the
// master résumé still counts as covered.
export function matchJobToResume(jobText: string, sections: ResumeSections, extraText: string[] = []): JobMatch {
  const keywords = jobKeywords(jobText);
  if (keywords.length === 0) return { matched: [], missing: [], percent: null };
  const have = new Set(termsOf([resumeText(sections), ...extraText].join("\n")));
  const matched = keywords.filter((term) => have.has(term));
  const missing = keywords.filter((term) => !have.has(term));
  return { matched, missing, percent: Math.round((matched.length / keywords.length) * 100) };
}
