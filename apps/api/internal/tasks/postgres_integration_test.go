package tasks

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"hireloop/api/db/migrations"
	"hireloop/api/internal/applications"
	"hireloop/api/internal/reminders"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Opt-in SQL-backed tests: set HIRELOOP_TEST_DATABASE_URL to a database used
// only for testing. Every row is written under a fresh random owner and deleted
// in cleanup; no other owner's data is read, written or reset.

func integrationDatabaseURL(t *testing.T) string {
	t.Helper()
	return os.Getenv("HIRELOOP_TEST_DATABASE_URL")
}

func randomOwner(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("generate owner id: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func openIntegrationStore(t *testing.T) (PostgresStore, *sql.DB, string) {
	t.Helper()
	databaseURL := integrationDatabaseURL(t)
	if databaseURL == "" {
		t.Skip("set HIRELOOP_TEST_DATABASE_URL to run SQL-backed tests")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to database: %v", err)
	}
	if err := migrations.Apply(db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	owner := randomOwner(t)
	cleanupOwner(t, db, owner)
	return PostgresStore{DB: db, Jobs: &reminders.Store{DB: db}}, db, owner
}

// cleanupOwner registers removal of every row a random test owner can create,
// including reminder jobs, and a second owner used by isolation tests. It
// never touches another owner's data.
func cleanupOwner(t *testing.T, db *sql.DB, owner string) {
	t.Helper()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM application_email_identities WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup application email identities: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM reminder_jobs WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup reminder jobs for test owner: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM tasks WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup tasks for test owner: %v", err)
		}
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM applications WHERE user_id = $1`, owner); err != nil {
			t.Errorf("cleanup applications for test owner: %v", err)
		}
	})
}

func TestTodayTaskExposesVerifiedApplicationEmailMatch(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	appID := seedApplication(ctx, t, db, owner)
	if _, err := db.ExecContext(ctx, `UPDATE applications SET application_email = 'Work@Example.test' WHERE id = $1`, appID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO application_email_identities (user_id, email_address, label, verified_at) VALUES ($1, 'work@example.test', 'Work', now())`, owner); err != nil {
		t.Fatal(err)
	}
	taskID := seedTaskWithDate(ctx, t, db, owner, appID, "Follow up", "2026-12-02", time.Now().UTC())

	task, err := store.Get(ctx, owner, taskID)
	if err != nil || !task.ApplicationEmailVerified {
		t.Fatalf("task detail = %+v, %v; want matching identity", task, err)
	}
	page, err := store.List(ctx, owner, Filter{ShowAll: true, PageSize: 10})
	if err != nil || len(page.Items) != 1 || !page.Items[0].ApplicationEmailVerified {
		t.Fatalf("Today tasks = %+v, %v; want matching identity", page, err)
	}

	if _, err := db.ExecContext(ctx, `UPDATE applications SET application_email = 'other@example.test' WHERE id = $1`, appID); err != nil {
		t.Fatal(err)
	}
	task, err = store.Get(ctx, owner, taskID)
	if err != nil || task.ApplicationEmailVerified {
		t.Fatalf("task after application change = %+v, %v; want no match", task, err)
	}
}

func seedApplication(ctx context.Context, t *testing.T, db *sql.DB, owner string) string {
	t.Helper()
	var id string
	err := db.QueryRowContext(ctx,
		`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Acme', 'Engineer', 'saved') RETURNING id`,
		owner).Scan(&id)
	if err != nil {
		t.Fatalf("seed application: %v", err)
	}
	return id
}

// jobForTask reads the reminder job scheduled for a task, scoped to the
// owner. It returns sql.ErrNoRows when the task has no job.
func jobForTask(ctx context.Context, t *testing.T, store PostgresStore, db *sql.DB, owner, taskID string) (reminders.Job, error) {
	t.Helper()
	var jobID string
	if err := db.QueryRowContext(ctx,
		`SELECT id FROM reminder_jobs WHERE user_id = $1 AND task_id = $2 AND reminder_timing = '2h_before'`, owner, taskID).Scan(&jobID); err != nil {
		return reminders.Job{}, err
	}
	return store.Jobs.Get(ctx, owner, jobID)
}

// seedTaskWithDate inserts a date-only task with an explicit created_at so the
// keyset page order is deterministic without depending on clock resolution.
func seedTaskWithDate(ctx context.Context, t *testing.T, db *sql.DB, owner, applicationID, title, date string, createdAt time.Time) string {
	t.Helper()
	var id string
	err := db.QueryRowContext(ctx,
		`INSERT INTO tasks (user_id, application_id, title, due_precision, due_date, created_at)
		 VALUES ($1, $2, $3, 'date', $4, $5) RETURNING id`,
		owner, applicationID, title, date, createdAt).Scan(&id)
	if err != nil {
		t.Fatalf("seed task: %v", err)
	}
	return id
}

