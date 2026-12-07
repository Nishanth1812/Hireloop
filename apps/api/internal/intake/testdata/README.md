# Held-out intake corpus

`holdout_messages.json` is a second, adversarial acceptance corpus for the
intake matcher. It is deliberately separate from `gold_messages.json`: none of
its 190 messages reuse the earlier templates, and all of them use invented
people, roles and example.com-style domains only.

## Composition

| ID prefix | Style | Count |
| --- | --- | ---: |
| A | Forwarded chains with quoted history that contradicts the newest line | 16 |
| B | Signatures and legal/confidentiality footers with misleading trigger words | 16 |
| C | ATS notification styles (automated, do-not-reply, portal references) | 20 |
| D | Multi-language-ish phrasing with non-English event words | 14 |
| E | Rescheduling with two or more dates, arrows, "was/now", relative words | 18 |
| F | Two applications at one company, including a rejection for an unnamed second role | 16 |
| G | Similar titles ("Backend Engineer" vs "Backend Engineer II") and overlapping names | 14 |
| H | Generic no-reply and postmaster mail with little or no identity | 14 |
| I | Newsletters that quote requisitions, titles or the word "interview" | 14 |
| J | Marketing mail, coupons and ads that resemble hiring updates | 14 |
| K | Phishing-like mail with lookalike domains and fake verification links | 16 |
| L | Company name present only in the sender domain | 18 |
| | **Total** | **190** |

Twelve owner-scoped candidate applications are included. `want_event` and
`uncertain`/`want_app` describe the *true meaning* of each message, not the
matcher's output. `uncertain: true` means no application may be auto-associated
with high confidence from the evidence available. `want_date` is set only where
the message really asserts one new date; it is empty for notices, cancellations
and ambiguous multi-date text.

## Measured baseline (2026-12-04)

Fixed capture time 2026-12-15 12:00 UTC; `go test -count=1 -run
TestHoldoutCorpusMeasurements -v ./internal/intake/`.

- Event accuracy **56.8%** (108/190).
  - interview P 0.557 / R 0.642; offer P 0.531 / R 0.850;
    rejection P 0.647 / R 0.786; reschedule P 0.889 / R 0.500;
    cancellation P 0.286 / R 0.857; update P 0.585 / R 0.375.
- Association accuracy **84.7%** (161/190). Per-application precision ranges
  0.727–1.000 and recall 0.583–1.000; the review class is P 0.838 / R 0.760.
  The weakest recalls are app-h01 (0.583) and app-h02 (0.600), the two
  Northwind applications with nearly identical titles and a shared domain.
- Wrong high-confidence associations **18** (0 to the wrong application, 18
  uncertain messages auto-associated): phishing 11, newsletters 3, marketing 3,
  two-application ambiguity 1. No high-confidence draft named multiple matches.
- Deadline accuracy **63.2%** (43/68 messages with a genuine single new date).

Gates in `holdout_corpus_test.go` are set just below these measured values (for
example event accuracy 0.55, association accuracy 0.82, deadline 0.60, at most
20 wrong high-confidence associations) so a regression fails while ordinary
variation does not.

## Weaknesses

1. **Whole-text keyword scanning ignores discourse structure.** A quoted
   rejection, cancellation or offer in a forwarded chain outranks the newest
   line (A03, A05, A08, A10, A13, A14, A15), and a footer such as "cancel your
   subscription" or "marketing offer" overrides the body (B01, B05, B11, B15,
   B16). This is why cancellation precision is only 0.286 while its recall is
   0.857: the word "cancel" is treated as decisive wherever it appears.
2. **Language coverage is essentially English-only.** Ten of fourteen
   multi-language messages were classified as generic updates. "Entretien",
   "entrevista", "colloquio", "verschoben", "annule", "no avanzaremos" and
   "不会继续推进" are invisible to the rules; only a literal "Interview" in a
   German sentence was recognised (D02, D14).
3. **Reschedule recall is 0.50.** Only "reschedul", "move my/the interview",
   "postpon", "push back" and "another slot" are recognised. "Move our
   meeting", "call moved", "shift our interview", "was X, now Y" and "rebooking"
   fall through to update or interview (E02, E08–E10, E15, E17, E18, F09,
   G14, L18). When three dates appear, or when "to" does not sit between the
   first two dates, no date is proposed (A07, E04, E05, E14). Overall deadline
   accuracy is 0.632; a newsletter about a wine tasting (I06) even produced a
   deadline that should never have been created.
4. **Strong signals are trusted without checking their context.** A
   requisition ID, job URL or coupon-like code inside a newsletter, advert or
   phishing mail is enough for a high-confidence association with a real
   application (I02, I03, I07, I11, J05, J12, J14, and 11 of the 16 phishing
   messages). The phishing cases are the largest cluster of wrong
   high-confidence results: K02, K03, K06, K07 and K09–K15 all carry a
   genuine-looking requisition and a lookalike or hostile link.
5. **A strong signal does not outrank weak signals from a sibling
   application.** Two Northwind applications share a domain and nearly share a
   title, so a message with an exact requisition for one is still reported as
   ambiguous because the other accumulates company/title matches (A01, A06,
   B02, E16, F03, G01, G13, L12). This depresses recall for app-h01 and app-h02
   and causes false "review" outcomes for otherwise certain messages.
6. **ATS wording gaps remain.** "We will not be proceeding" is not covered by
   the rejection phrases (C10), and "panel", "portfolio review" or a bare
   "slot ... confirmed" are not treated as interviews (G07, G10, L09). Detecting
   a status change versus a specific event is therefore fragile even when the
   text is unambiguous English.

## Matcher changes (2026-12-04)

Tuned only on the even-indexed development split and the gold corpus. No label
in `gold_messages.json` or `holdout_messages.json` was changed.

- Event detection reads only the newest message: quoted history, "Original
  message" dividers and legal, confidentiality or unsubscribe footers are cut.
- Untrusted mail (phishing, newsletters, marketing, bulk footers) can never be
  high-confidence, and requisition IDs or job URLs in it are not signals.
- Reschedule detection pairs only adjacent dates in reading order, so a later
  "to" cannot pair unrelated dates. More English, French, German, Spanish,
  Portuguese, Chinese and Italian phrases are recognised for interview,
  reschedule, cancellation and rejection.
- Sibling applications: a strong identifier, or a single role at a company that
  matches uniquely, resolves the candidate instead of forcing a review.

## Results after the change

| Split | Event accuracy | Association accuracy | Wrong high-confidence | Deadline accuracy |
| --- | ---: | ---: | ---: | ---: |
| Development (even index, tuned on) | 100.0% (95/95) | 100.0% (95/95) | 0 | 97.1% (33/34) |
| Sealed (odd index, reported honestly) | 70.5% (67/95) | 89.5% (85/95) | 10 | 79.4% (27/34) |

The gates in `holdout_corpus_test.go` are set just below the sealed numbers and
apply to both splits. The gold corpus stays at 100% (200/200).

Remaining sealed gaps: phishing and bulk mail whose wording does not match the
untrusted phrases (10 high-confidence associations on untrusted mail), a
reschedule recall of 0.60, and update recall of 0.42 where ATS wording is not in
the lexicon. Improving these needs new development-split examples, not sealed
tuning.

Run with `go test -count=1 ./internal/intake/...` from `apps/api`.
