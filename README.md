<p align="center">
  <img src="assets/brand/banner.png" width="100%" alt="Hireloop: job applications, exact IANA deadlines, and explicit review — nothing invented.">
</p>

# Hireloop

[Website](https://nishanth1812.github.io/Hireloop/) &middot; [Brand guide](assets/brand/README.md)

Hireloop is a job application and deadline tracker under active local development. It is a modular monolith with a Go API backed by PostgreSQL (Supabase) and a Next.js web app; Clerk provides sign-in. This is a working prototype, not a released product.

## Features

- **Clerk authentication.** Sign in with Google through Clerk. The API verifies the session JWT against Clerk's JWKS (signature, issuer, expiry, and optional `azp` authorized parties) and scopes every row to the verified owner, never to a value from the request body.
- **Account export and deletion.** Download a complete, owner-scoped JSON archive (schema version 16) of applications, stage history, tasks, application contacts, verified application email identities, forwarding aliases, notification settings, résumé and evidence-library data, tailoring records, intake records, job discovery preferences and saved listing references (`GET /api/account/export`), or erase the account (`DELETE /api/account`). Deletion writes a durable tombstone, erases every Hireloop-owned row for both the Clerk subject and any bound Supabase owner, bans and deletes that exact Clerk user through Clerk's Backend API, and blocks tombstoned subjects on every protected route — including already-issued JWTs. Clerk outages leave a durable `pending` record that the worker retries; `204` is returned only after Clerk confirmation, otherwise `202`. Tombstones retain only opaque identifiers and are never cleared to reuse a deleted subject. See the local backup/restore/deletion runbook and the Phase 5 checklist in the gitignored `docs/` folder. A reminder already handed to the provider before deletion cannot be recalled.
- **Application tracker.** Manually create, search/filter, update and delete applications across `saved`, `applied`, `interviewing`, `offer`, `accepted`, `rejected` and `withdrawn` stages. Each application has a detail page with its recorded stage history and linked tasks; stage changes can include a short note. Required fields are `company` and `role`. Optional fields are `source`, `address`, `url`, `channel` (`campus` or `off-campus`), `job_id`, `applied_on` (date-only) and `notes`.
- **Companies, suggestions and insights.** The Companies page (`/companies`) reads every application and groups them by employer regardless of how they were added, with a company search, suggested next steps for the whole account and a table of applications by source with a weekly pace. Suggestions are deterministic rules computed in the browser (offers and interviews first, follow-ups after 14 days without a recorded response, missing application dates or posting links, possible duplicates); the dashboard shows the same suggestions for the page it has loaded. Counts use recorded stages only and never imply a response rate. In the tailoring panel, pasted job text gets a local keyword match against the master résumé that needs no provider and sends nothing anywhere.
- **Application contacts.** Each application can hold up to 20 contacts (recruiter, referrer, interviewer) with a name and optional title, email, profile link and notes, all typed by the owner and shown on the application detail page and under each company on the Companies page. They are owner-scoped third-party personal data: included in the account export, erased with the account and after a restore reconciliation, and cascaded with their application.
- **Verified application emails.** Add a labeled address and verify control with a short-lived email code. Verified status is shown beside the address recorded on application details and Today cards. Verification does not connect an inbox or make the address a notification destination; reminders continue to use the owner's verified primary email.
- **Résumé and tailoring.** A master résumé is stored as bounded structured sections (summary, experience, education, projects, skills, certifications, plus an explicit `other` area for anything the offline extractor could not place). The web app lets you paste text or choose a `.txt`/`.md` file (about 1 MiB), preview the deterministic extraction, correct each section and save only after an explicit confirmation carrying the stamp from the preceding read; unplaced text stays visible in `other`. Extraction recognises only exact headings, invents no facts and saves nothing until confirmed. No PDF/DOCX import. The evidence library UI lists, adds, edits and deletes owner-authored items (project, internship, coursework, certification, other) with title, description, dates, comma-separated skills, an optional http(s) link and optional attachment metadata only (filename, size and content type — no bytes are uploaded, stored, opened or parsed). Per-application tailoring needs a configured provider (only the offline `mock` provider exists), explicit consent and a cost estimate; suggestions require review and approval before a tailored version is saved, and saved versions export as Markdown or PDF (characters the PDF font lacks print as `?`). The master résumé is never changed by tailoring. See the local phased release plan in the gitignored `docs/` folder.
- **Job discovery and saved links.** Off by default, and the compiled-in source registry is empty. When sources exist, listings are filtered by the owner's preferences (required visa sponsorship keeps only listings that state it) and unsaved listings not seen for 30 days are pruned. Job text is fetched from a saved link only for hosts in `HIRELOOP_JOB_FETCH_ALLOWLIST`, over HTTPS to public addresses.
- **Today — open actions.** Each application can carry tasks with an `open` / `done` / `cancelled` lifecycle. A task may carry one explicit category, `review_needed` or `waiting_on_employer`; otherwise it is uncategorized. The Today view groups open tasks as Must-do (exact/hard deadlines), Review needed, Upcoming (7 days) and Waiting on employer, with uncategorized tasks that have no deadline or a date-only deadline beyond seven days listed under Other actions. An exact-time deadline always appears in Must-do and keeps its explicit category visible on the card: a hard commitment can never be hidden by a category. A category still wins over a date-only deadline, which has no cutoff time. Must-do and Upcoming are derived from the stored deadline on every render, so they never go stale; explicit categories are stored and included in account export. `GET /api/tasks` accepts a `group` filter so each group is a separate bounded, owner-scoped keyset page, and returns `group_counts` for the whole view so a category with no rows on the current page is still discoverable and correctly labelled. Within each group the API's order is preserved: soonest deadline first, date-only next, deadline-free last. A `filter=all` view also shows finished actions. Deadlines have an explicit `due_precision`: `none`, a date-only `date`, or an exact `instant` given as a local wall time plus a full IANA `time_zone`, resolved to a UTC instant. Date-only deadlines are displayed as a day with "cutoff time unspecified" — no time is invented. A local time that does not exist (spring-forward gap) or is ambiguous (fall-back overlap, including 30-minute shifts such as `Australia/Lord_Howe`) is rejected with 400 instead of silently choosing one; abbreviations like `IST` and server-local `Local` are never accepted.
- **Deadlines.** Today shows the stored deadline on each task. Date-only deadlines still have no invented time or cutoff: the browser's IANA zone is captured on creation solely for two **approximate** email reminders (the day before at 18:00 and the morning of at 09:00 local). Both are labelled approximate and are **not** a guaranteed cutoff; they use calendar-day arithmetic and the zone's local-noon offset so a DST change keeps the intended day and hour. A task with no usable browser zone, an old date-only task, or a past date gets no approximate reminder. Exact deadlines keep their 24 h and 2 h advance reminders. See the local date-only reminders note in the gitignored `docs/` folder.
- **Per-task calendar export.** Each task can be exported as a `.ics` calendar entry (`GET /api/tasks/{id}/ics`): a date-only deadline becomes `DUE;VALUE=DATE` with no time or zone, an exact deadline becomes a UTC `DUE` value preserving the stored instant, and a task without a deadline has no `DUE`. The reminder zone is deliberately not exported as a `TZID`, alarm or trigger: it is an approximate nudge, not part of the deadline. Exports are owner-scoped, and invalid or empty deadline fields are rejected rather than exported as invented facts.
- **Durable reminders.** Confirmed instant deadlines get eligible reminder jobs in PostgreSQL (`reminder_jobs`) for 24 hours and 2 hours before the deadline; date-only deadlines with a captured browser zone get the two approximate local nudges described above. Approximate jobs store the due day and zone but no `true_deadline`: the worker's guard compares the local calendar day, so a late job on the due day still fires and one on a later day is suppressed. Every job kind honours completion, cancellation, deletion, rescheduling, the per-owner `reminders_enabled` preference, leases, retries, explicit delivery states (`scheduled`, `leased`, `accepted`, `delivered`, `uncertain`, `failed`, `exhausted`, `suppressed`, `permanent_failed`) and provider callback dedup. Jobs survive worker restarts and are re-claimed when leases expire with the same notification identity. No delivery is implied until a provider confirms it. Without a configured dispatcher, the worker leaves jobs scheduled.
  - **Resend dispatcher.** The worker dispatches through a Resend adapter that resolves the owner's verified primary email (never a user-entered address) on the first attempt of a version, persists the complete payload (recipient, subject, body) as a byte-stable snapshot, and reuses it on every retry so the Resend idempotency key (`job:<id>:v<version>`) is never reused with a different body. The provider email id Resend returns is persisted atomically with a durable history entry and any webhooks that arrived before the mapping are reconciled.
  - **Provider callbacks & webhook ledger.** Every verified Resend webhook event is recorded in `reminder_email_events` keyed by the provider's svix-id (replay identity), with the requested state transition and a resolution (`pending`/`applied`/`ignored`). The ledger insert and the job transition commit in one transaction so a crash cannot lose an event. Events arriving before the provider mapping are kept `pending` and reconciled when the mapping lands. Late events for suppressed or rescheduled jobs are recorded as honest evidence (`ignored`) through the durable provider-email history and never revive the job. Account deletion retains only SHA-256 fingerprints of known provider email IDs, so delayed callbacks after erasure are discarded without storing a new event.
  - **Retention & cleanup.** First-attempt payloads contain the recipient and task title. They are eligible for deletion seven days after a job reaches a terminal state or when a newer deadline supersedes them. Old pending webhook events are also removed when they cannot be correlated or applied; applied and ignored evidence is retained. The worker runs cleanup hourly, even when sending is disabled, so the worker must be running for cleanup to occur. Resend retains idempotency keys for 24 hours; retries after that period are treated as uncertain rather than sent again.

## Repository layout

- `apps/api/` — Go 1.25: `cmd/api` (HTTP API), `cmd/worker` (reminders, retention, deletion retries, discovery), `cmd/account-journal` (restricted journal export and post-restore reconciliation), `internal/` (one package per domain plus HTTP handlers), `db/migrations/` (ordered SQL migrations embedded into the binary).
- `apps/web/` — Next.js 16 app: `src/app` (screens, components, tests), `src/lib` (typed API client).
- `apps/email-worker/` — Cloudflare Email Worker that signs and forwards mail to the API ([README](apps/email-worker/README.md)).
- `apps/web/.env.example` — tracked template for web environment variables.
- The root `.env`, `apps/web/.env.local`, and local planning documents are ignored by Git; they are not part of the tracked source.

## Prerequisites

- Bun 1.4+ and Go 1.25+.
- A Clerk instance (Frontend API origin and JWKS URL) for sign-in.
- Optional: a PostgreSQL/Supabase **session-pooler** connection string for persistence. The API starts without it for local checks, but application and task routes then have no storage and return 503.

## Configuration

Variables are loaded per file; there is no global dotenv. [apps/api/.env.example](apps/api/.env.example) lists everything the API and worker read; [.env.example](.env.example) is the Compose template.

- Root `.env` (ignored, read by the API): `DATABASE_URL`, `CLERK_ISSUER`, `CLERK_JWKS_URL`, `CLERK_SECRET_KEY` (server-side Backend API key for account export/deletion and worker retries), optional `CLERK_AUTHORIZED_PARTIES` (comma-separated allowed origins), optional `HIRELOOP_API_ADDR` (default `127.0.0.1:8080`). The worker also reads `CLERK_SECRET_KEY` from its environment; without it pending deletions stay blocked and are reported as unavailable rather than silently dropped.
- `apps/web/.env.local` (ignored, read by the web app and by `bun run start`): `NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY`, optional `HIRELOOP_API_URL` (default `http://127.0.0.1:8080`).
- `HIRELOOP_TEST_DATABASE_URL` — test only, never a runtime setting (see [Tests](#tests-and-data-safety)).
- `HIRELOOP_INTAKE_ENABLED` — set to `false` to disable new manual evidence capture; restart the API to apply a change. Existing unexpired evidence remains readable and exportable. The worker removes expired evidence, so it must remain running.

`CLERK_ISSUER` and `CLERK_JWKS_URL` must be set together, both over HTTPS and sharing a host; `CLERK_JWKS_URL` points at the instance's `/.well-known/jwks.json`. Without Clerk configuration, authenticated requests fail closed with 503. Next.js rewrites `/api/*` to `HIRELOOP_API_URL`, so browser calls keep the app's origin; when changing the port, set `HIRELOOP_API_ADDR` and `HIRELOOP_API_URL` to the same address.

Never commit a `.env` file, Clerk secret key, service-role key, database password or access token.

The forwarding API uses authenticated `GET` and `POST /api/intake/alias`, plus `POST /api/intake/alias/rotate` and `/api/intake/alias/revoke` (both require `{"confirm":true}`). The address is returned only on creation or rotation. `POST /internal/intake/email` accepts JSON `recipient`, `content`, and optional `provider_message_id`; send `X-Hireloop-Timestamp` as Unix seconds and `X-Hireloop-Signature` as `v1=` plus base64 HMAC-SHA256 of the timestamp, a period, and the exact raw body. Requests expire after five minutes; the JSON limit is 1 MiB and content limit is 100 KiB. Alias mutations and forwarded intake are limited to 10 per minute per owner and per alias respectively. Replay and rate limits are process-local and require a shared implementation before running multiple API instances. Forwarded mail produces a proposal requiring user review.

Verified application email identities use authenticated `GET` and `POST /api/account/email-identities`, plus `POST /api/account/email-identities/{id}/verify` with `{"code":"..."}` and `/resend`. Codes expire after 10 minutes; sending has a one-minute cooldown and five-per-hour owner limit, and verification allows five attempts. An identity proves control of an address only; reminders still go to the owner's verified primary email.

## Start and checks

From `apps/api`:

```sh
bun run start     # loads the root .env and apps/web/.env.local, then runs the Go API
go test ./...
go vet ./...
```

The reminder worker runs from `apps/api/cmd/worker` against the same `DATABASE_URL`. Email sending is opt-in and requires `RESEND_ENABLED=true`, `RESEND_API_KEY` and `RESEND_FROM`; Clerk deletion retries run independently and require `CLERK_SECRET_KEY`. Each failed deletion retry emits the redacted `event=account_deletion_retry_failed` log event. Before inviting users, configure an alert for that event and a separate worker liveness monitor in the deployment; see the local backup and deletion runbook for the response procedure.

`bun run start` is the API's only script. If `DATABASE_URL` is set, startup applies only pending embedded migrations before opening the listener; a migration failure stops startup. Use the Supabase **session pooler, not transaction pooling**. Migrations are ordered SQL files guarded by an advisory lock and a history table: an up-to-date database is a no-op. Review pending migrations before starting against an existing database. If a migration fails, inspect the history and database state and take a backup before any repair; do not blindly reset the history or drop data. An existing hand-created `applications` table is not adopted automatically.

The API listens on `127.0.0.1:8080` by default. `GET /health` returns `{"status":"ok"}` while the process is up; it does not check the database.

From `apps/web`:

```sh
bun install
bun run dev
bun run test
bun run lint
bun run build
```

From `apps/email-worker`: `bun install --frozen-lockfile` and `bun run test`.

`bun run build` needs `NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY` set for prerendering. See [apps/web/README.md](apps/web/README.md) for web-specific setup.

## Tests and data safety

`go test ./...` and `bun run test` use local mocks and need no database. Go test groups are opt-in through `HIRELOOP_TEST_DATABASE_URL`: the migration idempotence and rollback tests and the SQL-backed `PostgresStore` integration tests (applications, tasks, intake, reminders and résumé). The account lifecycle SQL tests additionally accept `HIRELOOP_ACCOUNTS_TEST_DATABASE_URL` (falling back to `HIRELOOP_TEST_DATABASE_URL`), and the discovery SQL tests run only with `HIRELOOP_DISCOVERY_TEST_DATABASE_URL`. CI points all three at one disposable database. **All of them apply pending migrations to the configured database**, so point these variables only at disposable test databases — never production. Integration tests write only temporary rows under freshly generated random owners and delete exactly those rows in cleanup; they never read or write another owner's data. Use dedicated test databases to avoid affecting user data. Web component tests use Happy DOM and need no browser.

The restore drill (`TestRestoreDrillDeletedAccountDoesNotReturn`) is opt-in and destructive. It requires two separate newly created disposable databases via `HIRELOOP_BACKUP_SOURCE_URL` and `HIRELOOP_BACKUP_RESTORE_URL`, plus `pg_dump`/`pg_restore` (optionally `HIRELOOP_PG_DUMP`/`HIRELOOP_PG_RESTORE`). It proves that a naive logical restore resurrects a deleted account, then proves that importing the live deletion journal and reconciling erases it from every owner-scoped data table (including the master résumé, evidence library, intake request history and job discovery references) while preserving an unrelated owner. See the local backup/restore/deletion runbook in the gitignored `docs/` folder. Run Go test packages serially (`go test -p 1 ./...`) when several SQL suites share a disposable cluster.

## API

All `/api/*` routes except `/health` require `Authorization: Bearer <Clerk session JWT>`. The owner always comes from the verified token. The old `/api/v1/` prefix is gone; routes are under `/api/`.

| Method & path | Purpose |
| --- | --- |
| `GET /health` | Liveness check; no authentication or database check. |
| `GET /api/me` | Current user (`id`, `email`) resolved from the Clerk subject. |
| `POST /api/applications` | Create an application (201). |
| `GET /api/applications` | List the caller's applications as a bounded page. |
| `GET /api/applications/{id}` | Read one application (200/404). |
| `GET /api/applications/{id}/events` | Read its owner-scoped stage history as a bounded page. |
| `PATCH /api/applications/{id}` | Update one or more fields (200/404); an explicit empty string clears an optional field. |
| `DELETE /api/applications/{id}` | Delete an application (204/404). |
| `POST /api/tasks` | Create a task on the caller's own application (201/404). |
| `GET /api/tasks` | List tasks as a bounded page (`filter=open` by default; `filter=all` includes `done` and `cancelled`; `application_id` scopes the list to an owned application). |
| `GET /api/tasks/{id}` | Read one task (200/404). |
| `PATCH /api/tasks/{id}` | Update a task, including status and the whole deadline shape (200/404). |
| `GET /api/tasks/{id}/ics` | Export one task as a single-task calendar entry (`text/calendar`). |
| `POST /api/applications/{id}/contacts` | Add a contact to an owned application (201; 404 for another owner's; 409 at 20 contacts). |
| `GET /api/applications/{id}/contacts` | List that application's contacts. |
| `GET /api/contacts` | List the caller's contacts across every application (bounded to 2,000), used by the Companies page. |
| `PATCH /api/contacts/{id}` | Change one or more contact fields (200/404); an explicit empty string clears an optional field. |
| `DELETE /api/contacts/{id}` | Delete a contact (204/404). |
| `GET /api/notification-settings` | Read the caller's notification controls: `{"reminders_enabled": true\|false}` (default `true`). |
| `PATCH /api/notification-settings` | Set the caller's `reminders_enabled` boolean. |
| `POST /api/resume/extract` | Extract structured sections from bounded pasted text or decoded `.txt`/`.md` bytes for review; offline, deterministic and never persists (200). |
| `GET /api/resume/master` | Read the caller's reviewed master résumé (200/404). |
| `PUT /api/resume/master` | Create or replace the master only with `confirm: true` and the `updated_at` from the preceding read (200/400/409). |
| `POST /api/resume/evidence` | Add an evidence-library item (201). |
| `GET /api/resume/evidence` | List the caller's items as a bounded page (`limit`, 1–100, default 50). |
| `GET /api/resume/evidence/{id}` | Read one evidence item (200/404). |
| `PATCH /api/resume/evidence/{id}` | Change one or more evidence fields; `attachment: null` clears metadata (200/404). |
| `DELETE /api/resume/evidence/{id}` | Delete one evidence item (204/404). |
| `POST /api/applications/csv/headers`, `/preview`, `/confirm` | Map and preview a CSV import, then commit it after confirmation. |
| `GET /api/resume/providers`, `PUT /api/resume/providers/{provider}/operations/{operation}/consent` | List providers and record consent. |
| `GET`, `PUT /api/resume/budget` | Read or set the monthly AI budget. |
| `POST /api/resume/jobs/snapshot`, `GET /api/resume/jobs/{id}` | Store pasted or allowlisted job text and read it back. |
| `POST /api/resume/tailoring/estimate`, `/generate`, `/suggestions/{id}/decision` | Estimate, generate and decide on suggestions. |
| `GET /api/resume/tailoring/requests[/{id}]`, `GET`, `POST /api/resume/tailoring/versions[/{id}]` | Read requests; read and save versions (`/{id}/markdown`, `/{id}/pdf`). |
| `GET /api/discovery`, `GET`, `PUT /api/discovery/preferences`, `POST /api/discovery/listings/{id}/save` | Discovery listings, preferences and saving a listing. |
| `POST /api/intake/evidence` | Capture bounded text evidence for review without changing an application; repeating the same capture returns the stored row instead of creating a duplicate. |
| `GET /api/intake/evidence` | List the caller's recent, unexpired evidence. |
| `POST /api/intake/proposals` | Prepare one deterministic, owner-scoped review proposal for a captured evidence id; repeating the call returns the stored proposal. |
| `GET /api/intake/proposals` | List proposals as a bounded keyset page (`status=proposed` by default; `cursor`, `page_size`). |
| `PATCH /api/intake/proposals/{id}` | Edit review fields (application, event type, title, deadline, or a new company/role) before deciding. |
| `POST /api/intake/proposals/{id}/approve` | With `{"confirm":true}`, commit an event, task and reminder jobs in one transaction and mark the evidence verified; a reschedule supersedes an earlier event and moves the task, a cancellation marks the task `cancelled` and suppresses its unsent reminders. |
| `POST /api/intake/proposals/{id}/dismiss` | With `{"confirm":true}`, mark the proposal and evidence dismissed without changing an application. |
| `GET /api/account/export` | Download the caller's complete account archive (`200`, `application/json`, `no-store`, attachment). |
| `DELETE /api/account` | Erase the caller's account: `204` only after Clerk deletion is confirmed, otherwise `202` while pending. |
| `POST /api/webhook/resend` | Receive verified Resend delivery events (webhook, not authenticated). |
| `POST /internal/intake/email` | Forwarded mail from the email worker (HMAC-signed, see [Configuration](#configuration)). |

Missing or invalid tokens return 401; a transient verification failure returns 503. Missing or other-owner rows return 404 without revealing ownership. Malformed IDs, unknown fields or query parameters, and invalid or out-of-range values return 400; unavailable database/configuration returns 503. Applications list parameters are `q` (case-insensitive over company, role and job ID, max 100 characters), `status`, `channel`, `cursor` and `page_size`; task list parameters are `filter`, `application_id`, `cursor` and `page_size`. Application event queries accept `cursor` and `page_size`; event cursors are bound to their application.

**Pagination contract.** List endpoints return bounded keyset pages of the shape `{"items":[…],"page_size":25,"total":N,"next_cursor":"…"|null}`. Application pages also include counts for all seven stages; those counts ignore the `status` filter. `total` and `counts` describe every matching row, not just the page. `page_size` is 1–50 (default 25) and is rejected, not clamped, when out of range. Applications are ordered by `created_at DESC, id DESC`; tasks by deadline day, `due_at`, `created_at`, `id`, with deadline-free actions last; application events are ordered by `occurred_at DESC, id DESC`. Cursors are bound to the filters/view that minted them and rejected with 400 when those change. Unknown parameters and malformed or oversized cursors also return 400. Count and page share one read-only `REPEATABLE READ` snapshot, and seeking after the cursor avoids offset shifts when rows are inserted or deleted before it; updates that change a task’s sort key can still move it between pages; a cursor remains usable even if its anchor row was deleted, and a cursor past the end yields an empty page with a null cursor.

**Review contract.** Matching uses only deterministic signals computed from the bounded excerpt and the caller's own applications: exact requisition ID, normalized job URL, company domain/name, role title, application email present in the text, and proximity to the application date. No match proposes a new saved application; one exact-signal match is `high`; several plausible matches are `ambiguous` and require a choice. A single date written explicitly in the text becomes a date-only deadline; relative dates, header dates, multiple dates and times are never invented. Reschedule and cancellation proposals state the action, the old and new dates' sources, and the linked event in `reason` and `supersedes_event_id`; only a date after an explicit "to" is taken as the new deadline, and cancellation never creates a deadline. An ambiguous match never selects a prior event. Preparing, editing or dismissing a proposal never changes an application. Only an explicit `{"confirm":true}` approval writes an `evidence_confirmed` event, a task and its reminder jobs in one transaction; stage transitions are still made only by the ordinary application edit endpoint. A reschedule approval points the new event at an existing event of the same owner and application through `supersedes_event_id`, moves the linked task's deadline through the tasks module, and replaces its reminder jobs with lease-safe suppression of the stale ones. Before approval `task_id` names the task that would change and `task_title` and `task_due` describe it. It is chosen automatically only when one open dated task fits: the one a confirmed update created or changed, else the only open dated task. Otherwise the reviewer chooses. `PATCH` accepts `task_id` to choose another task of the same application; an empty value makes a reschedule create a new task, and a cancellation needs a task. Rescheduling a finished task reopens it; cancelling one leaves it as it is. A cancellation approval marks the linked task `cancelled` and suppresses its unsent reminders without creating a deadline. The earlier event is never rewritten: application history exposes `superseded` on it and `supersedes_event_id` on the replacement. Decisions cannot be overwritten: a second approval or dismissal returns 409. Proposals, matches, evidence status and the supersession chain are included in account export and erased on account deletion.

**Résumé review-before-save contract.** `POST /api/resume/extract` is an offline function of the submitted text: it recognises only exact known headings (`summary`/`profile`, `experience`/`employment`, `education`, `projects`, `skills`, `certifications` and their listed aliases), groups paragraphs by blank lines into entries without assigning a role, employer or date, splits skills only on explicit separators, and leaves every unplaced line in `other` verbatim. Nothing is written. `PUT /api/resume/master` accepts only `sections`, `confirm` and `expected_updated_at`: a save without `confirm: true` is rejected, a new master requires an empty stamp, and a replacement requires the exact `updated_at` returned by the preceding `GET`, so a stale review cannot overwrite newer work. Unknown JSON fields, owner fields, invalid enums and out-of-bound fields are rejected with 400; a missing other-owner row is 404; a stale stamp is 409; unavailable storage is 503. Attachment fields describe metadata the caller already holds: no bytes are uploaded, stored, opened or parsed, so no attachment content is implied by the record. Every owner comes from the verified session. Account export includes the master and evidence rows with no internal owner keys, and account deletion plus post-restore reconciliation erase both tables.

**Capture retry contract.** `POST /api/intake/evidence` is idempotent per owner using a deterministic dedupe key: a normalized provider Message-ID when present, otherwise a digest of the normalized subject, from address and content hash. Transport-only differences (Date or relay headers, source type, filename, CRLF vs LF) do not create a second row. A repeat returns the existing evidence unchanged, so its retention deadline and review status are never reset and no second proposal or alert is produced. The owner advisory lock and a unique `(user_id, dedupe_key)` index make concurrent captures safe; once retention cleanup physically removes an expired row, the same evidence may be captured again. The response shape and status codes are unchanged; no new field is exposed.

Database access is restricted at both layers: the applications table has row-level security with no direct client policies, the backend role needs its own grants, and every query filters by the authenticated owner. Task data lives in its own additive table with a deadline-shape constraint; its rollback drops only task rows.

## Single-VPS deployment

The root `docker-compose.yml` runs PostgreSQL, the API, reminder worker, web app, and Caddy. The API and worker apply the embedded database migrations at startup. PostgreSQL is private to the Compose network and its data is kept in the `postgres_data` volume. The local `auth.users` table is a compatibility stub for legacy foreign keys; Clerk remains the sign-in provider.

1. Point a DNS name at the VPS and allow inbound TCP ports 80 and 443 (UDP 443 is optional for HTTP/3).
2. Copy `.env.example` to `.env`, set `DOMAIN`, generate a URL-safe `POSTGRES_PASSWORD` (for example, `openssl rand -hex 32`), and fill in the Clerk publishable, secret, issuer, and JWKS values. Set `RESEND_*` only when email sending or verification is enabled. Forwarding stays disabled until its domain and signing keys are configured.
3. Start the stack with `docker compose up -d --build`. Caddy obtains and renews HTTPS certificates for `DOMAIN` automatically.

Use `docker compose logs -f api worker` to read service events. Redacted counters are available only inside the Docker network at `api:8080/internal/metrics` and `worker:8081/internal/metrics`; the worker's `/health` endpoint reports stale poll heartbeats, and neither internal endpoint is routed through Caddy. This Compose file does not configure off-site PostgreSQL backups; set those up before relying on the VPS as the only copy of user data.