// TestPostgresApplicationFilterIsOwnerScopedAndCursorBound pins the detail
// surface's task query: it returns all of one application's tasks across pages,
// and rejects an unknown or cross-owner application before reading any task.
func TestPostgresApplicationFilterIsOwnerScopedAndCursorBound(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	otherOwner := randomOwner(t)
	cleanupOwner(t, db, otherOwner)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	appA := seedApplication(ctx, t, db, owner)
	var appB, foreignApp string
	if err := db.QueryRowContext(ctx,
		`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Globex', 'Designer', 'saved') RETURNING id`,
		owner).Scan(&appB); err != nil {
		t.Fatalf("seed second application: %v", err)
	}
	if err := db.QueryRowContext(ctx,
		`INSERT INTO applications (user_id, company, role, status) VALUES ($1, 'Initech', 'Analyst', 'saved') RETURNING id`,
		otherOwner).Scan(&foreignApp); err != nil {
		t.Fatalf("seed foreign application: %v", err)
	}

	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedTaskWithDate(ctx, t, db, owner, appA, "A one", "2026-12-01", base)
	seedTaskWithDate(ctx, t, db, owner, appA, "A two", "2026-12-02", base.Add(time.Minute))
	seedTaskWithDate(ctx, t, db, owner, appA, "A three", "2026-12-03", base.Add(2*time.Minute))
	seedTaskWithDate(ctx, t, db, owner, appB, "B one", "2026-12-04", base.Add(3*time.Minute))
	seedTaskWithDate(ctx, t, db, otherOwner, foreignApp, "Foreign", "2026-12-05", base.Add(4*time.Minute))

	filter := Filter{ApplicationID: appA, PageSize: 2}
	filter.Normalize()
	first, err := store.List(ctx, owner, filter)
	if err != nil || first.Total != 3 || len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first application page = %+v, err = %v", first, err)
	}
	for _, task := range first.Items {
		if task.ApplicationID != appA {
			t.Fatalf("task %q from another application leaked", task.ID)
		}
	}
	next, err := ParseQuery(url.Values{
		"application_id": {appA}, "page_size": {"2"}, "cursor": {first.NextCursor},
	})
	if err != nil {
		t.Fatalf("decode next cursor: %v", err)
	}
	second, err := store.List(ctx, owner, next)
	if err != nil || second.Total != 3 || len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("second application page = %+v, err = %v", second, err)
	}
	seen := map[string]bool{}
	for _, task := range append(append([]Task{}, first.Items...), second.Items...) {
		if seen[task.ID] {
			t.Fatalf("task %s repeated across pages", task.ID)
		}
		seen[task.ID] = true
	}

	other := Filter{ApplicationID: appB, PageSize: 25}
	other.Normalize()
	if got, err := store.List(ctx, owner, other); err != nil || got.Total != 1 || got.Items[0].Title != "B one" {
		t.Fatalf("second application = %+v, err = %v", got, err)
	}

	// The cursor is bound to the application that minted it.
	if _, err := ParseQuery(url.Values{"application_id": {appB}, "cursor": {first.NextCursor}}); err == nil {
		t.Fatal("cursor from another application accepted")
	}

	// Unknown and cross-owner applications produce the same not-found error.
	for name, applicationID := range map[string]string{
		"unknown":     "55555555-5555-4555-8555-555555555555",
		"cross owner": foreignApp,
	} {
		f := Filter{ApplicationID: applicationID, PageSize: 25}
		f.Normalize()
		if _, err := store.List(ctx, owner, f); !errors.Is(err, ErrApplicationNotFound) {
			t.Errorf("%s application: err = %v, want ErrApplicationNotFound", name, err)
		}
	}
}

func TestPostgresLegacyAmbiguousInstantCanBeUpdated(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)
	var id string
	err := db.QueryRowContext(ctx, `INSERT INTO tasks (user_id, application_id, title, status, due_precision, due_at, time_zone)
		VALUES ($1, $2, 'Legacy task', 'open', 'instant', '2026-11-01T05:30:00.123456Z', 'America/New_York') RETURNING id`, owner, appID).Scan(&id)
	if err != nil {
		t.Fatalf("seed legacy task: %v", err)
	}
	status := StatusDone
	updated, err := store.Patch(ctx, owner, id, PatchInput{Status: &status})
	if err != nil || updated.Status != StatusDone || updated.DueAt != "2026-11-01T05:30:00.123456Z" {
		t.Fatalf("status update: %+v, %v", updated, err)
	}
	title, precision, local, zone := "Updated", PrecisionInstant, "2026-11-01T01:30", "America/New_York"
	updated, err = store.Patch(ctx, owner, id, PatchInput{Title: &title, DuePrecision: &precision, DueLocal: &local, TimeZone: &zone})
	if err != nil || updated.Title != title || updated.DueAt != "2026-11-01T05:30:00.123456Z" {
		t.Fatalf("unchanged legacy deadline: %+v, %v", updated, err)
	}
	local = "2026-11-01T01:45"
	if _, err := store.Patch(ctx, owner, id, PatchInput{DueLocal: &local}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("new ambiguous deadline: got %v, want ErrInvalid", err)
	}
}

