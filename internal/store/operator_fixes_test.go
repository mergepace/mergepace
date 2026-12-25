package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
)

func fixOf(a recovery.Action, target string) recovery.Candidate {
	return recovery.Candidate{Action: a, Target: target, For: target}
}

func syncFixes(t *testing.T, db *DB, repo string, now []recovery.Candidate, at time.Time) {
	t.Helper()
	if err := db.SyncOperatorFixes(context.Background(), repo, now, at); err != nil {
		t.Fatal(err)
	}
}

func ownerFixes(t *testing.T, db *DB, owner string) map[string]OperatorFix {
	t.Helper()
	fixes, err := db.OperatorFixes(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]OperatorFix{}
	for _, f := range fixes {
		k := f.Repo + " " + f.Candidate().String() + " " + string(f.State)
		if _, dup := out[k]; dup {
			t.Fatalf("fix %s listed twice", k)
		}
		out[k] = f
	}
	return out
}

// A fix is offered while its stuck thing is there and turns gone when it
// isn't, a suggested one too (#828); one that was asked keeps its state
// and record.
// ask_person is never a fix (#826).
func TestOperatorFixesOfferedAndGone(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	all := []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.RunAgain, "#5"),
		fixOf(recovery.RecheckMerge, "#6"), {Action: recovery.AskPerson}, fixOf(recovery.UpdateBranch, "#4")}
	syncFixes(t, db, "Acme/App", all, opNow)
	got := ownerFixes(t, db, "ACME")
	if len(got) != 3 {
		t.Fatalf("fixes %v, want 3 offered (ask_person never, a repeat once)", got)
	}
	f := got["acme/app update_branch #4 offered"]
	if f.Owner != "acme" || f.For != "#4" || !f.Offered.Equal(opNow) || !f.Seen.Equal(opNow) || !f.Ended.IsZero() {
		t.Fatalf("offered fix %+v", f)
	}
	run, recheck := got["acme/app run_again #5 offered"], got["acme/app recheck_merge #6 offered"]
	if ok, err := db.AskOperatorFix(ctx, run.ID, operator.FixAsked, "op", "stuck for hours", opNow); err != nil || !ok {
		t.Fatalf("ask: %v %v", ok, err)
	}
	if ok, err := db.AskOperatorFix(ctx, recheck.ID, operator.FixSuggested, "op", "their admins decide", opNow); err != nil || !ok {
		t.Fatalf("suggest: %v %v", ok, err)
	}

	// An hour on, nothing is stuck any more.
	later := opNow.Add(time.Hour)
	syncFixes(t, db, "acme/app", []recovery.Candidate{{Action: recovery.AskPerson}}, later)
	got = ownerFixes(t, db, "acme")
	gone := got["acme/app update_branch #4 gone"]
	if gone.ID != f.ID || !gone.Ended.Equal(later) {
		t.Errorf("the offered fix didn't turn gone: %v", got)
	}
	if a := got["acme/app run_again #5 asked"]; a.ID != run.ID || a.AskedBy != "op" || a.AskedWhy != "stuck for hours" || !a.AskedAt.Equal(opNow) || !a.Ended.IsZero() {
		t.Errorf("the asked fix lost its record: %+v", a)
	}
	if s := got["acme/app recheck_merge #6 gone"]; s.ID != recheck.ID || s.SuggestedBy != "op" || s.SuggestedWhy != "their admins decide" || !s.Ended.Equal(later) {
		t.Errorf("the suggested fix didn't go with its stuck thing, record kept (#828): %+v", s)
	}

	// Stuck again: a new offer, the gone one kept; the asked one is seen.
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.RunAgain, "#5")}, later.Add(time.Hour))
	got = ownerFixes(t, db, "acme")
	if again := got["acme/app update_branch #4 offered"]; again.ID == 0 || again.ID == f.ID {
		t.Errorf("stuck again: %v", got)
	}
	if _, ok := got["acme/app update_branch #4 gone"]; !ok {
		t.Errorf("the gone fix's record went: %v", got)
	}
	if a := got["acme/app run_again #5 asked"]; !a.Seen.Equal(later.Add(time.Hour)) || !a.Offered.Equal(opNow) {
		t.Errorf("asked fix seen again: %+v", a)
	}
	if other := ownerFixes(t, db, "acme-two"); len(other) != 0 {
		t.Errorf("another owner lists %v", other)
	}
}

