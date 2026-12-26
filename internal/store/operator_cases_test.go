package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
)

var opNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func stuckAt(kind, ref string, since time.Time) operator.Found {
	return operator.Found{Kind: kind, Ref: ref, Since: since}
}

func syncStuck(t *testing.T, db *DB, repo string, due []operator.Found, still []string, now time.Time) []int64 {
	t.Helper()
	m := map[string]bool{}
	for _, k := range still {
		m[k] = true
	}
	opened, err := db.SyncStuckCases(context.Background(), repo, due, m, now)
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func openStuckCases(t *testing.T, db *DB) []OperatorCase {
	t.Helper()
	cases, err := db.OperatorCases(context.Background(), true, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

// The same kind stuck in two repositories of one owner is one case with
// two places; another owner's is its own. Two server copies saving the same
// thing at once make one case, and only one is told it opened (#734).
func TestOperatorStuckOneCasePerOwner(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	since := opNow.Add(-3 * time.Hour)
	opened := syncStuck(t, db, "Acme/App", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)
	if len(opened) != 1 {
		t.Fatalf("opened %v, want one case", opened)
	}
	if again := syncStuck(t, db, "acme/web", []operator.Found{stuckAt("ci_stuck", "#9", since)}, []string{"ci_stuck"}, opNow); len(again) != 0 {
		t.Fatalf("a second repository of the owner opened %v", again)
	}
	if other := syncStuck(t, db, "other/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow); len(other) != 1 {
		t.Fatalf("another owner's opened %v, want its own case", other)
	}
	c, ok, err := db.OperatorCaseOf(context.Background(), opened[0])
	if err != nil || !ok {
		t.Fatalf("case: %v %v", ok, err)
	}
	want := []OperatorPlace{{Repo: "acme/app", Ref: "#4", Since: since}, {Repo: "acme/web", Ref: "#9", Since: since}}
	if c.Owner != "acme" || c.Source != operator.Stuck || c.Cause != "ci_stuck" || !c.Open() || !slices.EqualFunc(c.Places, want, func(a, b OperatorPlace) bool {
		return a.Repo == b.Repo && a.Ref == b.Ref && a.Since.Equal(b.Since)
	}) {
		t.Fatalf("case %+v", c)
	}

	// Two copies at once, for a kind nobody has a case for yet.
	var wg sync.WaitGroup
	got := make([][]int64, 8)
	errs := make([]error, len(got))
	for i := range got {
		wg.Go(func() {
			got[i], errs[i] = db.SyncStuckCases(context.Background(), "acme/app",
				[]operator.Found{stuckAt("ci_stuck", "#4", since), stuckAt("no_reviewer", "#5", since)},
				map[string]bool{"ci_stuck": true, "no_reviewer": true}, opNow)
		})
	}
	wg.Wait()
	told := 0
	for i := range got {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		told += len(got[i])
	}
	if told != 1 {
		t.Errorf("copies told they opened %d cases, want 1", told)
	}
	if n := len(openStuckCases(t, db)); n != 3 {
		t.Errorf("open cases: %d, want 3 (acme ci_stuck, acme no_reviewer, other ci_stuck)", n)
	}
}

// A case closes by itself once its kind is gone from every place; stuck
// again within an hour opens the same case again, later a new one (#734).
func TestOperatorStuckClosesAndReopens(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	since := opNow.Add(-3 * time.Hour)
	id := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)[0]
	syncStuck(t, db, "acme/web", []operator.Found{stuckAt("ci_stuck", "#9", since)}, []string{"ci_stuck"}, opNow)

	// Gone from one place: still open, with the other.
	syncStuck(t, db, "acme/app", nil, nil, opNow.Add(time.Minute))
	c, _, err := db.OperatorCaseOf(ctx, id)
	if err != nil || !c.Open() || len(c.Places) != 1 || c.Places[0].Repo != "acme/web" {
		t.Fatalf("after one place moved: %+v %v", c, err)
	}
	// Still stuck there but not due yet: the place stays.
	syncStuck(t, db, "acme/web", nil, []string{"ci_stuck"}, opNow.Add(2*time.Minute))
	if c, _, _ = db.OperatorCaseOf(ctx, id); !c.Open() {
		t.Fatalf("closed while still stuck: %+v", c)
	}
	moved := opNow.Add(3 * time.Minute)
	syncStuck(t, db, "acme/web", nil, nil, moved)
	if c, _, _ = db.OperatorCaseOf(ctx, id); c.Open() || c.ClosedBy != "" || c.ClosedWhy != OperatorMovedWhy || !c.Closed.Equal(moved) || len(c.Places) != 0 {
		t.Fatalf("after every place moved: %+v", c)
	}

	// Stuck again within the hour: the same case, opened again.
	back := moved.Add(OperatorReopenWithin)
	if got := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#7", back)}, []string{"ci_stuck"}, back); !slices.Equal(got, []int64{id}) {
		t.Fatalf("stuck again within the hour opened %v, want %d", got, id)
	}
	if c, _, _ = db.OperatorCaseOf(ctx, id); !c.Open() || c.ClosedWhy != "" || len(c.Places) != 1 {
		t.Fatalf("opened again: %+v", c)
	}
	// Moved, then stuck again later than that: a new case.
	syncStuck(t, db, "acme/app", nil, nil, back.Add(time.Minute))
	late := back.Add(time.Minute + OperatorReopenWithin + time.Second)
	got := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#7", late)}, []string{"ci_stuck"}, late)
	if len(got) != 1 || got[0] == id {
		t.Fatalf("stuck again later opened %v, want a new case", got)
	}
}

// A case a person closed isn't opened again while the same thing never
// moved; once it moved and is stuck again, it is a new case (#734).
func TestOperatorStuckPersonClosed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	since := opNow.Add(-3 * time.Hour)
	due := []operator.Found{stuckAt("ci_stuck", "#4", since)}
	id := syncStuck(t, db, "acme/app", due, []string{"ci_stuck"}, opNow)[0]
	if _, err := db.CloseOperatorCase(ctx, id, "", "fixed", opNow); err == nil {
		t.Fatal("closed with nobody named")
	}
	if ok, err := db.CloseOperatorCase(ctx, id, "octo", "Looked at it", opNow); err != nil || !ok {
		t.Fatalf("close: %v %v", ok, err)
	}
	if ok, err := db.CloseOperatorCase(ctx, id, "octo", "again", opNow); err != nil || ok {
		t.Fatalf("closing a closed case: %v %v", ok, err)
	}
	for i := range 3 {
		at := opNow.Add(time.Duration(i+1) * 2 * time.Hour)
		if got := syncStuck(t, db, "acme/app", due, []string{"ci_stuck"}, at); len(got) != 0 {
			t.Fatalf("never moved, opened %v", got)
		}
	}
	if n := len(openStuckCases(t, db)); n != 0 {
		t.Fatalf("open cases: %d, want none", n)
	}
	// It moved (stuck again since later): a new case.
	later := opNow.Add(8 * time.Hour)
	if got := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", later.Add(-3*time.Hour))}, []string{"ci_stuck"}, later); len(got) != 1 || got[0] == id {
		t.Fatalf("after it moved: %v, want a new case", got)
	}
	c, _, err := db.OperatorCaseOf(ctx, id)
	if err != nil || c.Open() || c.ClosedBy != "octo" || c.ClosedWhy != "Looked at it" {
		t.Fatalf("the closed case: %+v %v", c, err)
	}
}