func TestPostgresTaskDeadlinePrecisionRoundTrip(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	dateTask, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Apply by date", DuePrecision: PrecisionDate, DueDate: "2026-11-12",
	})
	if err != nil {
		t.Fatalf("create date-only task: %v", err)
	}
	if dateTask.DuePrecision != PrecisionDate || dateTask.DueDate != "2026-11-12" ||
		dateTask.DueAt != "" || dateTask.DueLocal != "" || dateTask.TimeZone != "" {
		t.Fatalf("date-only task = %+v, want no time or zone", dateTask)
	}
	if dateTask.Status != StatusOpen || dateTask.ApplicationID != appID {
		t.Fatalf("new task should be open and linked: %+v", dateTask)
	}

	instantTask, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: "2026-11-12T18:00", TimeZone: "Asia/Kolkata",
	})
	if err != nil {
		t.Fatalf("create instant task: %v", err)
	}
	if instantTask.DuePrecision != PrecisionInstant || instantTask.DueAt != "2026-11-12T12:30:00Z" ||
		instantTask.DueLocal != "2026-11-12T18:00" || instantTask.TimeZone != "Asia/Kolkata" ||
		instantTask.DueDate != "" {
		t.Fatalf("instant task = %+v", instantTask)
	}

	// Completion and cancellation persist through a fresh read and leave the
	// open actions view.
	done, err := store.Patch(ctx, owner, instantTask.ID, PatchInput{Status: ptr(StatusDone)})
	if err != nil || done.Status != StatusDone {
		t.Fatalf("complete task: %+v, err = %v", done, err)
	}
	cancelled, err := store.Patch(ctx, owner, dateTask.ID, PatchInput{Status: ptr(StatusCancelled)})
	if err != nil || cancelled.Status != StatusCancelled {
		t.Fatalf("cancel task: %+v, err = %v", cancelled, err)
	}
	open, err := store.List(ctx, owner, Filter{})
	if err != nil || len(open.Items) != 0 || open.Total != 0 {
		t.Fatalf("open actions after completion = %+v, err = %v", open, err)
	}
	all, err := store.List(ctx, owner, Filter{ShowAll: true})
	if err != nil || len(all.Items) != 2 || all.Total != 2 {
		t.Fatalf("all tasks after completion = %+v, err = %v", all, err)
	}
	for _, task := range all.Items {
		if task.Status == StatusOpen {
			t.Fatalf("finished task still open after reload: %+v", task)
		}
		got, err := store.Get(ctx, owner, task.ID)
		if err != nil || got.Status != task.Status {
			t.Fatalf("reload %s = %+v, err = %v", task.ID, got, err)
		}
	}
}

func TestPostgresTaskDeadlineEditsSwitchPrecision(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	task, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: "2026-11-12T18:00", TimeZone: "Asia/Kolkata",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	// Instant -> date must not drag the old wall time or zone along.
	asDate, err := store.Patch(ctx, owner, task.ID, PatchInput{
		DuePrecision: ptr(PrecisionDate), DueDate: ptr("2026-12-01"),
	})
	if err != nil || asDate.DuePrecision != PrecisionDate || asDate.DueDate != "2026-12-01" ||
		asDate.DueAt != "" || asDate.DueLocal != "" || asDate.TimeZone != "" {
		t.Fatalf("switch to date = %+v, err = %v", asDate, err)
	}
	// Date -> no deadline clears every deadline column.
	none, err := store.Patch(ctx, owner, task.ID, PatchInput{DuePrecision: ptr(PrecisionNone)})
	if err != nil || none.DuePrecision != PrecisionNone || none.DueDate != "" || none.DueAt != "" {
		t.Fatalf("clear deadline = %+v, err = %v", none, err)
	}
	// Re-adding an instant works and keeps its original zone.
	again, err := store.Patch(ctx, owner, task.ID, PatchInput{
		DuePrecision: ptr(PrecisionInstant), DueLocal: ptr("2026-12-02T09:15"), TimeZone: ptr("America/New_York"),
	})
	if err != nil || again.DueAt != "2026-12-02T14:15:00Z" || again.DueLocal != "2026-12-02T09:15" ||
		again.TimeZone != "America/New_York" {
		t.Fatalf("switch back to instant = %+v, err = %v", again, err)
	}
}