// A suggestion nobody answered in 3 days ends by itself at the next sync,
// saying so; a younger one, and one an admin applied, stay (#828).
func TestOperatorFixSuggestionEndsUnanswered(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	all := []recovery.Candidate{fixOf(recovery.RunAgain, "#5"), fixOf(recovery.RecheckMerge, "#6"), fixOf(recovery.UpdateBranch, "#7")}
	syncFixes(t, db, "acme/app", all, opNow)
	got := ownerFixes(t, db, "acme")
	old, young, applied := got["acme/app run_again #5 offered"], got["acme/app recheck_merge #6 offered"], got["acme/app update_branch #7 offered"]
	for _, f := range []OperatorFix{old, applied} {
		if ok, err := db.AskOperatorFix(ctx, f.ID, operator.FixSuggested, "op", "their admins decide", opNow); err != nil || !ok {
			t.Fatalf("suggest: %v %v", ok, err)
		}
	}
	if ok, err := db.AskOperatorFix(ctx, young.ID, operator.FixSuggested, "op", "later", opNow.Add(48*time.Hour)); err != nil || !ok {
		t.Fatalf("suggest: %v %v", ok, err)
	}
	if ok, err := db.AskOperatorFix(ctx, applied.ID, operator.FixAsked, "admin", "their admins decide", opNow.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("apply: %v %v", ok, err)
	}

	syncFixes(t, db, "acme/app", all, opNow.Add(operator.SuggestFor-time.Minute))
	if got := ownerFixes(t, db, "acme"); got["acme/app run_again #5 suggested"].ID != old.ID {
		t.Fatalf("ended before 3 days: %v", got)
	}
	at := opNow.Add(operator.SuggestFor)
	syncFixes(t, db, "acme/app", all, at)
	got = ownerFixes(t, db, "acme")
	if e := got["acme/app run_again #5 refused"]; e.ID != old.ID || e.Result != operator.Unanswered || !e.Ended.Equal(at) {
		t.Errorf("the unanswered suggestion didn't end: %v", got)
	}
	if got["acme/app recheck_merge #6 suggested"].ID != young.ID {
		t.Errorf("a suggestion 1 day old ended: %v", got)
	}
	if got["acme/app update_branch #7 asked"].ID != applied.ID {
		t.Errorf("an applied suggestion ended: %v", got)
	}
}

// Two people or two server copies pressing the same fix ask for it once,
// and a press needs a person, a reason and a state a press can give
// (#826).
func TestOperatorFixAskedOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4")}, opNow)
	id := ownerFixes(t, db, "acme")["acme/app update_branch #4 offered"].ID

	for _, bad := range []struct {
		to      operator.FixState
		by, why string
		want    error
	}{
		{operator.FixDone, "op", "why", ErrOperatorFixAsk},
		{operator.FixOffered, "op", "why", ErrOperatorFixAsk},
		{operator.FixAsked, " ", "why", ErrOperatorWho},
		{operator.FixAsked, "op", " ", ErrOperatorFixWhy},
	} {
		if ok, err := db.AskOperatorFix(ctx, id, bad.to, bad.by, bad.why, opNow); ok || err != bad.want {
			t.Errorf("ask %+v: %v %v", bad, ok, err)
		}
	}
	if f := ownerFixes(t, db, "acme")["acme/app update_branch #4 offered"]; f.ID != id {
		t.Fatal("a refused press changed the fix")
	}

	var wg sync.WaitGroup
	asked := make([]bool, 8)
	errs := make([]error, len(asked))
	for i := range asked {
		wg.Go(func() {
			asked[i], errs[i] = db.AskOperatorFix(ctx, id, operator.FixAsked, "op", "stuck", opNow)
		})
	}
	wg.Wait()
	n := 0
	for i, ok := range asked {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d presses asked, want 1", n)
	}
	// Asked already: suggesting or asking again does nothing.
	if ok, _ := db.AskOperatorFix(ctx, id, operator.FixSuggested, "admin", "why", opNow); ok {
		t.Error("an asked fix was suggested")
	}
	if ok, _ := db.AskOperatorFix(ctx, 999999, operator.FixAsked, "op", "why", opNow); ok {
		t.Error("an unknown fix was asked")
	}

	// A suggested fix is asked once an admin applies it, keeping who
	// suggested it.
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.RunAgain, "#7")}, opNow)
	id7 := ownerFixes(t, db, "acme")["acme/app run_again #7 offered"].ID
	if ok, _ := db.AskOperatorFix(ctx, id7, operator.FixSuggested, "op", "suggest", opNow); !ok {
		t.Fatal("not suggested")
	}
	if ok, _ := db.AskOperatorFix(ctx, id7, operator.FixAsked, "admin", "apply", opNow.Add(time.Minute)); !ok {
		t.Fatal("suggestion not applied")
	}
	if f := ownerFixes(t, db, "acme")["acme/app run_again #7 asked"]; f.SuggestedBy != "op" || f.AskedBy != "admin" || f.AskedWhy != "apply" {
		t.Errorf("applied suggestion %+v", f)
	}
}