// Server errors: one open case per kind, with when and on which version it
// was last seen (#734).
func TestOperatorServerErrors(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	id, opened, err := db.SawServerError(ctx, "db:timeout", "The database didn't answer", "v1", opNow)
	if err != nil || !opened {
		t.Fatalf("first: %v %v", opened, err)
	}
	again, opened, err := db.SawServerError(ctx, "db:timeout", "ignored", "v2", opNow.Add(time.Hour))
	if err != nil || opened || again != id {
		t.Fatalf("again: %d %v %v", again, opened, err)
	}
	c, _, err := db.OperatorCaseOf(ctx, id)
	if err != nil || c.Owner != "" || c.Source != operator.Error || c.Title != "The database didn't answer" || c.Version != "v2" || !c.LastSeen.Equal(opNow.Add(time.Hour)) {
		t.Fatalf("case %+v %v", c, err)
	}
	if _, opened, _ := db.SawServerError(ctx, "job:stopped", "A job stopped", "v2", opNow.Add(2*time.Hour)); !opened {
		t.Fatal("another kind didn't open its own case")
	}
	times, err := db.OperatorCaseTimes(ctx, opNow.Add(time.Minute))
	if err != nil || len(times) != 1 || times[0].Source != operator.Error || !times[0].Opened.Equal(opNow.Add(2*time.Hour)) {
		t.Fatalf("times: %+v %v", times, err)
	}
	if ok, _ := db.CloseOperatorCase(ctx, id, "octo", "gone", opNow.Add(3*time.Hour)); !ok {
		t.Fatal("not closed")
	}
	closed, err := db.OperatorCases(ctx, false, 0, 10)
	if err != nil || len(closed) != 1 || closed[0].ID != id {
		t.Fatalf("closed list: %+v %v", closed, err)
	}
	if open, _ := db.OperatorCases(ctx, true, id+1, 10); len(open) != 0 {
		t.Fatalf("open below %d: %+v", id+1, open)
	}
}