func TestPostgresTasksAreOwnerScoped(t *testing.T) {
	store, db, ownerA := openIntegrationStore(t)
	ownerB := randomOwner(t)
	cleanupOwner(t, db, ownerB)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appA := seedApplication(ctx, t, db, ownerA)
	appB := seedApplication(ctx, t, db, ownerB)

	taskA, err := store.Create(ctx, ownerA, Input{ApplicationID: appA, Title: "A task"})
	if err != nil {
		t.Fatalf("create A task: %v", err)
	}
	// B cannot read, change, or attach a task to A's application or task.
	if got, err := store.Get(ctx, ownerB, taskA.ID); !errors.Is(err, ErrNotFound) || got.ID != "" {
		t.Fatalf("B get A task = %+v, err = %v", got, err)
	}
	if got, err := store.Patch(ctx, ownerB, taskA.ID, PatchInput{Status: ptr(StatusDone)}); !errors.Is(err, ErrNotFound) || got.ID != "" {
		t.Fatalf("B patch A task = %+v, err = %v", got, err)
	}
	if _, err := store.Create(ctx, ownerB, Input{ApplicationID: appA, Title: "B guessing A's app"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("B linking A's application: err = %v, want not found", err)
	}
	listB, err := store.List(ctx, ownerB, Filter{ShowAll: true})
	if err != nil || len(listB.Items) != 0 || listB.Total != 0 {
		t.Fatalf("B list = %+v, err = %v", listB, err)
	}
	// A's row is unchanged by every attempt above.
	got, err := store.Get(ctx, ownerA, taskA.ID)
	if err != nil || got.Status != StatusOpen || got.Title != "A task" {
		t.Fatalf("A task after B's attempts = %+v, err = %v", got, err)
	}
	// B can still use its own application.
	if _, err := store.Create(ctx, ownerB, Input{ApplicationID: appB, Title: "B task"}); err != nil {
		t.Fatalf("B create own task: %v", err)
	}
}

func TestPostgresTaskListOrdersSoonestDeadlineFirst(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	noDeadline, err := store.Create(ctx, owner, Input{ApplicationID: appID, Title: "No deadline"})
	if err != nil {
		t.Fatal(err)
	}
	late, err := store.Create(ctx, owner, Input{ApplicationID: appID, Title: "Late", DuePrecision: PrecisionDate, DueDate: "2026-12-20"})
	if err != nil {
		t.Fatal(err)
	}
	soon, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Soon", DuePrecision: PrecisionInstant,
		DueLocal: "2026-11-12T09:00", TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx, owner, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{soon.ID, late.ID, noDeadline.ID}
	if len(list.Items) != len(want) {
		t.Fatalf("list length = %d, want %d", len(list.Items), len(want))
	}
	for i := range want {
		if list.Items[i].ID != want[i] {
			t.Fatalf("order[%d] = %s (%s), want %s", i, list.Items[i].ID, list.Items[i].Title, want[i])
		}
	}
}

// walkPages follows next_cursor to the end, refusing to loop forever if a
// broken cursor ever repeated a position.
func walkPages(t *testing.T, store PostgresStore, ctx context.Context, owner string, filter Filter) ([]Task, ListResult) {
	t.Helper()
	seen := map[string]bool{}
	all := []Task{}
	last := ListResult{}
	var err error
	for page := 0; page < 100; page++ {
		last, err = store.List(ctx, owner, filter)
		if err != nil {
			t.Fatalf("list page %d: %v", page, err)
		}
		if len(last.Items) > last.PageSize {
			t.Fatalf("page %d returned %d rows, more than page_size %d", page, len(last.Items), last.PageSize)
		}
		for _, task := range last.Items {
			if seen[task.ID] {
				t.Fatalf("page %d repeated task %s", page, task.ID)
			}
			seen[task.ID] = true
			all = append(all, task)
		}
		if last.NextCursor == "" {
			return all, last
		}
		cursor, err := filter.decodeCursor(last.NextCursor)
		if err != nil {
			t.Fatalf("decode cursor: %v", err)
		}
		filter.After = &cursor
	}
	t.Fatal("pagination did not terminate")
	return nil, ListResult{}
}

func TestPostgresTaskListIsBoundedAndContinues(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	want := []string{}
	for i := 0; i < 5; i++ {
		task, err := store.Create(ctx, owner, Input{
			ApplicationID: appID, Title: fmt.Sprintf("Task %d", i),
			DuePrecision: PrecisionDate, DueDate: fmt.Sprintf("2026-12-%02d", i+1),
		})
		if err != nil {
			t.Fatalf("create task %d: %v", i, err)
		}
		want = append(want, task.ID)
	}
	filter := Filter{PageSize: 2}
	items, last := walkPages(t, store, ctx, owner, filter)
	if last.Total != 5 || len(items) != 5 {
		t.Fatalf("walked %d of %d tasks", len(items), last.Total)
	}
	for i := range want {
		if items[i].ID != want[i] {
			t.Fatalf("walked order[%d] = %s, want %s", i, items[i].ID, want[i])
		}
	}
	// A cursor past the last row is an empty page with no continuation.
	filter.After = &Cursor{Day: "2026-12-05", At: noInstantAt,
		CreatedAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), ID: "00000000-0000-4000-8000-000000000000"}
	past, err := store.List(ctx, owner, filter)
	if err != nil || len(past.Items) != 0 || past.NextCursor != "" || past.Total != 5 {
		t.Fatalf("past-last page = %+v, err = %v", past, err)
	}
}

func TestPostgresTaskListTiesAreDeterministicAcrossPages(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// Identical deadline day and created_at leave id as the only tie-break.
	// Inserting under the random test owner never touches another account.
	fixed := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	want := []string{}
	for i := 0; i < 5; i++ {
		var id string
		err := db.QueryRowContext(ctx, `INSERT INTO tasks
			(user_id, application_id, title, due_precision, due_date, created_at)
			VALUES ($1, $2, $3, 'date', '2026-12-01', $4) RETURNING id`,
			owner, appID, fmt.Sprintf("Tie %d", i), fixed).Scan(&id)
		if err != nil {
			t.Fatalf("seed tied task: %v", err)
		}
		want = append(want, id)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(want)))
	items, last := walkPages(t, store, ctx, owner, Filter{PageSize: 2})
	if last.Total != 5 || len(items) != 5 {
		t.Fatalf("walked %d of %d tied tasks", len(items), last.Total)
	}
	for i := range want {
		if items[i].ID != want[i] {
			t.Fatalf("tie order[%d] = %s, want %s", i, items[i].ID, want[i])
		}
	}
}

func TestPostgresTaskListOwnerIsolationAcrossPages(t *testing.T) {
	store, db, ownerA := openIntegrationStore(t)
	ownerB := randomOwner(t)
	cleanupOwner(t, db, ownerB)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appA := seedApplication(ctx, t, db, ownerA)
	appB := seedApplication(ctx, t, db, ownerB)

	var bID string
	if err := db.QueryRowContext(ctx, `INSERT INTO tasks
		(user_id, application_id, title, due_precision, due_date)
		VALUES ($1, $2, 'B secret', 'date', '2026-01-01') RETURNING id`, ownerB, appB).Scan(&bID); err != nil {
		t.Fatalf("seed B task: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := store.Create(ctx, ownerA, Input{
			ApplicationID: appA, Title: fmt.Sprintf("A %d", i),
			DuePrecision: PrecisionDate, DueDate: fmt.Sprintf("2026-12-%02d", i+1),
		}); err != nil {
			t.Fatalf("seed A task: %v", err)
		}
	}
	items, last := walkPages(t, store, ctx, ownerA, Filter{PageSize: 2})
	if len(items) != 5 || last.Total != 5 {
		t.Fatalf("A walked %d of %d", len(items), last.Total)
	}
	for _, task := range items {
		if task.ID == bID {
			t.Fatal("A's pages leaked B's task")
		}
	}
	onlyB, err := store.List(ctx, ownerB, Filter{ShowAll: true, PageSize: 2})
	if err != nil || len(onlyB.Items) != 1 || onlyB.Total != 1 || onlyB.NextCursor != "" {
		t.Fatalf("B list = %+v, err = %v", onlyB, err)
	}
	if onlyB.Items[0].ID != bID {
		t.Fatal("B's list did not return B's own task")
	}
}