// Two server copies syncing the same fixes at once save each once (#826).
func TestOperatorFixesSyncTwoCopies(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	now := []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.EndClaim, "#9")}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = db.SyncOperatorFixes(context.Background(), "acme/app", now, opNow) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := ownerFixes(t, db, "acme"); len(got) != 2 {
		t.Fatalf("fixes %v, want 2", got)
	}
}

// Taking a fix to run gives it to one server copy only; one taken and
// never ended can be taken again after 10 minutes, and an ended one never
// (#826).
func TestOperatorFixTakenOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.RunAgain, "#5"), fixOf(recovery.EndClaim, "#6")}, opNow)
	syncFixes(t, db, "acme/web", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4")}, opNow)
	fixes := ownerFixes(t, db, "acme")
	for _, k := range []string{"acme/app update_branch #4 offered", "acme/app run_again #5 offered", "acme/web update_branch #4 offered"} {
		if ok, err := db.AskOperatorFix(ctx, fixes[k].ID, operator.FixAsked, "op", "stuck", opNow); err != nil || !ok {
			t.Fatalf("ask %s: %v %v", k, ok, err)
		}
	}
	if ok, _ := db.AskOperatorFix(ctx, fixes["acme/app end_claim #6 offered"].ID, operator.FixSuggested, "op", "x", opNow); !ok {
		t.Fatal("not suggested")
	}

	var wg sync.WaitGroup
	took := make([][]OperatorFix, 8)
	errs := make([]error, len(took))
	for i := range took {
		wg.Go(func() { took[i], errs[i] = db.TakeOperatorFixes(ctx, "Acme/App") })
	}
	wg.Wait()
	byID := map[int64]int{}
	for i, got := range took {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		for j, f := range got {
			byID[f.ID]++
			if f.Repo != "acme/app" || f.State != operator.FixAsked || f.Taken.IsZero() {
				t.Errorf("taken %+v", f)
			}
			if j > 0 && got[j-1].ID > f.ID {
				t.Errorf("not oldest first: %+v", got)
			}
		}
	}
	want := map[int64]int{fixes["acme/app update_branch #4 offered"].ID: 1, fixes["acme/app run_again #5 offered"].ID: 1}
	if len(byID) != len(want) || byID[fixes["acme/app update_branch #4 offered"].ID] != 1 || byID[fixes["acme/app run_again #5 offered"].ID] != 1 {
		t.Fatalf("taken %v, want each of %v once", byID, want)
	}
	if again, err := db.TakeOperatorFixes(ctx, "acme/app"); err != nil || len(again) != 0 {
		t.Fatalf("taken again at once: %+v %v", again, err)
	}

	// One ends; the other's copy stopped. Just under 10 minutes on, nothing
	// is handed out; past them, the stopped one is.
	done := fixes["acme/app update_branch #4 offered"].ID
	if err := db.EndOperatorFix(ctx, done, operator.FixDone, "Updated the branch", opNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	stopped := fixes["acme/app run_again #5 offered"].ID
	backdate := func(by time.Duration) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `UPDATE operator_fixes SET taken = now() - make_interval(secs => $2) WHERE id = ANY($1)`,
			[]int64{done, stopped}, by.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	backdate(OperatorFixRetake - time.Minute)
	if again, _ := db.TakeOperatorFixes(ctx, "acme/app"); len(again) != 0 {
		t.Fatalf("taken again within 10 minutes: %+v", again)
	}
	backdate(OperatorFixRetake + time.Minute)
	again, err := db.TakeOperatorFixes(ctx, "acme/app")
	if err != nil || len(again) != 1 || again[0].ID != stopped {
		t.Fatalf("after 10 minutes: %+v %v, want only the stopped fix", again, err)
	}
	if f := ownerFixes(t, db, "acme")["acme/app update_branch #4 done"]; f.ID != done || f.Result != "Updated the branch" || !f.Ended.Equal(opNow.Add(time.Minute)) {
		t.Errorf("done fix %+v", f)
	}
}

// A fix ends as done only once it was asked; a suggested one may be
// refused or gone; an offered or ended one is left as it is, and a state
// that doesn't end a fix is refused (#826).
func TestOperatorFixEnd(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4"), fixOf(recovery.RunAgain, "#5")}, opNow)
	fixes := ownerFixes(t, db, "acme")
	offered, suggested := fixes["acme/app update_branch #4 offered"].ID, fixes["acme/app run_again #5 offered"].ID
	db.AskOperatorFix(ctx, suggested, operator.FixSuggested, "op", "x", opNow)
	for _, s := range []operator.FixState{operator.FixOffered, operator.FixAsked, operator.FixSuggested, "odd"} {
		if err := db.EndOperatorFix(ctx, suggested, s, "", opNow); err != ErrOperatorFixEnd {
			t.Errorf("end as %q: %v", s, err)
		}
	}
	if err := db.EndOperatorFix(ctx, offered, operator.FixDone, "x", opNow); err != nil {
		t.Fatal(err)
	}
	if err := db.EndOperatorFix(ctx, suggested, operator.FixDone, "x", opNow); err != nil {
		t.Fatal(err)
	}
	fixes = ownerFixes(t, db, "acme")
	if _, ok := fixes["acme/app update_branch #4 offered"]; !ok {
		t.Errorf("an offered fix ended: %v", fixes)
	}
	if _, ok := fixes["acme/app run_again #5 suggested"]; !ok {
		t.Errorf("a suggested fix was done without being asked: %v", fixes)
	}
	if err := db.EndOperatorFix(ctx, suggested, operator.FixRefused, "The branch is up to date", opNow); err != nil {
		t.Fatal(err)
	}
	if err := db.EndOperatorFix(ctx, suggested, operator.FixGone, "later", opNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f := ownerFixes(t, db, "acme")["acme/app run_again #5 refused"]; f.ID != suggested || f.Result != "The branch is up to date" || !f.Ended.Equal(opNow) {
		t.Errorf("refused fix %+v", f)
	}
}

// Deleting an owner's data deletes its fixes and leaves another owner's;
// ended fixes go 180 days after they ended, and a repository keeps at
// most its newest ended ones (#826).
func TestOperatorFixesGoWithOwnersDataAndAge(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	syncFixes(t, db, "acme/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4")}, opNow)
	syncFixes(t, db, "other/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4")}, opNow)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, opNow); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, opNow)
	if got := ownerFixes(t, db, "acme"); len(got) != 0 {
		t.Errorf("acme's fixes left: %v", got)
	}
	if got := ownerFixes(t, db, "other"); len(got) != 1 {
		t.Errorf("another owner's fixes: %v", got)
	}

	// Old: offered, then gone over 180 days ago. Kept: gone just within.
	old := opNow.Add(-KeepOperatorFixes - time.Hour)
	syncFixes(t, db, "other/web", []recovery.Candidate{fixOf(recovery.RunAgain, "#1")}, old)
	syncFixes(t, db, "other/web", nil, old)
	syncFixes(t, db, "other/web", []recovery.Candidate{fixOf(recovery.RunAgain, "#2")}, old)
	syncFixes(t, db, "other/web", nil, opNow.Add(-KeepOperatorFixes+time.Hour))
	got := ownerFixes(t, db, "other")
	if _, ok := got["other/web run_again #1 gone"]; !ok {
		t.Fatalf("before the clean-up: %v", got)
	}
	// Any sync does the clean-up's share.
	syncFixes(t, db, "other/app", []recovery.Candidate{fixOf(recovery.UpdateBranch, "#4")}, opNow)
	got = ownerFixes(t, db, "other")
	if _, ok := got["other/web run_again #1 gone"]; ok {
		t.Errorf("a fix gone over 180 days ago is kept: %v", got)
	}
	if _, ok := got["other/web run_again #2 gone"]; !ok {
		t.Errorf("a fix gone within 180 days went: %v", got)
	}

	// A stuck thing that comes and goes keeps only the newest ended fixes.
	if _, err := db.pool.Exec(ctx, `INSERT INTO operator_fixes (owner, repo, action, target, state, offered, seen, ended)
		SELECT 'other', 'other/busy', 'run_again', '#' || i, 'gone', $1::timestamptz, $1::timestamptz, $1::timestamptz + make_interval(secs => i)
		FROM generate_series(1, $2::int) AS i`, opNow, operatorFixesEndedMax+5); err != nil {
		t.Fatal(err)
	}
	syncFixes(t, db, "other/busy", nil, opNow.Add(time.Hour))
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM operator_fixes WHERE repo = 'other/busy'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != operatorFixesEndedMax {
		t.Errorf("other/busy keeps %d ended fixes, want %d", n, operatorFixesEndedMax)
	}
	var lost int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM operator_fixes WHERE repo = 'other/busy' AND target IN ('#1', '#5')`).Scan(&lost); err != nil || lost != 0 {
		t.Errorf("the oldest ended fixes are kept: %d %v", lost, err)
	}
}
