package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var ownT0 = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)

// A task is kept as sent, listed oldest first, updated while open, and
// never opened again once done.
func TestOwnTasksRoundTrip(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	put := func(task OwnTask, opts OwnTaskPut, at time.Time) string {
		t.Helper()
		did, err := db.PutOwnTask(ctx, task, opts, at)
		if err != nil {
			t.Fatalf("put %s: %v", task.Ref, err)
		}
		return did
	}
	a := OwnTask{Repo: "Acme/App", Ref: "LIN-482", Title: "Add the export", URL: "https://linear.app/x/LIN-482",
		Paths: []string{"api/export.go", "web/**"}, DoneWhen: "CSV downloads", Priority: 2, Order: ownT0.Add(-time.Hour), By: "octo"}
	if did := put(a, OwnTaskPut{}, ownT0); did != OwnTaskAdded {
		t.Fatalf("first put: %s", did)
	}
	if did := put(OwnTask{Repo: "acme/app", Ref: "mp-7f3c1a", Title: "Older", Order: ownT0.Add(-2 * time.Hour), By: "api"}, OwnTaskPut{New: true}, ownT0); did != OwnTaskAdded {
		t.Fatalf("second put: %s", did)
	}
	list, err := db.OpenOwnTasks(ctx, "ACME/app", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Ref != "mp-7f3c1a" || list[0].Paths == nil || len(list[0].Paths) != 0 {
		t.Fatalf("list = %+v", list)
	}
	got := list[1]
	want := a
	want.Repo, want.State, want.Changed = "acme/app", OwnTaskOpen, ownT0
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if other, _ := db.OpenOwnTasks(ctx, "acme/other", 10); len(other) != 0 {
		t.Fatalf("other repository: %+v", other)
	}

	// A ref Mergepace made must be new.
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "LIN-482", Title: "x", Order: ownT0}, OwnTaskPut{New: true}, ownT0); !errors.Is(err, ErrOwnTaskTaken) {
		t.Fatalf("new over a kept ref: %v", err)
	}

	// Sent again while open: updated; its order kept when none was sent.
	b := a
	b.Repo, b.Title, b.Paths, b.Priority, b.Order, b.By = "acme/APP", "Add the CSV export", []string{"api/**"}, 3, ownT0, "octo2"
	if did := put(b, OwnTaskPut{KeepOrder: true}, ownT0.Add(time.Minute)); did != OwnTaskUpdated {
		t.Fatalf("resend open: %s", did)
	}
	got, ok, err := db.OwnTaskFor(ctx, "acme/app", "LIN-482")
	if err != nil || !ok || got.Title != "Add the CSV export" || got.Priority != 3 || !got.Order.Equal(a.Order) || got.By != "octo2" || !reflect.DeepEqual(got.Paths, []string{"api/**"}) {
		t.Fatalf("after update: %+v %v %v", got, ok, err)
	}
	b.Order = ownT0.Add(-3 * time.Hour)
	put(b, OwnTaskPut{}, ownT0.Add(time.Minute))
	if got, _, _ := db.OwnTaskFor(ctx, "acme/app", "LIN-482"); !got.Order.Equal(b.Order) {
		t.Fatalf("order sent: %v", got.Order)
	}

	// Refs are their own case.
	if _, ok, _ := db.OwnTaskFor(ctx, "acme/app", "lin-482"); ok {
		t.Fatal("ref read in another case")
	}

	// Done: once; then sent again it is ignored, and it can't be removed.
	done, changed, err := db.DoneOwnTask(ctx, "Acme/App", "LIN-482", "mergepace", ownT0.Add(2*time.Minute))
	if err != nil || !changed || done.State != OwnTaskDone || !done.DoneAt.Equal(ownT0.Add(2*time.Minute)) || done.Title != "Add the CSV export" {
		t.Fatalf("done: %+v %v %v", done, changed, err)
	}
	if _, changed, err := db.DoneOwnTask(ctx, "acme/app", "LIN-482", "mergepace", ownT0.Add(3*time.Minute)); changed || err != nil {
		t.Fatalf("done twice: %v %v", changed, err)
	}
	if _, changed, err := db.DoneOwnTask(ctx, "acme/app", "NOPE-1", "mergepace", ownT0); changed || err != nil {
		t.Fatalf("done of none: %v %v", changed, err)
	}
	if did := put(b, OwnTaskPut{}, ownT0.Add(4*time.Minute)); did != OwnTaskIgnored {
		t.Fatalf("resend done: %s", did)
	}
	if got, _, _ := db.OwnTaskFor(ctx, "acme/app", "LIN-482"); got.State != OwnTaskDone {
		t.Fatalf("done task revived: %+v", got)
	}
	if _, err := db.RemoveOwnTask(ctx, "acme/app", "LIN-482", ownT0.Add(5*time.Minute)); !errors.Is(err, ErrOwnTaskIsDone) {
		t.Fatalf("remove done: %v", err)
	}

	// Removed: gone; removing again is not found.
	gone, err := db.RemoveOwnTask(ctx, "ACME/app", "mp-7f3c1a", ownT0.Add(5*time.Minute))
	if err != nil || gone.Title != "Older" {
		t.Fatalf("remove: %+v %v", gone, err)
	}
	if _, err := db.RemoveOwnTask(ctx, "acme/app", "mp-7f3c1a", ownT0.Add(5*time.Minute)); !errors.Is(err, ErrOwnTaskNotFound) {
		t.Fatalf("remove again: %v", err)
	}
	if list, _ := db.OpenOwnTasks(ctx, "acme/app", 10); len(list) != 0 {
		t.Fatalf("open after done and remove: %+v", list)
	}
}