func TestPostgresTaskCreateRejectsAmbiguousLocalTimes(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	for _, tc := range []struct{ name, local, zone string }{
		{"one-hour overlap", "2026-11-01T01:30", "America/New_York"},
		{"half-hour overlap", "2026-04-05T01:45", "Australia/Lord_Howe"},
		{"one-hour gap", "2026-03-08T02:30", "America/New_York"},
		{"half-hour gap", "2026-10-04T02:15", "Australia/Lord_Howe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.Create(ctx, owner, Input{
				ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
				DueLocal: tc.local, TimeZone: tc.zone,
			})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("%s %s: err = %v, want ErrInvalid", tc.local, tc.zone, err)
			}
		})
	}
	// A valid unambiguous instant in a non-hour-shift zone still round-trips.
	valid, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: "2026-11-12T18:00", TimeZone: "Asia/Kolkata",
	})
	if err != nil || valid.DueAt != "2026-11-12T12:30:00Z" || valid.DueLocal != "2026-11-12T18:00" {
		t.Fatalf("valid instant = %+v, err = %v", valid, err)
	}
}

func TestPostgresTaskShapeConstraintRejectsDateWithZone(t *testing.T) {
	_, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// The API rejects this, but the database constraint is the backstop for
	// any write that bypasses it: a date-only deadline cannot carry a zone.
	_, err := db.ExecContext(ctx,
		`INSERT INTO tasks (user_id, application_id, title, due_precision, due_date, time_zone)
		 VALUES ($1, $2, 'Bad shape', 'date', '2026-11-12', 'Asia/Kolkata')`, owner, appID)
	if err == nil {
		t.Fatal("database accepted a date-only deadline with a timezone")
	}
}

func TestPostgresTaskCategoryRoundTripAndConstraint(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	created, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Review offer", Category: CategoryReviewNeeded,
	})
	if err != nil || created.Category != CategoryReviewNeeded {
		t.Fatalf("create with category = %+v, %v", created, err)
	}
	got, err := store.Get(ctx, owner, created.ID)
	if err != nil || got.Category != CategoryReviewNeeded {
		t.Fatalf("read category = %+v, %v", got, err)
	}
	patched, err := store.Patch(ctx, owner, created.ID, PatchInput{Category: ptr(CategoryWaitingOnEmployer)})
	if err != nil || patched.Category != CategoryWaitingOnEmployer {
		t.Fatalf("patch category = %+v, %v", patched, err)
	}
	cleared, err := store.Patch(ctx, owner, created.ID, PatchInput{Category: ptr(CategoryNone)})
	if err != nil || cleared.Category != CategoryNone {
		t.Fatalf("clear category = %+v, %v", cleared, err)
	}
	// The database constraint is the backstop for writes that bypass the API.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO tasks (user_id, application_id, title, category) VALUES ($1, $2, 'Bad category', 'urgent')`,
		owner, appID); err == nil {
		t.Fatal("database accepted an unknown task category")
	}
}