// Deleting an owner's data deletes its cases and places; the operator's
// log keeps the action, without the owner's name (#734).
func TestOperatorCasesGoWithOwnersData(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	since := opNow.Add(-3 * time.Hour)
	acme := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)[0]
	other := syncStuck(t, db, "other/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)[0]
	if _, err := db.LogOperatorAct(ctx, OperatorAct{At: opNow, By: "op", Owner: "Acme", What: "unstick", Why: "stuck for hours", Case: acme}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LogOperatorAct(ctx, OperatorAct{At: opNow, By: "op", Owner: "other", What: "unstick", Case: other}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, opNow); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, opNow)
	if _, ok, _ := db.OperatorCaseOf(ctx, acme); ok {
		t.Error("acme's case is still there")
	}
	var places int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM operator_case_places WHERE repo LIKE 'acme/%'`).Scan(&places); err != nil || places != 0 {
		t.Errorf("acme's places left: %d %v", places, err)
	}
	if c, ok, _ := db.OperatorCaseOf(ctx, other); !ok || len(c.Places) != 1 {
		t.Errorf("another owner's case: %+v %v", c, ok)
	}
	log, err := db.OperatorLog(ctx, 0, 0)
	if err != nil || len(log) != 2 {
		t.Fatalf("log: %+v %v", log, err)
	}
	// Newest first: other's, then acme's without its name.
	if log[0].Owner != "other" || log[0].OwnerGone || log[1].Owner != "" || !log[1].OwnerGone || log[1].What != "unstick" || log[1].Why != "stuck for hours" {
		t.Errorf("log after the deletion: %+v", log)
	}
	if older, _ := db.OperatorLog(ctx, log[0].ID, 1); len(older) != 1 || older[0].ID != log[1].ID {
		t.Errorf("log before %d: %+v", log[0].ID, older)
	}
}

// The clean-up drops cases closed over 180 days ago and log lines over 400
// days old, and keeps the rest (#734).
func TestOperatorCleanUp(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	old := opNow.Add(-KeepOperatorCases - time.Hour)
	oldID, _, _ := db.SawServerError(ctx, "old", "old", "v1", old)
	keptID, _, _ := db.SawServerError(ctx, "kept", "kept", "v1", old)
	openID, _, _ := db.SawServerError(ctx, "open", "open", "v1", old)
	db.CloseOperatorCase(ctx, oldID, "op", "", old)
	db.CloseOperatorCase(ctx, keptID, "op", "", opNow.Add(-KeepOperatorCases+time.Hour))
	db.LogOperatorAct(ctx, OperatorAct{At: opNow.Add(-KeepOperatorLog - time.Hour), By: "op", What: "old"})
	db.LogOperatorAct(ctx, OperatorAct{At: opNow.Add(-KeepOperatorLog + time.Hour), By: "op", What: "kept"})
	// Saved this long ago, nothing was dropped yet by the writes.
	n, err := db.CleanOperatorCases(ctx, opNow)
	if err != nil || n != 2 {
		t.Fatalf("cleaned %d %v, want 2", n, err)
	}
	for id, want := range map[int64]bool{oldID: false, keptID: true, openID: true} {
		if _, ok, _ := db.OperatorCaseOf(ctx, id); ok != want {
			t.Errorf("case %d kept %v, want %v", id, ok, want)
		}
	}
	if log, _ := db.OperatorLog(ctx, 0, 0); len(log) != 1 || log[0].What != "kept" {
		t.Errorf("log: %+v", log)
	}
	// A write does its share too.
	db.LogOperatorAct(ctx, OperatorAct{At: opNow.Add(-KeepOperatorLog - time.Hour), By: "op", What: "old again"})
	db.LogOperatorAct(ctx, OperatorAct{At: opNow, By: "op", What: "now"})
	if log, _ := db.OperatorLog(ctx, 0, 0); len(log) != 2 || log[0].What != "now" || log[1].What != "kept" {
		t.Errorf("log after a write: %+v", log)
	}
}

// Mergepace closes an over error case by itself: nobody is named, and a
// case that is not an error one is left alone (#736).
func TestOperatorCloseErrorCase(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	id, _, _ := db.SawServerError(ctx, "kind", "Bug", "v1", opNow)
	stuck := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", opNow.Add(-3*time.Hour))}, []string{"ci_stuck"}, opNow)
	open, err := db.OpenErrorCases(ctx)
	if err != nil || len(open) != 1 || open[0].ID != id || open[0].Version != "v1" || !open[0].LastSeen.Equal(opNow) {
		t.Fatalf("open error cases %+v %v, want only case %d", open, err, id)
	}
	if ok, err := db.CloseErrorCase(ctx, stuck[0], "x", opNow); ok || err != nil {
		t.Fatalf("closed a stuck-work case: %v %v", ok, err)
	}
	if ok, err := db.CloseErrorCase(ctx, id, "It stayed away.", opNow); !ok || err != nil {
		t.Fatalf("close: %v %v", ok, err)
	}
	if ok, _ := db.CloseErrorCase(ctx, id, "again", opNow); ok {
		t.Fatal("closed twice")
	}
	c, _, _ := db.OperatorCaseOf(ctx, id)
	if c.Closed.IsZero() || c.ClosedBy != "" || c.ClosedWhy != "It stayed away." {
		t.Fatalf("case %+v", c)
	}
	if open, _ := db.OpenErrorCases(ctx); len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}
}

// The connections case takes the latest title when a new look joins it, and
// the job that closes quiet errors never lists it.
func TestOperatorConnCaseTitleAndErrorCases(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	id, opened, err := db.SawServerError(ctx, operator.ConnCause, "82% in use", "v1", opNow)
	if err != nil || !opened {
		t.Fatalf("open: %v %v", opened, err)
	}
	if again, opened, err := db.SawServerError(ctx, operator.ConnCause, "91% in use", "v1", opNow.Add(time.Minute)); err != nil || opened || again != id {
		t.Fatalf("join: %d %v %v", again, opened, err)
	}
	c, _, err := db.OperatorCaseOf(ctx, id)
	if err != nil || c.Title != "91% in use" {
		t.Fatalf("title %q %v", c.Title, err)
	}
	if open, err := db.OpenErrorCases(ctx); err != nil || len(open) != 0 {
		t.Fatalf("error cases list the connections case: %+v %v", open, err)
	}
}
