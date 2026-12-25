package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hireloop/api/db/migrations"
	"hireloop/api/internal/discovery"
	"hireloop/api/internal/reminders"
	"hireloop/api/internal/resume"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// The SQL integration tests are opt-in and MUST only point at a freshly
// created disposable database. They never connect by default and use only
// synthetic owners and synthetic email addresses.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("HIRELOOP_ACCOUNTS_TEST_DATABASE_URL")
	if url == "" {
		url = os.Getenv("HIRELOOP_TEST_DATABASE_URL")
	}
	if url == "" {
		t.Skip("set HIRELOOP_ACCOUNTS_TEST_DATABASE_URL to a disposable database to run account SQL tests")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatalf("open disposable database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to disposable database: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS auth;
		CREATE TABLE IF NOT EXISTS auth.users (id uuid PRIMARY KEY, email text NOT NULL UNIQUE);`); err != nil {
		t.Fatalf("prepare synthetic auth schema: %v", err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

type fixture struct {
	subject    string
	supabaseID string
	appID      string
	taskID     string
	jobID      string
	emailID    string
	owners     []string
}

func seedOwner(t *testing.T, ctx context.Context, db *sql.DB, label string, many bool) fixture {
	t.Helper()
	suffix := fmt.Sprintf("%s_%d", label, time.Now().UTC().UnixNano())
	f := fixture{
		subject:    "clerk_" + suffix,
		supabaseID: newUUID(t),
	}
	f.owners = []string{f.subject, f.supabaseID}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO auth.users (id, email) VALUES ($1, $2)`, f.supabaseID, suffix+"@example.test"); err != nil {
		t.Fatalf("seed auth user: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO user_identities (clerk_subject, supabase_user_id) VALUES ($1, $2)`, f.subject, f.supabaseID); err != nil {
		t.Fatalf("seed identity: %v", err)
	}
	for i, owner := range f.owners {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO application_email_identities (user_id, email_address, label, verified_at) VALUES ($1, $2, $3, now())`,
			owner, fmt.Sprintf("%s-%d@example.test", suffix, i), "Test address"); err != nil {
			t.Fatalf("seed application email identity: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO application_email_identity_sends (user_id, sent_at) VALUES ($1, now())`, owner); err != nil {
			t.Fatalf("seed application email send record: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO intake_request_events (user_id, event_type, bucket_hash) VALUES ($1, 'rate_limit', decode(repeat('ab', 32), 'hex'))`, owner); err != nil {
			t.Fatalf("seed intake request event: %v", err)
		}
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		// Direct SQL cleanup bypasses the tombstone guard; these are synthetic rows.
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM auth.users WHERE id = $1`, f.supabaseID); err != nil {
			t.Errorf("cleanup auth user: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM account_deletions WHERE clerk_subject = $1`, f.subject); err != nil {
			t.Errorf("cleanup tombstone: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM application_email_identities WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup application email identities: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM application_email_identity_sends WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup application email send records: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM intake_request_events WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup intake request events: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM intake_evidence WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup intake evidence: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM resume_evidence_items WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup resume evidence: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM resume_master WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup resume master: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM application_contacts WHERE user_id = ANY($1::text[])`, f.owners); err != nil {
			t.Errorf("cleanup contacts: %v", err)
		}
	})

	// Mix both ownership key variants so deletion must erase rows keyed by
	// Clerk subject and by bound Supabase UUID.
	var owner string
	insertApp := func(i int) string {
		if i%2 == 0 {
			owner = f.subject
		} else {
			owner = f.supabaseID
		}
		var id string
		if err := db.QueryRowContext(ctx,
			`INSERT INTO applications (user_id, company, role, status) VALUES ($1, $2, $3, 'saved') RETURNING id`,
			owner, fmt.Sprintf("Company %d", i), "Engineer").Scan(&id); err != nil {
			t.Fatalf("seed application: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO application_events (user_id, application_id, event_type, to_status) VALUES ($1, $2, 'created', 'saved')`,
			owner, id); err != nil {
			t.Fatalf("seed application event: %v", err)
		}
		return id
	}

	count := 1
	if many {
		count = 60
	}
	var firstTaskID, firstJobID, firstEmailID string
	for i := 0; i < count; i++ {
		id := insertApp(i)
		if i == 0 {
			f.appID = id
		}
		if i >= 2 {
			continue
		}
		taskOwner := owner
		dueAt := time.Now().UTC().Add(48 * time.Hour)
		var taskID string
		var jobID string
		if i == 0 {
			if err := db.QueryRowContext(ctx, `
				INSERT INTO tasks (user_id, application_id, title, status, due_precision, due_at, time_zone)
				VALUES ($1, $2, $3, 'open', 'instant', $4, 'Asia/Kolkata') RETURNING id`,
				taskOwner, id, "Instant task", dueAt).Scan(&taskID); err != nil {
				t.Fatalf("seed instant task: %v", err)
			}
			if err := db.QueryRowContext(ctx, `
				INSERT INTO reminder_jobs (user_id, task_id, due_at, delivery_state, reminder_timing, true_deadline)
				VALUES ($1, $2, $3, 'scheduled', '24h_before', $3) RETURNING id`,
				taskOwner, taskID, dueAt).Scan(&jobID); err != nil {
				t.Fatalf("seed instant job: %v", err)
			}
		} else {
			day := dueAt.Format("2006-01-02")
			if err := db.QueryRowContext(ctx, `
				INSERT INTO tasks (user_id, application_id, title, status, due_precision, due_date, reminder_zone)
				VALUES ($1, $2, $3, 'open', 'date', $4, 'Asia/Kolkata') RETURNING id`,
				taskOwner, id, "Date task", day).Scan(&taskID); err != nil {
				t.Fatalf("seed date task: %v", err)
			}
			if err := db.QueryRowContext(ctx, `
				INSERT INTO reminder_jobs (user_id, task_id, due_at, delivery_state, reminder_timing, due_day, reminder_zone)
				VALUES ($1, $2, $3, 'scheduled', 'day_before_approx', $4, 'Asia/Kolkata') RETURNING id`,
				taskOwner, taskID, dueAt, day).Scan(&jobID); err != nil {
				t.Fatalf("seed approximate job: %v", err)
			}
		}
		if firstTaskID == "" {
			firstTaskID, f.taskID = taskID, taskID
		}
		if firstJobID == "" {
			firstJobID, f.jobID = jobID, jobID
		}
		emailID := fmt.Sprintf("email_%s_%d", suffix, i)
		if _, err := db.ExecContext(ctx, `
			INSERT INTO reminder_provider_emails (provider_email_id, job_id, user_id, delivery_version)
			VALUES ($1, $2, $3, 1)`, emailID, jobID, taskOwner); err != nil {
			t.Fatalf("seed provider email: %v", err)
		}
		if firstEmailID == "" {
			firstEmailID, f.emailID = emailID, emailID
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO reminder_delivery_payloads (job_id, delivery_version, recipient, subject, text_body)
			VALUES ($1, 1, $2, 'subject', 'body')`, jobID, suffix+"@example.test"); err != nil {
			t.Fatalf("seed payload: %v", err)
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO reminder_email_events (provider_event_id, provider_email_id, job_id, event_type, resolution)
			VALUES ($1, $2, $3, 'delivered', 'applied')`, "evt_"+emailID, emailID, jobID); err != nil {
			t.Fatalf("seed webhook event: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO user_notification_settings (user_id, reminders_enabled) VALUES ($1, false)`, f.subject); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	// Evidence is seeded under both ownership key variants, like applications,
	// so export and deletion must cover both.
	for _, owner := range f.owners {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO intake_evidence
				(user_id, source_type, excerpt, content_hash, metadata, retention_until)
			VALUES ($1, 'paste', $2, repeat('a', 64), '{"source_kind":"text"}'::jsonb, now() + interval '7 days')`,
			owner, "Seeded evidence for "+label); err != nil {
			t.Fatalf("seed intake evidence: %v", err)
		}
		// Master résumé and evidence rows are seeded under both owner-key
		// variants so export and deletion must cover each of them.
		if _, err := db.ExecContext(ctx, `
			INSERT INTO resume_master
				(user_id, summary, experience, education, projects, skills, certifications, other)
			VALUES ($1, $2, '[]'::jsonb, '[]'::jsonb, '[]'::jsonb, '[]'::jsonb, '[]'::jsonb, '["unplaced"]'::jsonb)`,
			owner, "Seeded master for "+label); err != nil {
			t.Fatalf("seed resume master: %v", err)
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO resume_evidence_items
				(user_id, item_type, title, description, skills, attachment_filename,
				 attachment_size_bytes, attachment_content_type)
			VALUES ($1, 'project', $2, $3, '["Go"]'::jsonb,
			        'proof.txt', 12, 'text/plain')`, owner, "Item for "+label, "Seeded resume evidence for "+label); err != nil {
			t.Fatalf("seed resume evidence: %v", err)
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO application_contacts (user_id, application_id, name, email)
			VALUES ($1, $2, $3, 'recruiter@example.test')`, owner, f.appID, "Contact for "+label); err != nil {
			t.Fatalf("seed application contact: %v", err)
		}
	}
	var snapshotID string
	if err := db.QueryRowContext(ctx, `INSERT INTO resume_job_snapshots (user_id, application_id, source_kind, text, content_hash, char_count) VALUES ($1,$2,'paste','Job',repeat('a',64),3) RETURNING id::text`, f.subject, f.appID).Scan(&snapshotID); err != nil {
		t.Fatalf("seed job snapshot: %v", err)
	}
	month := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, owner := range f.owners {
		if _, err := db.ExecContext(ctx, `INSERT INTO resume_provider_consents (user_id, provider_id, operation, enabled) VALUES ($1,'mock','tailor_resume',true)`, owner); err != nil {
			t.Fatalf("seed provider consent: %v", err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO resume_ai_budgets (user_id, month, limit_units, spent_units) VALUES ($1,$2,100,0)`, owner, month); err != nil {
			t.Fatalf("seed AI budget: %v", err)
		}
	}
	var estimateID string
	if err := db.QueryRowContext(ctx, `INSERT INTO resume_ai_calls
		(user_id, application_id, snapshot_id, provider_id, model, operation, prompt_hash, snapshot_hash,
		 master_updated_at, nonce, estimated_tokens_in, estimated_tokens_out, estimated_units,
		 actual_tokens_in, actual_tokens_out, actual_units, outcome, expires_at, used_at, budget_month)
		VALUES ($1,$2,$3,'mock','deterministic-v1','tailor_resume',repeat('b',64),repeat('a',64),now(),repeat('c',32),5,2,7,5,2,7,'succeeded',now()+interval '10 minutes',now(),$4)
		RETURNING id::text`, f.subject, f.appID, snapshotID, month).Scan(&estimateID); err != nil {
		t.Fatalf("seed AI call: %v", err)
	}
	var requestID string
	if err := db.QueryRowContext(ctx, `INSERT INTO resume_tailor_requests
		(user_id, application_id, snapshot_id, estimate_id, master_updated_at, provider_id, model, prompt_hash, job_hash)
		VALUES ($1,$2,$3,$4,now(),'mock','deterministic-v1',repeat('b',64),repeat('a',64)) RETURNING id::text`,
		f.subject, f.appID, snapshotID, estimateID).Scan(&requestID); err != nil {
		t.Fatalf("seed tailoring request: %v", err)
	}
	var suggestionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO resume_suggestions (user_id, request_id, position, payload) VALUES ($1,$2,0,'{"type":"add_skill","section":"skills","original":"","proposed":"Go","evidence_refs":["e1"],"matched_keywords":[],"confidence":"low","reason":"Seeded"}'::jsonb) RETURNING id::text`, f.subject, requestID).Scan(&suggestionID); err != nil {
		t.Fatalf("seed suggestion: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO resume_suggestion_decisions (user_id, suggestion_id, request_id, decision) VALUES ($1,$2,$3,'accepted')`, f.subject, suggestionID, requestID); err != nil {
		t.Fatalf("seed suggestion decision: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO resume_tailored_versions (user_id, application_id, request_id, snapshot_id, master_updated_at, provider_id, model, job_hash, sections) VALUES ($1,$2,$3,$4,now(),'mock','deterministic-v1',repeat('a',64),'{"summary":"Tailored","experience":[],"education":[],"projects":[],"skills":["Go"],"certifications":[],"other":[]}'::jsonb)`, f.subject, f.appID, requestID, snapshotID); err != nil {
		t.Fatalf("seed tailored version: %v", err)
	}
	return f
}

type rowCounts struct {
	applications, events, tasks, jobs, settings, identities, authUsers int
	emailIdentities                                                    int
	emailIdentitySends                                                 int
	providerEmails, payloads, webhookEvents, intakeEvidence            int
	intakeRequestEvents                                                int
	masterResume, resumeEvidence, jobSnapshots                         int
	aiConsents, aiBudgets, aiCalls, tailoringRequests, suggestions     int
	suggestionDecisions, tailoredVersions                              int
	contacts                                                           int
}

func countRows(t *testing.T, ctx context.Context, db *sql.DB, f fixture) rowCounts {
	t.Helper()
	var c rowCounts
	queries := []struct {
		query string
		args  []any
		dest  *int
	}{
		{`SELECT count(*) FROM applications WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.applications},
		{`SELECT count(*) FROM application_events WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.events},
		{`SELECT count(*) FROM tasks WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.tasks},
		{`SELECT count(*) FROM reminder_jobs WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.jobs},
		{`SELECT count(*) FROM user_notification_settings WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.settings},
		{`SELECT count(*) FROM user_identities WHERE clerk_subject = $1`, []any{f.subject}, &c.identities},
		{`SELECT count(*) FROM application_email_identities WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.emailIdentities},
		{`SELECT count(*) FROM application_email_identity_sends WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.emailIdentitySends},
		{`SELECT count(*) FROM auth.users WHERE id = $1`, []any{f.supabaseID}, &c.authUsers},
		{`SELECT count(*) FROM reminder_provider_emails WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.providerEmails},
		{`SELECT count(*) FROM reminder_delivery_payloads WHERE job_id = $1`, []any{f.jobID}, &c.payloads},
		{`SELECT count(*) FROM reminder_email_events WHERE job_id = $1 OR provider_email_id = $2`, []any{f.jobID, f.emailID}, &c.webhookEvents},
		{`SELECT count(*) FROM intake_evidence WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.intakeEvidence},
		{`SELECT count(*) FROM intake_request_events WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.intakeRequestEvents},
		{`SELECT count(*) FROM resume_job_snapshots WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.jobSnapshots},
		{`SELECT count(*) FROM resume_provider_consents WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.aiConsents},
		{`SELECT count(*) FROM resume_ai_budgets WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.aiBudgets},
		{`SELECT count(*) FROM resume_ai_calls WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.aiCalls},
		{`SELECT count(*) FROM resume_tailor_requests WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.tailoringRequests},
		{`SELECT count(*) FROM resume_suggestions WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.suggestions},
		{`SELECT count(*) FROM resume_suggestion_decisions WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.suggestionDecisions},
		{`SELECT count(*) FROM resume_tailored_versions WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.tailoredVersions},
		{`SELECT count(*) FROM resume_master WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.masterResume},
		{`SELECT count(*) FROM resume_evidence_items WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.resumeEvidence},
		{`SELECT count(*) FROM application_contacts WHERE user_id = ANY($1::text[])`, []any{f.owners}, &c.contacts},
	}
	for _, q := range queries {
		if err := db.QueryRowContext(ctx, q.query, q.args...).Scan(q.dest); err != nil {
			t.Fatalf("count rows: %v", err)
		}
	}
	return c
}

func requireZero(t *testing.T, phase string, c rowCounts) {
	t.Helper()
	if c != (rowCounts{}) {
		t.Fatalf("%s: deleted owner still has rows: %+v", phase, c)
	}
}

func newUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func stubEmail(email string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return email, nil }
}

func TestExportSnapshotIncludesAllOwnerRows(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	target := seedOwner(t, ctx, db, "export_target", true)
	control := seedOwner(t, ctx, db, "export_control", true)
	// The explicit category is stored on the task and must survive export,
	// including the owner-key variant where the row belongs to the Supabase id.
	const category = "review_needed"
	if _, err := db.ExecContext(ctx,
		`UPDATE tasks SET category = $1 WHERE user_id = ANY($2::text[]) AND title = 'Instant task'`,
		category, []string{target.subject, target.supabaseID}); err != nil {
		t.Fatalf("seed task category: %v", err)
	}
	// The unverified "address used to apply" is stored per application and must
	// be exported with it, for both owner-key variants.
	const appliedWith = "applied-with@example.test"
	if _, err := db.ExecContext(ctx, `UPDATE applications SET application_email = $1 WHERE user_id IN ($2, $3)`,
		appliedWith, target.subject, target.supabaseID); err != nil {
		t.Fatalf("seed application email: %v", err)
	}
	aliasHash := strings.Repeat("d", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO intake_aliases (user_id, token_hash, status) VALUES ($1, $2, 'active')`, target.subject, aliasHash); err != nil {
		t.Fatalf("seed forwarding alias: %v", err)
	}
	discoverySourceID := "export_" + aliasHash[:12]
	if _, err := db.ExecContext(ctx, `INSERT INTO discovery_sources (id,name,adapter_id,endpoint,allowed_hosts)
		VALUES ($1,'Fixture source','fixture',$2,'["jobs.example.test"]'::jsonb)`, discoverySourceID, "https://jobs.example.test/feed"); err != nil {
		t.Fatalf("seed discovery source: %v", err)
	}
	var discoveryListingID string
	if err := db.QueryRowContext(ctx, `INSERT INTO discovery_listings (source_id,title,company,location,fetched_at,freshness_at,listing_url,content_hash)
		VALUES ($1,'Engineer','Acme','Remote',now(),now(),'https://jobs.example.test/42',repeat('e',64)) RETURNING id::text`, discoverySourceID).Scan(&discoveryListingID); err != nil {
		t.Fatalf("seed discovery listing: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO discovery_preferences (user_id,role_keywords,locations,remote_policy,visa_required,hidden_sources)
		VALUES ($1,'["Go"]'::jsonb,'["Remote"]'::jsonb,'remote',false,'["fixture"]'::jsonb)`, target.subject); err != nil {
		t.Fatalf("seed discovery preferences: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO discovery_saved_listings (user_id,listing_id,application_id,attribution_snapshot)
		VALUES ($1,$2,$3,'[{"source_id":"fixture","source_name":"Fixture source","listing_url":"https://jobs.example.test/42"}]'::jsonb)`,
		target.subject, discoveryListingID, target.appID); err != nil {
		t.Fatalf("seed saved discovery listing: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), `DELETE FROM intake_aliases WHERE user_id = $1`, target.subject); err != nil {
			t.Errorf("cleanup forwarding alias: %v", err)
		}
		if _, err := db.ExecContext(context.Background(), `DELETE FROM discovery_saved_listings WHERE user_id=$1`, target.subject); err != nil {
			t.Errorf("cleanup saved discovery listing: %v", err)
		}
		if _, err := db.ExecContext(context.Background(), `DELETE FROM discovery_preferences WHERE user_id=$1`, target.subject); err != nil {
			t.Errorf("cleanup discovery preferences: %v", err)
		}
		if _, err := db.ExecContext(context.Background(), `DELETE FROM discovery_listings WHERE id=$1`, discoveryListingID); err != nil {
			t.Errorf("cleanup discovery listing: %v", err)
		}
		if _, err := db.ExecContext(context.Background(), `DELETE FROM discovery_sources WHERE id=$1`, discoverySourceID); err != nil {
			t.Errorf("cleanup discovery source: %v", err)
		}
	})

	store := &Store{DB: db, VerifiedEmail: stubEmail("verified@example.test")}
	export, err := store.Export(ctx, target.subject)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(export.JobSnapshots) != 1 || export.JobSnapshots[0].Text != "Job" {
		t.Fatalf("job snapshot export: %+v", export.JobSnapshots)
	}
	if len(export.AIConsents) != 2 || len(export.AIBudgets) != 2 || len(export.JobSnapshots[0].AICalls) != 1 ||
		len(export.JobSnapshots[0].TailoringRequests) != 1 || len(export.JobSnapshots[0].TailoringRequests[0].Suggestions) != 1 ||
		export.JobSnapshots[0].TailoringRequests[0].TailoredVersion == nil {
		t.Fatalf("tailoring export omitted rows: consents=%d budgets=%d snapshots=%+v",
			len(export.AIConsents), len(export.AIBudgets), export.JobSnapshots)
	}
	request := export.JobSnapshots[0].TailoringRequests[0]
	if decision := request.Suggestions[0].Decision; decision == nil || decision.Decision != "accepted" {
		t.Fatalf("suggestion decision missing from request export: %+v", request.Suggestions[0])
	}
	if export.SchemaVersion != 16 {
		t.Fatalf("schema version = %d, want 16 (ExportSchemaVersion)", export.SchemaVersion)
	}
	if len(export.ApplicationContacts) != len(target.owners) {
		t.Fatalf("application contacts = %+v, want one per owner-key variant", export.ApplicationContacts)
	}
	if len(export.EmailIdentities) != 2 || !export.EmailIdentities[0].Verified || !export.EmailIdentities[1].Verified || len(export.EmailIdentitySends) != 2 {
		t.Fatalf("email identities = %+v, want both owner-key variants", export.EmailIdentities)
	}
	if len(export.ForwardingAliases) != 1 {
		t.Fatalf("forwarding aliases = %+v, want one alias", export.ForwardingAliases)
	}
	if len(export.DiscoveryPreferences) != 1 || len(export.DiscoverySavedListings) != 1 || len(export.DiscoverySavedListings[0].Attribution) != 1 {
		t.Fatalf("discovery export omitted owner data: preferences=%+v saved=%+v", export.DiscoveryPreferences, export.DiscoverySavedListings)
	}
	if savedJSON, err := json.Marshal(export.DiscoverySavedListings); err != nil || strings.Contains(string(savedJSON), target.appID) || strings.Contains(string(savedJSON), "application_id") {
		t.Fatalf("discovery export leaked internal ids: %s err=%v", savedJSON, err)
	}
	archiveData, err := json.Marshal(struct {
		ForwardingAliases      []ForwardingAliasExport        `json:"forwarding_aliases"`
		JobSnapshots           []JobSnapshotExport            `json:"job_snapshots"`
		EmailIdentities        []EmailIdentityExport          `json:"email_identities"`
		EmailIdentitySends     []EmailIdentitySendExport      `json:"email_identity_sends"`
		AIConsents             []resume.ProviderConsent       `json:"ai_consents"`
		AIBudgets              []resume.AIBudget              `json:"ai_budgets"`
		DiscoveryPreferences   []discovery.PreferencesExport  `json:"discovery_preferences"`
		DiscoverySavedListings []discovery.SavedListingExport `json:"discovery_saved_listings"`
	}{export.ForwardingAliases, export.JobSnapshots, export.EmailIdentities, export.EmailIdentitySends, export.AIConsents, export.AIBudgets, export.DiscoveryPreferences, export.DiscoverySavedListings})
	if err != nil {
		t.Fatalf("marshal new export sections: %v", err)
	}
	for _, forbidden := range []string{"\"id\":", "\"application_id\":", "\"snapshot_id\":", "\"request_id\":", "\"suggestion_id\":", "token_hash", "verification_code_hash", "content_hash", "prompt_hash", "snapshot_hash", "job_hash", "nonce"} {
		if strings.Contains(string(archiveData), forbidden) {
			t.Errorf("new export sections contain internal or secret field %q", forbidden)
		}
	}
	if strings.Contains(string(archiveData), aliasHash) {
		t.Error("forwarding token hash was exported")
	}
	if export.Identity.ClerkSubject != target.subject || export.Identity.PrimaryEmail != "verified@example.test" {
		t.Fatalf("identity = %+v", export.Identity)
	}
	if len(export.Applications) != 60 {
		t.Fatalf("applications = %d, want 60 (no pagination truncation)", len(export.Applications))
	}
	events := 0
	for _, app := range export.Applications {
		events += len(app.Events)
		if app.ApplicationEmail != appliedWith {
			t.Fatalf("application email missing from export: %+v", app.Application)
		}
	}
	if events != 60 {
		t.Fatalf("application events = %d, want 60", events)
	}
	if len(export.Tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(export.Tasks))
	}
	foundDate, foundInstant, foundCategory := false, false, false
	for _, task := range export.Tasks {
		if task.DuePrecision == "date" && task.DueDate != "" {
			foundDate = true
			if task.Category != "" {
				t.Fatalf("uncategorized task gained a category: %+v", task)
			}
		}
		if task.DuePrecision == "instant" && task.DueAt != "" && task.TimeZone != "" {
			foundInstant = true
			if task.Category == category {
				foundCategory = true
			}
		}
	}
	if !foundInstant || !foundDate || !foundCategory {
		t.Fatalf("deadline representations or category were not preserved: %+v", export.Tasks)
	}
	if len(export.NotificationSettings) != 1 || export.NotificationSettings[0].RemindersEnabled {
		t.Fatalf("notification settings = %+v", export.NotificationSettings)
	}
	if len(export.MasterResume) != 2 {
		t.Fatalf("master resume = %d, want 2 (both owner-key variants)", len(export.MasterResume))
	}
	for _, master := range export.MasterResume {
		if !strings.Contains(master.Sections.Summary, "Seeded master for export_target") ||
			len(master.Sections.Other) != 1 {
			t.Fatalf("master missing from export: %+v", master)
		}
		if master.UpdatedAt == "" {
			t.Fatal("master stamp missing from export")
		}
	}
	if len(export.ResumeEvidence) != 2 {
		t.Fatalf("resume evidence = %d, want 2 (both owner-key variants)", len(export.ResumeEvidence))
	}
	for _, item := range export.ResumeEvidence {
		if !strings.Contains(item.Title, "Item for export_target") || item.OwnerID != "" ||
			item.Attachment == nil || len(item.Skills) != 1 {
			t.Fatalf("resume evidence missing from export: %+v", item)
		}
	}
	if len(export.IntakeEvidence) != 2 {
		t.Fatalf("intake evidence = %d, want 2 (both owner-key variants)", len(export.IntakeEvidence))
	}
	for _, item := range export.IntakeEvidence {
		if !strings.Contains(item.Excerpt, "Seeded evidence for export_target") {
			t.Fatalf("intake evidence missing from export: %+v", item)
		}
		if item.Metadata.SourceKind != "text" {
			t.Fatalf("export lost intake metadata: %+v", item)
		}
		evidenceJSON, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal intake evidence export: %v", err)
		}
		for _, forbidden := range []string{`"message_id"`, `"content_hash"`, strings.Repeat("a", 64)} {
			if strings.Contains(string(evidenceJSON), forbidden) {
				t.Fatalf("intake evidence export contains %q: %s", forbidden, evidenceJSON)
			}
		}
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, forbidden := range []string{"provider_email_id", "text_body", "recipient", "lease_token", "delivery_payloads", `"message_id"`, `"content_hash"`, "Seeded evidence for export_control", "Seeded master for export_control", "Item for export_control", "Seeded resume evidence for export_control"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("export leaks operational internals or another owner's evidence: %q", forbidden)
		}
	}
	if strings.Contains(body, control.subject) || strings.Contains(body, control.supabaseID) {
		t.Error("export contains another owner's identifiers")
	}
	if strings.Contains(body, `"supabase_user_id"`) || strings.Contains(body, `"user_id"`) ||
		strings.Contains(body, target.supabaseID) {
		t.Error("export contains internal owner identifiers")
	}
	if _, err := time.Parse(time.RFC3339, export.ExportedAt); err != nil {
		t.Errorf("exported_at is not an instant: %q", export.ExportedAt)
	}
}

func TestGateReportsStateAndOwnerInOneLookup(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := &Store{DB: db}

	bound := seedOwner(t, ctx, db, "gate_bound", false)
	state, owner, isBound, err := store.Gate(ctx, bound.subject)
	if err != nil || state != StatusActive || !isBound || owner != bound.supabaseID {
		t.Fatalf("bound Gate = %q %q %v %v", state, owner, isBound, err)
	}

	fresh := "clerk_gate_new_" + time.Now().UTC().Format(time.RFC3339Nano)
	state, owner, isBound, err = store.Gate(ctx, fresh)
	if err != nil || state != StatusActive || isBound || owner != "" {
		t.Fatalf("unbound Gate = %q %q %v %v", state, owner, isBound, err)
	}

	if _, err := store.Delete(ctx, bound.subject); err != nil {
		t.Fatalf("delete: %v", err)
	}
	want, err := store.Status(ctx, bound.subject)
	if err != nil {
		t.Fatal(err)
	}
	state, _, _, err = store.Gate(ctx, bound.subject)
	if err != nil || state != want || state == StatusActive {
		t.Fatalf("deleted Gate state = %q (Status %q), %v", state, want, err)
	}

	if _, _, _, err := store.Gate(ctx, "  "); err == nil {
		t.Fatal("blank subject accepted")
	}
}

func TestExportEmptyAccountIsValid(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := &Store{DB: db, VerifiedEmail: stubEmail("empty@example.test")}
	export, err := store.Export(ctx, "clerk_empty_"+time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("export empty account: %v", err)
	}
	if export.Applications == nil || export.Tasks == nil || export.EmailIdentities == nil || export.EmailIdentitySends == nil ||
		export.ForwardingAliases == nil || export.JobSnapshots == nil || export.NotificationSettings == nil || export.IntakeEvidence == nil ||
		export.MasterResume == nil || export.ResumeEvidence == nil || export.DiscoveryPreferences == nil || export.DiscoverySavedListings == nil {
		t.Fatal("empty arrays must be present, not null")
	}
}

func TestExportComputesApplicationEmailVerified(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner := "clerk_email_ver_" + time.Now().UTC().Format("20060102150405.000000000")
	otherOwner := owner + "_other"
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = db.ExecContext(cleanupCtx, `DELETE FROM applications WHERE user_id IN ($1, $2)`, owner, otherOwner)
		_, _ = db.ExecContext(cleanupCtx, `DELETE FROM application_email_identities WHERE user_id IN ($1, $2)`, owner, otherOwner)
	})

	if _, err := db.ExecContext(ctx,
		`INSERT INTO application_email_identities (user_id, email_address, label, verified_at)
		 VALUES ($1, 'verified@example.test', 'Work', now()),
		        ($1, 'unverified@example.test', 'Personal', NULL),
		        ($2, 'other-owner@example.test', 'Other', now())`,
		owner, otherOwner); err != nil {
		t.Fatalf("seed identities: %v", err)
	}
	apps := []struct {
		company string
		email   any
		want    bool
	}{
		{"VerifiedCo", "Verified@Example.test", true},
		{"UnverifiedCo", "unverified@example.test", false},
		{"OtherOwnerCo", "other-owner@example.test", false},
		{"NoEmailCo", nil, false},
	}
	for _, a := range apps {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO applications (user_id, company, role, status, application_email) VALUES ($1, $2, 'Eng', 'applied', $3)`,
			owner, a.company, a.email); err != nil {
			t.Fatalf("seed app %s: %v", a.company, err)
		}
	}

	store := &Store{DB: db, VerifiedEmail: stubEmail("primary@example.test")}
	export, err := store.Export(ctx, owner)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(export.Applications) != len(apps) {
		t.Fatalf("exported %d apps, want %d", len(export.Applications), len(apps))
	}
	gotByCompany := map[string]bool{}
	for _, a := range export.Applications {
		gotByCompany[a.Company] = a.ApplicationEmailVerified
	}
	for _, a := range apps {
		if got := gotByCompany[a.company]; got != a.want {
			t.Errorf("%s ApplicationEmailVerified = %v, want %v", a.company, got, a.want)
		}
	}
}

func TestExportOmitsExpiredIntakeEvidence(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "expired_evidence", false)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO intake_evidence
			(user_id, source_type, excerpt, content_hash, metadata, retention_until)
		VALUES ($1, 'paste', 'expired capture', repeat('a', 64), '{"source_kind":"text"}'::jsonb, now() - interval '1 minute')`,
		f.subject); err != nil {
		t.Fatalf("seed expired evidence: %v", err)
	}

	store := &Store{DB: db, VerifiedEmail: stubEmail("expired@example.test")}
	export, err := store.Export(ctx, f.subject)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(export.IntakeEvidence) != 2 {
		t.Fatalf("intake evidence = %d, want 2 fresh rows only", len(export.IntakeEvidence))
	}
	for _, item := range export.IntakeEvidence {
		if item.Excerpt == "expired capture" {
			t.Fatalf("export included expired evidence: %+v", item)
		}
	}
}

func TestDeleteAccountIsAtomicAndIdempotent(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "atomic", false)

	// Inject a failure into the middle of the erasure: no data may be lost and
	// no tombstone may remain when the transaction rolls back.
	if _, err := db.ExecContext(ctx, `CREATE OR REPLACE FUNCTION pg_temp.fail_settings_delete() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'injected failure'; END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE CONSTRAINT TRIGGER fail_settings_delete
		AFTER DELETE ON user_notification_settings DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION pg_temp.fail_settings_delete()`); err != nil {
		t.Fatal(err)
	}
	store := &Store{DB: db}
	if _, err := store.Delete(ctx, f.subject); err == nil {
		t.Fatal("injected failure must abort deletion")
	}
	if got := countRows(t, ctx, db, f); got == (rowCounts{}) {
		t.Fatal("rolled-back deletion erased data")
	}
	var tombstones int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM account_deletions WHERE clerk_subject = $1`, f.subject).Scan(&tombstones); err != nil || tombstones != 0 {
		t.Fatalf("tombstone survived rollback: %d, %v", tombstones, err)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER fail_settings_delete ON user_notification_settings`); err != nil {
		t.Fatal(err)
	}

	first, err := store.Delete(ctx, f.subject)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	second, err := store.Delete(ctx, f.subject)
	if err != nil {
		t.Fatalf("repeat delete: %v", err)
	}
	if first.State != StatusPending || second.State != StatusPending {
		t.Fatalf("states = %q, %q", first.State, second.State)
	}
	requireZero(t, "after idempotent delete", countRows(t, ctx, db, f))
}

func TestLateProviderWebhookIsDiscardedAfterDeletion(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "late_webhook", false)
	if _, err := (&Store{DB: db}).Delete(ctx, f.subject); err != nil {
		t.Fatalf("delete owner: %v", err)
	}

	applied, err := (&reminders.Store{DB: db}).RecordWebhookEvent(ctx,
		"evt_late_after_"+f.emailID, f.emailID, "email.delivered",
		reminders.Transition{State: reminders.StateDelivered, Note: "late callback"})
	if err != nil || applied {
		t.Fatalf("late webhook = %v, %v; want discarded", applied, err)
	}
	var events, hashes int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reminder_email_events WHERE provider_event_id = $1`, "evt_late_after_"+f.emailID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM account_deletion_provider_hashes WHERE clerk_subject = $1`, f.subject).Scan(&hashes); err != nil {
		t.Fatal(err)
	}
	if events != 0 || hashes != 1 {
		t.Fatalf("late events = %d, provider-id fingerprints = %d; want 0, 1", events, hashes)
	}
}

func TestWebhookResolvedBeforeDeletionWaitsAndIsDiscarded(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "webhook_delete_race", false)
	name := fmt.Sprintf("phase5_race_%d", time.Now().UTC().UnixNano())
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION public.%s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF OLD.user_id = '%s' THEN PERFORM pg_sleep(2); END IF; RETURN OLD; END $$`, name, f.subject)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER %s BEFORE DELETE ON reminder_jobs
		FOR EACH ROW EXECUTE FUNCTION public.%s()`, name, name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON reminder_jobs`, name))
		_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS public.%s()`, name))
	})

	deleteDone := make(chan error, 1)
	go func() {
		_, err := (&Store{DB: db}).Delete(ctx, f.subject)
		deleteDone <- err
	}()
	waitForPGWaitEvent(t, ctx, db, "PgSleep")
	webhookDone := make(chan error, 1)
	go func() {
		applied, err := (&reminders.Store{DB: db}).RecordWebhookEvent(ctx,
			"evt_race_after_"+f.emailID, f.emailID, "email.delivered",
			reminders.Transition{State: reminders.StateDelivered, Note: "callback raced with deletion"})
		if err == nil && applied {
			err = errors.New("webhook unexpectedly applied")
		}
		webhookDone <- err
	}()
	waitForPGWaitEvent(t, ctx, db, "advisory")
	if err := <-deleteDone; err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if err := <-webhookDone; err != nil {
		t.Fatalf("webhook after deletion won the owner lock: %v", err)
	}
	if n := rowCount(t, ctx, db, `SELECT count(*) FROM reminder_email_events WHERE provider_event_id = $1`, "evt_race_after_"+f.emailID); n != 0 {
		t.Fatalf("racing callback ledger rows = %d, want 0", n)
	}
}

func waitForPGWaitEvent(t *testing.T, ctx context.Context, db *sql.DB, waitEvent string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event = $1 AND pid <> pg_backend_pid()
		)`, waitEvent).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for PostgreSQL wait event %q", waitEvent)
}