// A category must stay discoverable when its rows span several bounded pages.
// This test is opt-in with HIRELOOP_TEST_DATABASE_URL so no external database
// is contacted by the default suite.
func TestPostgresTaskGroupsPageAcrossTheWholeView(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// Four review tasks force a second page at page_size=2; without a server-
	// backed group filter, the later ones would be unreachable from page one.
	wantReview := []string{}
	for i := 0; i < 4; i++ {
		created, err := store.Create(ctx, owner, Input{
			ApplicationID: appID, Title: fmt.Sprintf("Review %d", i), Category: CategoryReviewNeeded,
		})
		if err != nil {
			t.Fatalf("create review task: %v", err)
		}
		wantReview = append(wantReview, created.ID)
	}
	// Dates are relative to the test clock so the derived seven-day window
	// cannot make this test flaky when it is run on another day.
	soon := time.Now().UTC().AddDate(0, 0, 2).Format("2006-01-02")
	far := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	// Overlap: a hard deadline keeps its explicit category but belongs to
	// Must-do, so the two groups must not double-count it.
	hard, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Hard with review", Category: CategoryReviewNeeded,
		DuePrecision: PrecisionInstant, DueLocal: soon + "T09:00", TimeZone: "UTC",
	})
	if err != nil {
		t.Fatalf("create hard task: %v", err)
	}
	if _, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Waiting", Category: CategoryWaitingOnEmployer,
	}); err != nil {
		t.Fatalf("create waiting task: %v", err)
	}
	// Preexisting data: a legacy row has a NULL category and still groups by
	// its date; a far-future date belongs to Other, not Upcoming.
	legacySoon, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Legacy soon", DuePrecision: PrecisionDate, DueDate: soon,
	})
	if err != nil {
		t.Fatalf("create legacy task: %v", err)
	}
	legacyFar, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Legacy far", DuePrecision: PrecisionDate, DueDate: far,
	})
	if err != nil {
		t.Fatalf("create far task: %v", err)
	}

	first, err := store.List(ctx, owner, Filter{Group: GroupReviewNeeded, PageSize: 2})
	if err != nil {
		t.Fatalf("first review page: %v", err)
	}
	if first.Total != 4 || len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first review page = %+v", first)
	}
	if _, err := ParseQuery(url.Values{QueryGroup: {GroupReviewNeeded}, QueryCursor: {first.NextCursor}}); err != nil {
		t.Fatalf("review cursor rejected on its own group: %v", err)
	}
	if _, err := ParseQuery(url.Values{QueryGroup: {GroupWaitingOnEmployer}, QueryCursor: {first.NextCursor}}); err == nil {
		t.Fatal("a review cursor was accepted for the waiting group")
	}

	items, last := walkPages(t, store, ctx, owner, Filter{Group: GroupReviewNeeded, PageSize: 2})
	if len(items) != len(wantReview) || last.NextCursor != "" {
		t.Fatalf("review pages returned %d items, last = %+v", len(items), last)
	}
	got := map[string]bool{}
	for _, task := range items {
		got[task.ID] = true
		if task.TodayGroup != GroupReviewNeeded {
			t.Fatalf("server group = %q, want review_needed", task.TodayGroup)
		}
		if task.Category != CategoryReviewNeeded {
			t.Fatalf("group leaked a task with category %q: %+v", task.Category, task)
		}
	}
	for _, id := range wantReview {
		if !got[id] {
			t.Fatalf("review task %s was unreachable across pages", id)
		}
	}

	mustDo, err := store.List(ctx, owner, Filter{Group: GroupMustDo, PageSize: 25})
	if err != nil {
		t.Fatalf("must-do page: %v", err)
	}
	if mustDo.Total != 1 || len(mustDo.Items) != 1 || mustDo.Items[0].ID != hard.ID ||
		mustDo.Items[0].Category != CategoryReviewNeeded {
		t.Fatalf("hard deadline with category = %+v", mustDo.Items)
	}
	upcoming, err := store.List(ctx, owner, Filter{Group: GroupUpcoming, PageSize: 25})
	if err != nil {
		t.Fatalf("upcoming page: %v", err)
	}
	if upcoming.Total != 1 || len(upcoming.Items) != 1 || upcoming.Items[0].ID != legacySoon.ID {
		t.Fatalf("legacy date grouping = %+v", upcoming.Items)
	}
	other, err := store.List(ctx, owner, Filter{Group: GroupOther, PageSize: 25})
	if err != nil {
		t.Fatalf("other page: %v", err)
	}
	if other.Total != 1 || len(other.Items) != 1 || other.Items[0].ID != legacyFar.ID {
		t.Fatalf("far date grouping = %+v", other.Items)
	}
	for group, want := range map[string]int{
		GroupMustDo: 1, GroupReviewNeeded: 4, GroupUpcoming: 1, GroupWaitingOnEmployer: 1, GroupOther: 1,
	} {
		if other.GroupCounts[group] != want {
			t.Fatalf("group counts %s = %d, want %d (%+v)", group, other.GroupCounts[group], want, other.GroupCounts)
		}
	}

	// Owner scoping still holds for a grouped read: another owner's category is
	// neither counted nor returned.
	otherOwner := randomOwner(t)
	cleanupOwner(t, db, otherOwner)
	otherApp := seedApplication(ctx, t, db, otherOwner)
	if _, err := store.Create(ctx, otherOwner, Input{
		ApplicationID: otherApp, Title: "Other owner review", Category: CategoryReviewNeeded,
	}); err != nil {
		t.Fatalf("create other owner task: %v", err)
	}
	scoped, err := store.List(ctx, owner, Filter{Group: GroupReviewNeeded, PageSize: 25})
	if err != nil || scoped.Total != 4 || len(scoped.Items) != 4 {
		t.Fatalf("grouped list crossed owners: %+v, %v", scoped, err)
	}
}

func TestPostgresTaskIcsExportRoundTrip(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	dateTask, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Apply by date", DuePrecision: PrecisionDate, DueDate: "2026-11-12",
	})
	if err != nil {
		t.Fatalf("create date-only task: %v", err)
	}
	dateExport, err := ExportIcs(dateTask)
	if err != nil {
		t.Fatalf("ExportIcs date task: %v", err)
	}
	if !strings.Contains(dateExport, "DUE;VALUE=DATE:20261112") || strings.Contains(dateExport, "TZID") {
		t.Fatalf("date export = %q, want DUE;VALUE=DATE:20261112 with no zone", dateExport)
	}

	instantTask, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: "2026-11-12T18:00", TimeZone: "Asia/Kolkata",
	})
	if err != nil {
		t.Fatalf("create instant task: %v", err)
	}
	got, err := store.Get(ctx, owner, instantTask.ID)
	if err != nil {
		t.Fatalf("get instant task: %v", err)
	}
	export, err := ExportIcs(got)
	if err != nil {
		t.Fatalf("ExportIcs stored instant task: %v", err)
	}
	if !strings.Contains(export, "DUE:20261112T123000Z") {
		t.Fatalf("export = %q, want the stored instant in UTC", export)
	}
	if !strings.Contains(export, "SUMMARY:Interview") {
		t.Fatalf("export = %q", export)
	}

	// Another owner cannot read the task, so its export is not reachable.
	other := randomOwner(t)
	cleanupOwner(t, db, other)
	if _, err := store.Get(ctx, other, instantTask.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner get = %v, want ErrNotFound", err)
	}
}