// The open tasks per repository stop at MaxOpen, 1,000 by default: just
// under adds, just over is refused; done tasks don't count.
func TestOwnTasksOpenLimit(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO own_tasks (repo, ref, title, order_at, changed_at)
		SELECT 'acme/app', 'T-' || i, 'x', $1, $1 FROM generate_series(1, $2::int - 1) AS i`, ownT0, OwnTasksOpenMax); err != nil {
		t.Fatal(err)
	}
	task := func(ref string) OwnTask { return OwnTask{Repo: "acme/app", Ref: ref, Title: "x", Order: ownT0} }
	if _, err := db.PutOwnTask(ctx, task("LAST-1"), OwnTaskPut{}, ownT0); err != nil {
		t.Fatalf("the 1,000th: %v", err)
	}
	if _, err := db.PutOwnTask(ctx, task("OVER-1"), OwnTaskPut{}, ownT0); !errors.Is(err, ErrOwnTasksFull) {
		t.Fatalf("the 1,001st: %v", err)
	}
	if _, ok, _ := db.OwnTaskFor(ctx, "acme/app", "OVER-1"); ok {
		t.Fatal("the refused task was kept")
	}
	// An open task is still updated when full.
	if did, err := db.PutOwnTask(ctx, task("LAST-1"), OwnTaskPut{}, ownT0); err != nil || did != OwnTaskUpdated {
		t.Fatalf("update when full: %s %v", did, err)
	}
	// Another repository has its own list.
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/other", Ref: "A-1", Title: "x", Order: ownT0}, OwnTaskPut{}, ownT0); err != nil {
		t.Fatalf("other repository: %v", err)
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "LAST-1", "mergepace", ownT0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutOwnTask(ctx, task("OVER-1"), OwnTaskPut{}, ownT0.Add(time.Minute)); err != nil {
		t.Fatalf("after one is done: %v", err)
	}
	// A smaller setting.
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/other", Ref: "A-2", Title: "x", Order: ownT0}, OwnTaskPut{MaxOpen: 1}, ownT0); !errors.Is(err, ErrOwnTasksFull) {
		t.Fatalf("MaxOpen 1: %v", err)
	}
}

// 60 changes a minute per repository: the 60th goes through, the 61st is
// refused and not counted, and a new minute starts fresh. Done isn't
// counted.
func TestOwnTasksChangesPerMinute(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	task := OwnTask{Repo: "acme/app", Ref: "A-1", Title: "x", Order: ownT0}
	for i := range OwnTaskChangesPerMinute {
		if _, err := db.PutOwnTask(ctx, task, OwnTaskPut{}, ownT0.Add(time.Duration(i)*time.Second/2)); err != nil {
			t.Fatalf("change %d: %v", i+1, err)
		}
	}
	at := ownT0.Add(59 * time.Second)
	if _, err := db.PutOwnTask(ctx, task, OwnTaskPut{}, at); !errors.Is(err, ErrOwnTaskRate) {
		t.Fatalf("change 61: %v", err)
	}
	if _, err := db.RemoveOwnTask(ctx, "acme/app", "A-1", at); !errors.Is(err, ErrOwnTaskRate) {
		t.Fatalf("remove 61: %v", err)
	}
	if _, ok, _ := db.OwnTaskFor(ctx, "acme/app", "A-1"); !ok {
		t.Fatal("the refused remove removed it")
	}
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/other", Ref: "A-1", Title: "x", Order: ownT0}, OwnTaskPut{}, at); err != nil {
		t.Fatalf("another repository: %v", err)
	}
	if _, changed, err := db.DoneOwnTask(ctx, "acme/app", "A-1", "mergepace", at); err != nil || !changed {
		t.Fatalf("done when at the limit: %v %v", changed, err)
	}
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "B-1", Title: "x", Order: ownT0}, OwnTaskPut{}, ownT0.Add(time.Minute)); err != nil {
		t.Fatalf("next minute: %v", err)
	}
}

// Done tasks are deleted 90 days after they're done, not before; open
// tasks stay however old.
func TestOwnTasksCleanup(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, ref := range []string{"OLD-1", "KEEP-1", "OPEN-1"} {
		if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: ref, Title: "x", Order: ownT0}, OwnTaskPut{}, ownT0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "OLD-1", "mergepace", ownT0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "KEEP-1", "mergepace", ownT0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A change at 90 days and 30 minutes cleans up: OLD-1 is past 90 days,
	// KEEP-1 isn't yet.
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/other", Ref: "X-1", Title: "x", Order: ownT0}, OwnTaskPut{}, ownT0.Add(OwnTaskKeepDone+30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.OwnTaskFor(ctx, "acme/app", "OLD-1"); ok {
		t.Error("done 90 days ago, still kept")
	}
	if got, ok, _ := db.OwnTaskFor(ctx, "acme/app", "KEEP-1"); !ok || got.State != OwnTaskDone {
		t.Error("done less than 90 days ago, deleted")
	}
	if _, ok, _ := db.OwnTaskFor(ctx, "acme/app", "OPEN-1"); !ok {
		t.Error("open task deleted")
	}
}

// Two edits of one task at once, each changing another field, both keep
// their change; an edit of a missing task adds nothing and a done task is
// left alone.
func TestOwnTasksEditsAtOnceKeepBoth(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	base := OwnTask{Repo: "acme/app", Ref: "ENG-1", Title: "Old", DoneWhen: "Works", Priority: 1, Paths: []string{"a/**"}, Order: ownT0, By: "octo"}
	if _, err := db.PutOwnTask(ctx, base, OwnTaskPut{}, ownT0); err != nil {
		t.Fatal(err)
	}
	edit := func(f func(*OwnTask)) func() error {
		return func() error {
			_, err := db.PutOwnTask(ctx, OwnTask{Repo: "ACME/app", Ref: "ENG-1", By: "api"}, OwnTaskPut{Edit: func(cur OwnTask) (OwnTask, error) {
				f(&cur)
				return cur, nil
			}}, ownT0.Add(time.Minute))
			return err
		}
	}
	const edits = 8
	errs := make(chan error, edits)
	start := make(chan struct{})
	for i := 0; i < edits; i++ {
		fn := edit(func(c *OwnTask) { c.Title = "New" })
		switch i % 3 {
		case 1:
			fn = edit(func(c *OwnTask) { c.Priority = 3 })
		case 2:
			fn = edit(func(c *OwnTask) { c.Paths = []string{"b/**"} })
		}
		go func() { <-start; errs <- fn() }()
	}
	close(start)
	for i := 0; i < edits; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := db.OwnTaskFor(ctx, "acme/app", "ENG-1")
	if err != nil || !ok {
		t.Fatalf("read back: %v %v", ok, err)
	}
	if got.Title != "New" || got.Priority != 3 || !reflect.DeepEqual(got.Paths, []string{"b/**"}) || got.DoneWhen != "Works" || !got.Order.Equal(ownT0) || got.By != "api" {
		t.Fatalf("an edit was lost: %+v", got)
	}

	// An edit that sets the place moves the task; the rest stays.
	up := ownT0.Add(-time.Hour)
	if err := edit(func(c *OwnTask) { c.Order = up })(); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.OwnTaskFor(ctx, "acme/app", "ENG-1"); !got.Order.Equal(up) || got.Title != "New" {
		t.Fatalf("after a move: %+v", got)
	}

	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "ENG-2"}, OwnTaskPut{Edit: func(c OwnTask) (OwnTask, error) { return c, nil }}, ownT0); !errors.Is(err, ErrOwnTaskNotFound) {
		t.Fatalf("edit of a missing task: %v", err)
	}
	if list, _ := db.OpenOwnTasks(ctx, "acme/app", 10); len(list) != 1 {
		t.Fatalf("an edit added a task: %+v", list)
	}
	if _, ok, err := db.DoneOwnTask(ctx, "acme/app", "ENG-1", "merge", ownT0); err != nil || !ok {
		t.Fatalf("done: %v %v", ok, err)
	}
	called := false
	did, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "ENG-1"}, OwnTaskPut{Edit: func(c OwnTask) (OwnTask, error) { called = true; return c, nil }}, ownT0)
	if err != nil || did != OwnTaskIgnored || called {
		t.Fatalf("edit of a done task: %q %v called=%v", did, err, called)
	}
}

// Done tasks are listed newest done first, only since the time asked and
// only the repository's own; open tasks never are.
func TestDoneOwnTasks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, task := range []OwnTask{
		{Repo: "acme/app", Ref: "OLD-1", Title: "Old", Order: ownT0, By: "octo"},
		{Repo: "acme/app", Ref: "A-1", Title: "First", Order: ownT0, By: "octo"},
		{Repo: "acme/app", Ref: "B-1", Title: "Second", Order: ownT0, By: "octo"},
		{Repo: "acme/app", Ref: "OPEN-1", Title: "Still open", Order: ownT0, By: "octo"},
		{Repo: "acme/other", Ref: "X-1", Title: "Other repository", Order: ownT0, By: "octo"},
	} {
		if _, err := db.PutOwnTask(ctx, task, OwnTaskPut{}, ownT0); err != nil {
			t.Fatal(err)
		}
	}
	for ref, at := range map[string]time.Time{"OLD-1": ownT0, "A-1": ownT0.Add(time.Hour), "B-1": ownT0.Add(2 * time.Hour)} {
		if _, ok, err := db.DoneOwnTask(ctx, "acme/app", ref, "mergepace", at); err != nil || !ok {
			t.Fatalf("done %s: %v %v", ref, ok, err)
		}
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/other", "X-1", "mergepace", ownT0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	list, err := db.DoneOwnTasks(ctx, "Acme/App", ownT0.Add(30*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, task := range list {
		refs = append(refs, task.Ref)
		if task.State != OwnTaskDone || task.DoneAt.IsZero() {
			t.Fatalf("%s: state %q, done at %v", task.Ref, task.State, task.DoneAt)
		}
	}
	if !reflect.DeepEqual(refs, []string{"B-1", "A-1"}) {
		t.Fatalf("done tasks = %v, want B-1 then A-1", refs)
	}
	if list, err := db.DoneOwnTasks(ctx, "acme/app", ownT0.Add(-time.Hour), 1); err != nil || len(list) != 1 || list[0].Ref != "B-1" {
		t.Fatalf("limit 1 = %+v, %v", list, err)
	}
	if list, err := db.DoneOwnTasks(ctx, "acme/app", ownT0, 0); err != nil || list != nil {
		t.Fatalf("limit 0 = %+v, %v", list, err)
	}
}

// DoneOwnTasks reads one repository's done tasks through the
// per-repository index (own_tasks_done_repo), not the index of every
// repository's done tasks, in the generic plan a reused prepared statement
// gets.
func TestDoneOwnTasksUsesRepoIndex(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	res, err := conn.Conn().PgConn().Exec(ctx, "SET enable_seqscan = off; EXPLAIN (GENERIC_PLAN) "+doneOwnTasksSQL+"; RESET enable_seqscan").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for _, r := range res {
		for _, row := range r.Rows {
			plan = append(plan, string(row[0]))
		}
	}
	text := strings.Join(plan, "\n")
	if !strings.Contains(text, "own_tasks_done_repo") || strings.Contains(text, "Seq Scan on own_tasks") {
		t.Fatalf("plan doesn't read the repository's done tasks through own_tasks_done_repo:\n%s", text)
	}
}

// The fields of the one task format are kept as sent, replaced by a resend,
// changed by an edit, and empty for a task kept without them (#624).
func TestOwnTaskFieldsKept(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	f := OwnTaskFields{What: "Export the list as CSV.", After: []string{"ENG-1", "#12"}, HowToCheck: "go test ./api",
		NotInTask: "The page that shows it.", Design: "docs/design/tasks/README.md (One task format)"}
	a := OwnTask{Repo: "acme/app", Ref: "ENG-2", Title: "Export", Order: ownT0, By: "octo", OwnTaskFields: f}
	if _, err := db.PutOwnTask(ctx, a, OwnTaskPut{}, ownT0); err != nil {
		t.Fatal(err)
	}
	got, _, err := db.OwnTaskFor(ctx, "acme/app", "ENG-2")
	if err != nil || !reflect.DeepEqual(got.OwnTaskFields, f) {
		t.Fatalf("kept %+v (%v), want %+v", got.OwnTaskFields, err, f)
	}

	// An edit changes the fields it returns and keeps the others.
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "ENG-2", By: "api"}, OwnTaskPut{Edit: func(c OwnTask) (OwnTask, error) {
		c.What, c.After = "Export it.", nil
		return c, nil
	}}, ownT0); err != nil {
		t.Fatal(err)
	}
	want := f
	want.What, want.After = "Export it.", nil
	if got, _, _ := db.OwnTaskFor(ctx, "acme/app", "ENG-2"); !reflect.DeepEqual(got.OwnTaskFields, want) {
		t.Fatalf("after the edit %+v, want %+v", got.OwnTaskFields, want)
	}

	// Sent again without them, they are cleared: the task as sent replaces it.
	a.OwnTaskFields = OwnTaskFields{}
	if _, err := db.PutOwnTask(ctx, a, OwnTaskPut{}, ownT0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.OwnTaskFor(ctx, "acme/app", "ENG-2"); !reflect.DeepEqual(got.OwnTaskFields, OwnTaskFields{}) {
		t.Fatalf("resent without fields: %+v", got.OwnTaskFields)
	}

	// A row written as before the fields (no columns named) reads them empty.
	if _, err := db.pool.Exec(ctx, `INSERT INTO own_tasks (repo, ref, title, order_at, changed_at) VALUES ('acme/app', 'OLD-1', 'Old', $1, $1)`, ownT0); err != nil {
		t.Fatal(err)
	}
	old, ok, err := db.OwnTaskFor(ctx, "acme/app", "OLD-1")
	if err != nil || !ok || !reflect.DeepEqual(old.OwnTaskFields, OwnTaskFields{}) {
		t.Fatalf("old row: %+v %v %v", old.OwnTaskFields, ok, err)
	}
}

// EditOwnTask applies an edit as PutOwnTask does: only the fields an edit
// may change, and nothing for a missing task, a done one or a refused edit.
func TestOwnTaskEditOutsideTheDatabase(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	cur := OwnTask{Repo: "acme/app", Ref: "LIN-1", Title: "Old", State: OwnTaskOpen, By: "a"}
	edit := func(c OwnTask) (OwnTask, error) {
		c.Title, c.Ref, c.State = "New", "LIN-2", OwnTaskDone
		c.What = "Export it."
		return c, nil
	}
	got, did, err := EditOwnTask(cur, true, edit, "b", now)
	if err != nil || did != OwnTaskUpdated || got.Title != "New" || got.What != "Export it." || got.Ref != "LIN-1" || got.State != OwnTaskOpen || got.By != "b" || !got.Changed.Equal(now) {
		t.Fatalf("edit: %+v %q %v", got, did, err)
	}
	if _, _, err := EditOwnTask(OwnTask{}, false, edit, "b", now); !errors.Is(err, ErrOwnTaskNotFound) {
		t.Fatalf("missing: %v", err)
	}
	done := cur
	done.State = OwnTaskDone
	if got, did, err := EditOwnTask(done, true, edit, "b", now); err != nil || did != OwnTaskIgnored || got.Title != "Old" {
		t.Fatalf("done: %+v %q %v", got, did, err)
	}
	refused := errors.New("no")
	if got, _, err := EditOwnTask(cur, true, func(OwnTask) (OwnTask, error) { return OwnTask{}, refused }, "b", now); !errors.Is(err, refused) || got.Title != "Old" {
		t.Fatalf("refused: %+v %v", got, err)
	}
}

// A task passes from one "by" to another only while it is open and still
// the first's: a second pass, or one of a done task, changes nothing.
func TestPassOwnTask(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, ref := range []string{"err-a", "err-b"} {
		if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: ref, Title: "Fix", Order: ownT0, By: "app-errors-again"}, OwnTaskPut{}, ownT0); err != nil {
			t.Fatal(err)
		}
	}
	// Sent again or edited with KeepBy, it stays the first's.
	keep := OwnTaskPut{KeepBy: "app-errors-again", KeepOrder: true}
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "err-a", Title: "Fix it", By: "api"}, keep, ownT0); err != nil {
		t.Fatal(err)
	}
	keep.Edit = func(cur OwnTask) (OwnTask, error) { cur.Title = "Fix it now"; return cur, nil }
	if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: "err-a", By: "octo"}, keep, ownT0); err != nil {
		t.Fatal(err)
	}
	if kept, _, _ := db.OwnTaskFor(ctx, "acme/app", "err-a"); kept.By != "app-errors-again" || kept.Title != "Fix it now" {
		t.Fatalf("after an edit: by %q, title %q", kept.By, kept.Title)
	}
	at := ownT0.Add(time.Hour)
	got, ok, err := db.PassOwnTask(ctx, "Acme/App", "err-a", "app-errors-again", "octo", at)
	if err != nil || !ok || got.By != "octo" || !got.Changed.Equal(at) || got.State != OwnTaskOpen {
		t.Fatalf("pass: %+v %v %v", got, ok, err)
	}
	if _, ok, err := db.PassOwnTask(ctx, "acme/app", "err-a", "app-errors-again", "hubot", at); err != nil || ok {
		t.Fatalf("passed twice: %v %v", ok, err)
	}
	if kept, _, _ := db.OwnTaskFor(ctx, "acme/app", "err-a"); kept.By != "octo" {
		t.Fatalf("by %q after a second pass", kept.By)
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "err-b", "mergepace", at); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.PassOwnTask(ctx, "acme/app", "err-b", "mergepace", "octo", at); err != nil || ok {
		t.Fatalf("passed a done task: %v %v", ok, err)
	}
	if _, ok, err := db.PassOwnTask(ctx, "acme/app", "err-none", "app-errors-again", "octo", at); err != nil || ok {
		t.Fatalf("passed no task: %v %v", ok, err)
	}
}