func rowCount(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPendingDeletionRetryMovesAttemptedSubjectsBehindUntouchedOnes(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := &Store{DB: db}
	suffix := fmt.Sprintf("%d", time.Now().UTC().UnixNano())
	subjects := []string{"clerk_retry_a_" + suffix, "clerk_retry_b_" + suffix, "clerk_retry_c_" + suffix}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM account_deletions WHERE clerk_subject = ANY($1::text[])`, subjects)
	})
	base := time.Now().UTC().Add(-time.Hour)
	for i, subject := range subjects {
		at := base.Add(time.Duration(i) * time.Minute)
		if _, err := db.ExecContext(ctx, `INSERT INTO account_deletions (clerk_subject, state, created_at, updated_at)
			VALUES ($1, 'pending', $2, $2)`, subject, at); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.Pending(ctx, 2)
	if err != nil || len(first) != 2 || first[0].ClerkSubject != subjects[0] || first[1].ClerkSubject != subjects[1] {
		t.Fatalf("first pending batch = %+v, %v", first, err)
	}
	claimed, err := store.MarkAttempt(ctx, first[0].ClerkSubject)
	if err != nil || !claimed {
		t.Fatalf("claim first pending subject = %v, %v", claimed, err)
	}
	next, err := store.Pending(ctx, 2)
	if err != nil || len(next) != 2 || next[0].ClerkSubject != subjects[1] || next[1].ClerkSubject != subjects[2] {
		t.Fatalf("next pending batch after a failed attempt = %+v, %v", next, err)
	}
}

func TestConcurrentPendingDeletionAttemptClaimIsExclusive(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := &Store{DB: db}
	subject := fmt.Sprintf("clerk_retry_claim_%d", time.Now().UTC().UnixNano())
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM account_deletions WHERE clerk_subject = $1`, subject)
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletions (clerk_subject, state, created_at, updated_at)
		VALUES ($1, 'pending', now() - interval '2 minutes', now() - interval '2 minutes')`, subject); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan bool, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			claimed, err := store.MarkAttempt(ctx, subject)
			if err != nil {
				t.Errorf("claim pending deletion: %v", err)
				return
			}
			results <- claimed
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	claims := 0
	for claimed := range results {
		if claimed {
			claims++
		}
	}
	if claims != 1 {
		t.Fatalf("simultaneous pending retry claims = %d, want exactly one", claims)
	}
}

func TestDeleteAccountRemovesAllOwnerDataAndPreservesControlOwner(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	target := seedOwner(t, ctx, db, "delete_target", false)
	control := seedOwner(t, ctx, db, "delete_control", false)
	wantControl := countRows(t, ctx, db, control)

	store := &Store{DB: db}
	if _, err := store.Delete(ctx, target.subject); err != nil {
		t.Fatalf("delete: %v", err)
	}
	requireZero(t, "deleted owner", countRows(t, ctx, db, target))
	if got := countRows(t, ctx, db, control); got != wantControl {
		t.Fatalf("control owner changed: %+v, want %+v", got, wantControl)
	}
	if _, err := store.Export(ctx, target.subject); !errors.Is(err, ErrAccountDeleted) {
		t.Fatalf("export after deletion = %v, want ErrAccountDeleted", err)
	}
	if state, err := store.Status(ctx, target.subject); err != nil || state != StatusPending {
		t.Fatalf("status = %q, %v", state, err)
	}
}

// Erasing an event clears links that point at it. Those updates must not trip
// the deletion guard, or the account can never be deleted.
func TestDeleteErasesSupersededUpdates(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "superseded", false)

	var replaced string
	if err := db.QueryRowContext(ctx, `SELECT id FROM application_events WHERE user_id = $1 AND application_id = $2`, f.subject, f.appID).Scan(&replaced); err != nil {
		t.Fatalf("find seeded event: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO application_events (user_id, application_id, event_type, to_status, supersedes_event_id)
		VALUES ($1, $2, 'created', 'saved', $3)`, f.subject, f.appID, replaced); err != nil {
		t.Fatalf("seed superseding event: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO intake_proposals (user_id, evidence_id, kind, confidence, event_type, title, reason, supersedes_event_id)
		SELECT $1, id, 'match', 'high', 'reschedule', 'Moved', '', $2 FROM intake_evidence WHERE user_id = $1`, f.subject, replaced); err != nil {
		t.Fatalf("seed superseding proposal: %v", err)
	}

	if _, err := (&Store{DB: db}).Delete(ctx, f.subject); err != nil {
		t.Fatalf("delete: %v", err)
	}
	requireZero(t, "superseded updates", countRows(t, ctx, db, f))
}

func TestConcurrentOwnerWriteCannotOutliveDeletion(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := seedOwner(t, ctx, db, "race", false)
	store := &Store{DB: db}

	// A write that passed authentication before deletion began holds the
	// guard lock until it commits. Deletion must wait for it, then erase its
	// rows. A separate connection is required because pgx pools per *sql.DB.
	db.SetMaxOpenConns(4)
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	var racingID string
	if err := writer.QueryRowContext(ctx,
		`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Racing', 'Engineer', 'saved') RETURNING id`,
		f.subject).Scan(&racingID); err != nil {
		t.Fatalf("racing write: %v", err)
	}
	if _, err := writer.ExecContext(ctx,
		`INSERT INTO application_email_identities (user_id, email_address, label, verified_at) VALUES ($1, 'racing@example.test', 'Racing', now())`,
		f.subject); err != nil {
		t.Fatalf("racing email identity write: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := store.Delete(ctx, f.subject)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("deletion did not serialize against the in-flight write: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := writer.Commit(); err != nil {
		t.Fatalf("commit racing write: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("deletion after write commit: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("deletion did not complete after the racing write committed")
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM applications WHERE id = $1`, racingID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("racing row outlived deletion: %d, %v", remaining, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM application_email_identities WHERE user_id = $1`, f.subject).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("email identity outlived deletion: %d, %v", remaining, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM application_email_identity_sends WHERE user_id = $1`, f.subject).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("email send record outlived deletion: %d, %v", remaining, err)
	}

	// A write that starts after the tombstone is committed must be rejected.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'After', 'Engineer', 'saved')`, f.subject); err == nil {
		t.Fatal("write after deletion was accepted")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO application_email_identities (user_id, email_address, label, verified_at) VALUES ($1, 'after@example.test', 'After', now())`, f.subject); err == nil {
		t.Fatal("email identity write after deletion was accepted")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO application_email_identity_sends (user_id) VALUES ($1)`, f.subject); err == nil {
		t.Fatal("email identity send record after deletion was accepted")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO intake_request_events (user_id, event_type, bucket_hash) VALUES ($1, 'rate_limit', decode(repeat('ab', 32), 'hex'))`, f.subject); err == nil {
		t.Fatal("intake request event after deletion was accepted")
	}
}

func TestReconcileDeletionIsIdempotent(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	target := seedOwner(t, ctx, db, "reconcile", false)
	store := &Store{DB: db}
	if _, err := store.Delete(ctx, target.subject); err != nil {
		t.Fatalf("delete: %v", err)
	}

	journal, err := store.Journal(ctx)
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	found := false
	for _, entry := range journal {
		if entry.ClerkSubject == target.subject {
			found = true
		}
	}
	if !found {
		t.Fatal("journal is missing the tombstone")
	}
	raw, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "@example.test") {
		t.Fatal("journal contains email content")
	}
	var imported []JournalEntry
	if err := json.Unmarshal(raw, &imported); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportJournal(ctx, imported); err != nil {
		t.Fatalf("importing the journal twice must be idempotent: %v; entry = %+v", err, imported)
	}
	var tombstones int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM account_deletions WHERE clerk_subject = $1`, target.subject).Scan(&tombstones); err != nil || tombstones != 1 {
		t.Fatalf("tombstones after repeat import = %d, %v", tombstones, err)
	}

	// Simulate a restore of the pre-deletion backup: pg_restore bypasses the
	// write guard with session_replication_role = replica.
	if _, err := db.ExecContext(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	restored := seedOwner(t, ctx, db, "restored", false)
	// Rebind the restored rows to the tombstoned owner ids by inserting a few
	// rows directly under both owner variants.
	for _, owner := range []string{target.subject, target.supabaseID} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Resurrected', 'Engineer', 'saved')`, owner); err != nil {
			t.Fatalf("simulate restored row: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx, `SET session_replication_role = origin`); err != nil {
		t.Fatal(err)
	}
	_ = restored

	n, err := store.Reconcile(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if n == 0 {
		t.Fatal("reconcile processed no tombstones")
	}
	var leftover int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM applications WHERE user_id = ANY($1::text[])`, target.owners).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("restored rows survived reconcile: %d, %v", leftover, err)
	}
	if _, err := store.Reconcile(ctx); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM account_deletions WHERE clerk_subject = $1`, target.subject); err != nil {
		t.Fatal(err)
	}
}

func TestImportJournalPreservesTimestampsAndRejectsInvalidSupabaseIDs(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := &Store{DB: db}

	invalid := JournalEntry{
		ClerkSubject:   "clerk_bad_journal_" + time.Now().UTC().Format("20060102150405.000000000"),
		SupabaseUserID: "00000000-0000-0000-0000-000000000000'); DELETE FROM auth.users; --",
		State:          StatusPending,
		CreatedAt:      "2026-01-01T00:00:00Z",
		UpdatedAt:      "2026-01-01T00:00:00Z",
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(),
			`DELETE FROM account_deletions WHERE clerk_subject = $1`, invalid.ClerkSubject)
	})
	if _, err := store.ImportJournal(ctx, []JournalEntry{invalid}); err == nil {
		t.Fatal("journal with a non-UUID Supabase owner was accepted")
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM account_deletions WHERE clerk_subject = $1`, invalid.ClerkSubject).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("invalid journal created %d tombstones, err = %v", rows, err)
	}

	created := time.Date(2026, 2, 3, 4, 5, 6, 123456000, time.UTC)
	updated := created.Add(5 * time.Minute)
	completed := updated.Add(time.Minute)
	sourceSubject := "clerk_journal_source_" + time.Now().UTC().Format("20060102150405.000000000")
	if _, err := db.ExecContext(ctx, `
		INSERT INTO account_deletions (clerk_subject, state, created_at, updated_at, completed_at)
		VALUES ($1, 'completed', $2, $3, $4)`, sourceSubject, created, updated, completed); err != nil {
		t.Fatalf("seed source tombstone: %v", err)
	}
	providerHash := strings.Repeat("a", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO account_deletion_provider_hashes (provider_email_hash, clerk_subject) VALUES ($1, $2)`, providerHash, sourceSubject); err != nil {
		t.Fatalf("seed provider fingerprint: %v", err)
	}
	targetSubject := sourceSubject + "_restored"
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM account_deletions WHERE clerk_subject = ANY($1::text[])`, []string{sourceSubject, targetSubject})
	})

	entries, err := store.Journal(ctx)
	if err != nil {
		t.Fatalf("export source journal: %v", err)
	}
	var entry JournalEntry
	for _, candidate := range entries {
		if candidate.ClerkSubject == sourceSubject {
			entry = candidate
			break
		}
	}
	if entry.ClerkSubject == "" {
		t.Fatal("source tombstone is missing from journal")
	}
	if len(entry.ProviderEmailHashes) != 1 || entry.ProviderEmailHashes[0] != providerHash {
		t.Fatalf("journal provider fingerprints = %v, want %q", entry.ProviderEmailHashes, providerHash)
	}
	for value, want := range map[string]time.Time{entry.CreatedAt: created, entry.UpdatedAt: updated, entry.CompletedAt: completed} {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || !parsed.Equal(want) {
			t.Fatalf("journal timestamp %q parsed as %v, %v; want %v", value, parsed, err, want)
		}
	}
	entry.ClerkSubject = targetSubject
	if _, err := db.ExecContext(ctx, `DELETE FROM account_deletion_provider_hashes WHERE clerk_subject = $1`, sourceSubject); err != nil {
		t.Fatalf("prepare independent restore target: %v", err)
	}
	if _, err := store.ImportJournal(ctx, []JournalEntry{entry}); err != nil {
		t.Fatalf("import source timestamps: %v", err)
	}
	var gotCreated, gotUpdated, gotCompleted time.Time
	if err := db.QueryRowContext(ctx, `
		SELECT created_at, updated_at, completed_at FROM account_deletions WHERE clerk_subject = $1`, targetSubject).
		Scan(&gotCreated, &gotUpdated, &gotCompleted); err != nil {
		t.Fatalf("read imported timestamps: %v", err)
	}
	if !gotCreated.Equal(created) || !gotUpdated.Equal(updated) || !gotCompleted.Equal(completed) {
		t.Fatalf("imported timestamps = %v, %v, %v; want %v, %v, %v", gotCreated, gotUpdated, gotCompleted, created, updated, completed)
	}
	var importedHashes int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM account_deletion_provider_hashes WHERE clerk_subject = $1 AND provider_email_hash = $2`, targetSubject, providerHash).Scan(&importedHashes); err != nil || importedHashes != 1 {
		t.Fatalf("imported provider fingerprints = %d, %v; want 1", importedHashes, err)
	}
}

// Offline proof of durable retry: a failed Clerk deletion keeps the record
// pending and a later success completes it, regardless of email dispatch.
func TestPendingDeletionRetriesAfterClerkRecovery(t *testing.T) {
	ctx := context.Background()
	store := &fakePendingStore{
		items: []PendingDeletion{{ClerkSubject: "user_retry"}},
	}
	clerk := &fakeClerk{err: errors.New("clerk unavailable")}
	if n, err := RetryPending(ctx, store, clerk); err == nil || n != 0 {
		t.Fatalf("failed first retry must report outstanding work: %d, %v", n, err)
	}
	if store.completed != 0 {
		t.Fatal("failed Clerk deletion was marked complete")
	}
	clerk.err = nil
	if n, err := RetryPending(ctx, store, clerk); err != nil || n != 1 {
		t.Fatalf("second retry = %d, %v", n, err)
	}
	if store.completed != 1 || clerk.calls != 2 {
		t.Fatalf("completed = %d, clerk calls = %d", store.completed, clerk.calls)
	}
	if _, err := RetryPending(ctx, store, clerk); err != nil {
		t.Fatal(err)
	}
	if store.completed != 1 {
		t.Fatal("retry of a completed deletion changed state")
	}
}

func TestPendingDeletionRetryIsBounded(t *testing.T) {
	items := make([]PendingDeletion, PendingRetryBatchSize+3)
	for i := range items {
		items[i].ClerkSubject = fmt.Sprintf("user_retry_%d", i)
	}
	store := &fakePendingStore{items: items}
	clerk := &fakeClerk{err: errors.New("clerk unavailable")}
	if _, err := RetryPending(context.Background(), store, clerk); err == nil {
		t.Fatal("failed batch should report outstanding work")
	}
	if clerk.calls != PendingRetryBatchSize || store.attempted != PendingRetryBatchSize {
		t.Fatalf("retry calls = %d, recorded attempts = %d, want %d", clerk.calls, store.attempted, PendingRetryBatchSize)
	}
}

type fakePendingStore struct {
	mu        sync.Mutex
	items     []PendingDeletion
	completed int
	attempted int
}

func (f *fakePendingStore) Pending(_ context.Context, limit int) ([]PendingDeletion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit < len(f.items) {
		return append([]PendingDeletion(nil), f.items[:limit]...), nil
	}
	return append([]PendingDeletion(nil), f.items...), nil
}

func (f *fakePendingStore) MarkAttempt(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempted++
	return true, nil
}

func (f *fakePendingStore) Complete(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed++
	f.items = nil
	return nil
}

type fakeClerk struct {
	err   error
	calls int
}

func (f *fakeClerk) BanAndDelete(context.Context, string) error {
	f.calls++
	return f.err
}