func TestPostgresTaskCreateSchedulesInstantReminderJob(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// Use a future deadline (48h from now) so both advance reminders are scheduled.
	futureDeadline := time.Now().Add(48 * time.Hour)
	futureLocal := futureDeadline.UTC().Format("2006-01-02T15:04")

	instant, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: futureLocal, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatalf("create instant task: %v", err)
	}
	job, err := jobForTask(ctx, t, store, db, owner, instant.ID)
	if err != nil {
		t.Fatalf("job for instant task: %v", err)
	}
	if job.DeliveryState != reminders.StateScheduled || job.TaskID != instant.ID || job.UserID != owner {
		t.Fatalf("job = %+v", job)
	}
	// The job's TrueDeadline should match the task's DueAt (the true deadline).
	// The job's DueAt is the reminder time (2h or 24h before), not the true deadline.
	want, err := time.Parse(time.RFC3339Nano, instant.DueAt)
	if err != nil {
		t.Fatal(err)
	}
	if !job.TrueDeadline.Equal(want) {
		t.Fatalf("job true_deadline = %v, want %v", job.TrueDeadline, want)
	}
	// The job's DueAt should be either 2h or 24h before the true deadline.
	if !job.DueAt.Before(want) {
		t.Fatalf("job due_at = %v, want before true deadline %v", job.DueAt, want)
	}

	// Date-only and none deadlines never get a reminder job: a time or alarm
	// is never invented for a day-only deadline.
	futureDate := time.Now().Add(48 * time.Hour).Format("2006-01-02")
	dateTask, err := store.Create(ctx, owner, Input{ApplicationID: appID, Title: "Apply by date", DuePrecision: PrecisionDate, DueDate: futureDate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobForTask(ctx, t, store, db, owner, dateTask.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("date-only task got a job: %v", err)
	}
	none, err := store.Create(ctx, owner, Input{ApplicationID: appID, Title: "Reply to recruiter"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobForTask(ctx, t, store, db, owner, none.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no-deadline task got a job: %v", err)
	}
}

func TestPostgresTaskPatchSuppressesJobsOnCompletionAndCancellation(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// Use future deadlines so reminder jobs are scheduled.
	futureDeadline1 := time.Now().Add(48 * time.Hour)
	futureLocal1 := futureDeadline1.UTC().Format("2006-01-02T15:04")
	futureDeadline2 := time.Now().Add(72 * time.Hour)
	futureLocal2 := futureDeadline2.UTC().Format("2006-01-02T15:04")

	done, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: futureLocal1, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Submit form", DuePrecision: PrecisionInstant,
		DueLocal: futureLocal2, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Patch(ctx, owner, done.ID, PatchInput{Status: ptr(StatusDone)}); err != nil {
		t.Fatal(err)
	}
	job, err := jobForTask(ctx, t, store, db, owner, done.ID)
	if err != nil || job.DeliveryState != reminders.StateSuppressed || job.SuppressReason != reminders.SuppressCompleted {
		t.Fatalf("completed job = %+v, %v", job, err)
	}
	if _, err := store.Patch(ctx, owner, cancelled.ID, PatchInput{Status: ptr(StatusCancelled)}); err != nil {
		t.Fatal(err)
	}
	job, err = jobForTask(ctx, t, store, db, owner, cancelled.ID)
	if err != nil || job.DeliveryState != reminders.StateSuppressed || job.SuppressReason != reminders.SuppressCancelled {
		t.Fatalf("cancelled job = %+v, %v", job, err)
	}
}

func TestPostgresTaskPatchReschedulesAndClearsJobs(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appID := seedApplication(ctx, t, db, owner)

	// Use a future deadline so reminder jobs are scheduled.
	futureDeadline := time.Now().Add(48 * time.Hour)
	futureLocal := futureDeadline.UTC().Format("2006-01-02T15:04")

	task, err := store.Create(ctx, owner, Input{
		ApplicationID: appID, Title: "Interview", DuePrecision: PrecisionInstant,
		DueLocal: futureLocal, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	jobBefore, err := jobForTask(ctx, t, store, db, owner, task.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Moving the deadline keeps the same job identity and reactivates it with
	// the new instant.
	newDeadline := time.Now().Add(72 * time.Hour)
	newLocal := newDeadline.UTC().Format("2006-01-02T15:04")
	moved, err := store.Patch(ctx, owner, task.ID, PatchInput{DueLocal: ptr(newLocal), TimeZone: ptr("UTC")})
	if err != nil {
		t.Fatal(err)
	}
	jobAfter, err := jobForTask(ctx, t, store, db, owner, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if jobAfter.ID != jobBefore.ID {
		t.Fatalf("job identity changed: %s -> %s", jobBefore.ID, jobAfter.ID)
	}
	if jobAfter.DeliveryState != reminders.StateScheduled {
		t.Fatalf("rescheduled job state = %s, want scheduled", jobAfter.DeliveryState)
	}
	want, err := time.Parse(time.RFC3339Nano, moved.DueAt)
	if err != nil {
		t.Fatal(err)
	}
	if !jobAfter.TrueDeadline.Equal(want) {
		t.Fatalf("rescheduled job true_deadline = %v, want %v", jobAfter.TrueDeadline, want)
	}
	// The job's DueAt should be either 2h or 24h before the true deadline.
	if !jobAfter.DueAt.Before(want) {
		t.Fatalf("rescheduled job due_at = %v, want before true deadline %v", jobAfter.DueAt, want)
	}

	// A title-only patch leaves the scheduled job alone.
	if _, err := store.Patch(ctx, owner, task.ID, PatchInput{Title: ptr("Interview round two")}); err != nil {
		t.Fatal(err)
	}
	job2, err := jobForTask(ctx, t, store, db, owner, task.ID)
	if err != nil || job2.DeliveryState != reminders.StateScheduled || !job2.DueAt.Equal(jobAfter.DueAt) {
		t.Fatalf("job after title patch = %+v, %v", job2, err)
	}

	// Clearing the deadline suppresses the job.
	if _, err := store.Patch(ctx, owner, task.ID, PatchInput{DuePrecision: ptr(PrecisionNone)}); err != nil {
		t.Fatal(err)
	}
	job3, err := jobForTask(ctx, t, store, db, owner, task.ID)
	if err != nil || job3.DeliveryState != reminders.StateSuppressed || job3.SuppressReason != reminders.SuppressRescheduled {
		t.Fatalf("cleared-deadline job = %+v, %v", job3, err)
	}
}

func TestPostgresTaskPatchJobsAreOwnerScoped(t *testing.T) {
	store, db, ownerA := openIntegrationStore(t)
	ownerB := randomOwner(t)
	cleanupOwner(t, db, ownerB)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	appA := seedApplication(ctx, t, db, ownerA)

	// Use a future deadline so reminder jobs are scheduled.
	futureDeadline := time.Now().Add(48 * time.Hour)
	futureLocal := futureDeadline.UTC().Format("2006-01-02T15:04")

	taskA, err := store.Create(ctx, ownerA, Input{
		ApplicationID: appA, Title: "A interview", DuePrecision: PrecisionInstant,
		DueLocal: futureLocal, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	jobA, err := jobForTask(ctx, t, store, db, ownerA, taskA.ID)
	if err != nil {
		t.Fatal(err)
	}
	// B cannot complete or reschedule A's task: A's job is unchanged.
	if _, err := store.Patch(ctx, ownerB, taskA.ID, PatchInput{Status: ptr(StatusDone)}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("B patching A's task = %v, want ErrNotFound", err)
	}
	jobAfter, err := jobForTask(ctx, t, store, db, ownerA, taskA.ID)
	if err != nil || jobAfter.DeliveryState != reminders.StateScheduled || jobAfter.ID != jobA.ID {
		t.Fatalf("A's job after B's attempts = %+v, %v", jobAfter, err)
	}
}

// An approval or account deletion takes the owner lock and then the row. Patch
// must use the same order, or the two deadlock.
func TestTaskPatchTakesTheOwnerLockBeforeTheRow(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := seedOpenTask(t, ctx, store, db, owner)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applications.LockOwner(ctx, tx, owner); err != nil {
		t.Fatal(err)
	}
	patched := make(chan error, 1)
	go func() {
		done := StatusDone
		_, err := store.Patch(ctx, owner, id, PatchInput{Status: &done})
		patched <- err
	}()
	// Wait until the patch is blocked on the owner lock.
	for waiting := 0; waiting == 0; time.Sleep(20 * time.Millisecond) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE NOWAIT`, id); err != nil {
		t.Fatalf("the waiting patch already holds the row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-patched; err != nil {
		t.Fatal(err)
	}
}

func seedOpenTask(t *testing.T, ctx context.Context, store PostgresStore, db *sql.DB, owner string) string {
	t.Helper()
	var applicationID string
	if err := db.QueryRowContext(ctx, `INSERT INTO applications (user_id, company, role, status)
		VALUES ($1, 'Acme', 'Engineer', 'applied') RETURNING id::text`, owner).Scan(&applicationID); err != nil {
		t.Fatal(err)
	}
	task, err := store.Create(ctx, owner, Input{ApplicationID: applicationID, Title: "Interview",
		DuePrecision: PrecisionInstant, DueLocal: "2126-12-01T10:00", TimeZone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// Finishing a task suppresses its reminders; reopening it with the same
// deadline must bring them back, and an ordinary edit must not reset them.
func TestReopeningATaskSchedulesItsRemindersAgain(t *testing.T) {
	store, db, owner := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := seedOpenTask(t, ctx, store, db, owner)
	jobs := func() (scheduled, version int) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE delivery_state = 'scheduled'), max(delivery_version)
			FROM reminder_jobs WHERE user_id = $1 AND task_id = $2`, owner, id).Scan(&scheduled, &version); err != nil {
			t.Fatal(err)
		}
		return scheduled, version
	}
	for _, closed := range []string{StatusDone, StatusCancelled} {
		if _, err := store.Patch(ctx, owner, id, PatchInput{Status: &closed}); err != nil {
			t.Fatal(err)
		}
		if n, _ := jobs(); n != 0 {
			t.Fatalf("%s task still has %d reminders", closed, n)
		}
		open := StatusOpen
		if _, err := store.Patch(ctx, owner, id, PatchInput{Status: &open}); err != nil {
			t.Fatal(err)
		}
		if n, _ := jobs(); n != 2 {
			t.Fatalf("reopened from %s: %d reminders, want 2", closed, n)
		}
	}
	_, before := jobs()
	title := "Interview with the team"
	if _, err := store.Patch(ctx, owner, id, PatchInput{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if n, after := jobs(); n != 2 || after != before {
		t.Fatalf("a title edit reset the reminders: %d jobs, version %d -> %d", n, before, after)
	}
}
