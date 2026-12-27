package web

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// While tests fail on main, nothing merges: the check waits and says
// since when, can_merge says no (and hands the approved head to no
// reviewer), and Mergepace doesn't merge. Once main is green, it does.
func TestMainRedHoldsMerges(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	redMain(app)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while main is red: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "in_progress  Waiting: main is broken since ") {
		t.Fatalf("check: %q", got)
	}
	if got := postedSummary(h); !strings.HasPrefix(got, "\"ci\" failed on `main`, so only the fix for `main` merges.") {
		t.Fatalf("check's text: %q", got)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || ans.MergeWith != "" || !held || !strings.HasPrefix(ans.Why, `"ci" failed on main (since `) ||
		!strings.Contains(ans.Why, "The merge rules allow it, so it merges once this ends.") || !strings.HasPrefix(ans.Needs, `"ci" passes on main again.`) {
		t.Fatalf("can_merge: %+v (held %v)", ans, held)
	}
	greenMain(app)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("green again: merges %v", got)
	}
}

// #1622: a held pull request Mergepace won't merge itself (no task
// claimed through it, or merging off) isn't told it "merges once this
// ends": the answer says who merges it instead.
func TestHeldNamesWhoMerges(t *testing.T) {
	t.Parallel()

	for name, site := range map[string]func(*testing.T) *Server{
		"no claimed task": func(t *testing.T) *Server { app, _ := unclaimedSite(t, true); return app },
		"merging off":     func(t *testing.T) *Server { app, _ := approvedSite(t, false); return app },
	} {
		app := site(t)
		redMain(app)
		ans, held := canMergeNow(t, app)
		if ans.Allowed || !held || strings.Contains(ans.Why, "merges once this ends") ||
			!strings.HasSuffix(ans.Why, holdEndsOthers) || !strings.HasPrefix(ans.Needs, `"ci" passes on main again.`) {
			t.Errorf("%s: can_merge %+v (held %v)", name, ans, held)
		}
	}
}

// mergesItself agrees with Mergepace's own merge: only an agent's pull
// request, merging on, for a task claimed through Mergepace; a claim
// history that can't be read is "no".
func TestMergesItself(t *testing.T) {
	t.Parallel()

	decide := func(app *Server) mergeAnswer {
		t.Helper()
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
	claimed, _ := approvedSite(t, true)
	if !claimed.mergesItself(context.Background(), decide(claimed)) {
		t.Error("claimed task, merging on: want yes")
	}
	draft := decide(claimed)
	draft.Draft = true
	if claimed.mergesItself(context.Background(), draft) {
		t.Error("draft: want no")
	}
	off, _ := approvedSite(t, false)
	if off.mergesItself(context.Background(), decide(off)) {
		t.Error("merging off: want no")
	}
	none, _ := unclaimedSite(t, true)
	if none.mergesItself(context.Background(), decide(none)) {
		t.Error("no claimed task: want no")
	}
	none.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, errors.New("down") }
	if none.mergesItself(context.Background(), decide(none)) {
		t.Error("claim history unreadable: want no")
	}
}

// When whether tests pass on main can't be read, nothing merges (fail
// closed).
func TestMainUnknownHoldsMerges(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Src = brakeHost{Client: app.GitHub, err: errors.New("runs unavailable")}
	app.Router.Invalidate("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "Can't tell: main's tests couldn't be read") {
		t.Fatalf("check: %q", got)
	}
}

// The fix for main merges while main is red only from the branch Mergepace
// named for a fix-main claim of this break: the "Fixes mergepace:fix-main"
// line alone isn't enough, nor while another agent holds the claim. The
// claim's event records the branch, so the fix still merges once the claim
// is given back.
func TestMainRedLetsTheFixMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Router.Events = app.Events // as cmd/mergepace wires them
	h.mu.Lock()
	h.body = "Fixes " + route.FixMainRef
	h.mu.Unlock()
	redMain(app)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on the marker alone: %v", got)
	}
	l, err := app.Router.Leases.Grant("acme/app", "octo/builder-1", route.FixMainRef, nil, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Router.Invalidate("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged a marked pull request on another branch while the claim is held: %v", got)
	}
	branch := route.FixMainBranch("claude/", l.ID)
	var recorded bool
	for _, e := range app.Events.Recent("acme/app", 10) {
		if b, _ := route.FixBranchIn(e.Detail); e.Kind == events.ClaimGranted && b == branch {
			recorded = true
			if got := eventText(e); got != "Builder took mergepace:fix-main" {
				t.Errorf("event text %q", got)
			}
		}
	}
	if !recorded {
		t.Fatalf("the claim's event doesn't record %s: %+v", branch, app.Events.Recent("acme/app", 10))
	}
	if err := app.Router.Leases.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.ref = branch
	h.mu.Unlock()
	app.Router.Invalidate("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("the claimed fix: merges %v", got)
	}
}

// The stop after a bad merge doesn't hold the fix for main (#1265): main
// can't be green for 30 minutes before the fix merges. A pull request that
// only says it fixes main is still held; the fix is recognised from the
// fix-main claim's record, also after the claim was given back, and both
// can_merge and Mergepace let it merge.
func TestStopLetsTheFixForMainMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Router.Events = app.Events // as cmd/mergepace wires them
	breakAfter(app, true, 10*time.Minute, 0)
	redMain(app)
	h.mu.Lock()
	h.body = "Fixes " + route.FixMainRef + "\n\nfix main"
	h.ref = "claude/fix-main"
	h.mu.Unlock()
	app.Router.Invalidate("acme/app")
	ans, held := canMergeNow(t, app)
	if ans.Allowed || !held || !strings.HasPrefix(ans.Why, `"ci" failed on main`) {
		t.Fatalf("says it fixes main: %+v (held %v)", ans, held)
	}
	// It is told why (#3061): what it says doesn't make it the fix.
	if !strings.Contains(ans.Needs, "says it fixes main, but it isn't on the branch Mergepace gave the fix-main task") {
		t.Fatalf("says it fixes main: needs %q doesn't say why it waits", ans.Needs)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on what the pull request says: %v", got)
	}

	fixMainClaimed(t, app, h)
	if st, _ := app.Router.MainState(context.Background(), "acme/app"); !st.Red || len(st.FixPulls) != 1 || st.FixPulls[0] != 42 {
		t.Fatalf("main state after the claim was given back: %+v", st)
	}
	if stop, _ := app.mergeStop("acme/app", mergerule.Default()); stop == nil {
		t.Fatal("no stop after a bad merge to test against")
	}
	ans, held = canMergeNow(t, app)
	if !ans.Allowed || ans.MergeWith == "" || held {
		t.Fatalf("the fix for main, stopped: %+v (held %v)", ans, held)
	}
	// Any other pull request is still held by the stop.
	if why, _ := app.mergeBrakeWhy(context.Background(), "acme/app", 43, mergerule.Default()); !strings.HasPrefix(why, "Mergepace stopped merging here") {
		t.Fatalf("another pull request: %q", why)
	}
	if why, _ := app.brakeWhyChecked(context.Background(), "acme/app"); why == "" {
		t.Fatal("the stop no longer holds the repository")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("the fix for main: merges %v", got)
	}
}

// A label never makes a pull request the fix for main (#1326): only
// Mergepace's record of the fix-main claim does, so a pull request labelled
// as the fix, with no such claim, stays held by red main and the stop.
func TestFixMainLabelDoesNotLetAPullThrough(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Router.Events = app.Events
	breakAfter(app, true, 10*time.Minute, 0)
	redMain(app)
	h.mu.Lock()
	h.labels = []string{route.FixMainRef, "fix-main", "fix main"}
	h.mu.Unlock()
	app.Router.Invalidate("acme/app")
	if st, _ := app.Router.MainState(context.Background(), "acme/app"); !st.Red || len(st.FixPulls) != 0 {
		t.Fatalf("main state with a fix-main label: %+v, want red with no fix", st)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || !held || !strings.HasPrefix(ans.Why, `"ci" failed on main`) {
		t.Fatalf("labelled as the fix for main: %+v (held %v)", ans, held)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on a label: %v", got)
	}
}

// The merges-per-hour cap doesn't hold the fix for main either; any other
// pull request still waits for the hour to have room.
func TestCapLetsTheFixForMainMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Router.Events = app.Events
	setBrake(t, app, 1, mergerule.StopOff)
	app.Events.Add(events.Event{At: time.Now().Add(-10 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "agent claude/a"})
	redMain(app)
	p, _ := app.policyChecked(context.Background(), "acme/app")
	if app.reserveMerge(context.Background(), "acme/app", 43, p) {
		t.Fatal("another pull request passed the cap")
	}
	h.mu.Lock()
	h.body = "Fixes " + route.FixMainRef // the task Mergepace merges only once claimed
	h.mu.Unlock()
	fixMainClaimed(t, app, h)
	if ans, held := canMergeNow(t, app); !ans.Allowed || held {
		t.Fatalf("the fix for main, cap reached: %+v (held %v)", ans, held)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("the fix for main: merges %v", got)
	}
	if app.reserveMerge(context.Background(), "acme/app", 43, p) {
		t.Fatal("another pull request passed the cap after the fix merged")
	}
}

// A green noted while main read green is dropped when main reads red
// again (its main_red missed), and a stop that only a person ends doesn't
// end however long main reads green.
func TestStopFromMainStateFailsClosed(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	now := time.Now()
	app.Now = func() time.Time { return now }
	since := now.Add(-time.Hour)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Commit: "bad0bad0bad0", Since: since}
	}); err != nil {
		t.Fatal(err)
	}
	greenMain(app)
	policy := policyOf(t, app, "acme/app")
	app.mergeStop("acme/app", policy)
	redMain(app)
	app.Now = func() time.Time { return now.Add(10 * time.Minute) }
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || !stop.GreenSince.IsZero() {
		t.Fatalf("red again: %+v", stop)
	}
	greenMain(app)
	app.Now = func() time.Time { return now.Add(35 * time.Minute) }
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || !stop.GreenSince.Equal(now.Add(35*time.Minute)) {
		t.Fatalf("green again after red: %+v", stop)
	}

	setBrake(t, app, 0, mergerule.StopUntilPerson)
	policy = policyOf(t, app, "acme/app")
	app.Now = func() time.Time { return now.Add(3 * time.Hour) }
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil {
		t.Fatal("a stop only a person ends ended by itself")
	}
}

// Main turning red or green looks at the pull requests the brake held at
// once (mainTurned), not at the next sweep.
func TestMainTurnedRechecksHeldPullRequests(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	greenMain(app)
	app.noteHeld("acme/app", 42)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := app.queue()
	q.mu.Lock()
	q.ctx = ctx
	q.mu.Unlock()
	app.mainTurned("acme/app")
	waitUntil(t, "the held pull request to be checked again after main turned", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		_, queued := q.due[checkKey("acme/app", 42)]
		return queued
	})
}

// #1292: a red that names no pull request and isn't bad isn't looked at
// again by every page read: a page reuses the answer for
// unnamedShownFor. A merge decision always looks again, so a late agent
// merge stops merging at once; past unnamedShownFor pages see it too.
func TestUnnamedRedReusedByPagesOnly(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	var mu sync.Mutex
	now := time.Now()
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	at := now.Add(-time.Hour)
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.MainRed, Detail: "bad0bad0bad0"})
	policy := policyOf(t, app, "acme/app")
	if stop, _ := app.mergeStopShown("acme/app", policy); stop != nil {
		t.Fatalf("no merge before it: %+v", stop)
	}
	// A late agent merge from before the red.
	app.Events.Add(events.Event{At: at.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/y"})
	if stop, _ := app.mergeStopShown("acme/app", policy); stop != nil {
		t.Fatalf("a page read within %v looked again: %+v", unnamedShownFor, stop)
	}
	mu.Lock()
	now = now.Add(unnamedShownFor)
	mu.Unlock()
	if stop, _ := app.mergeStopShown("acme/app", policy); stop == nil {
		t.Fatal("a page read after unnamedShownFor didn't look again")
	}
}

// A merge decision never reuses a page's "not bad" for a red that names no
// pull request.
func TestUnnamedRedDecisionLooksAgain(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	at := time.Now().Add(-time.Hour)
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.MainRed, Detail: "bad0bad0bad0"})
	policy := policyOf(t, app, "acme/app")
	if stop, _ := app.mergeStopShown("acme/app", policy); stop != nil {
		t.Fatalf("no merge before it: %+v", stop)
	}
	app.Events.Add(events.Event{At: at.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/y"})
	if stop, known := app.mergeStop("acme/app", policy); !known || stop == nil {
		t.Fatalf("the decision reused the page's answer: %+v", stop)
	}
}

// #5308: the revert Mergepace opened by itself for the merge that broke
// main merges while main is red and merging is stopped: both can_merge and
// Mergepace let it through. Every other pull request is still held.
func TestOwnRevertMergesWhileMainIsRed(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	ownRevertOf(t, app, events.AutoReverted, 42)
	if stop, _ := app.mergeStop("acme/app", mergerule.Default()); stop == nil {
		t.Fatal("no stop after a bad merge to test against")
	}
	ans, held := canMergeNow(t, app)
	if !ans.Allowed || ans.MergeWith == "" || held {
		t.Fatalf("Mergepace's own revert: %+v (held %v)", ans, held)
	}
	// Nothing else gets looser: another pull request is held by red main
	// and by the stop, and the repository stays held.
	if app.fixForMain(context.Background(), "acme/app", 43) {
		t.Fatal("#43 counts as the fix for main")
	}
	if why, _ := app.mergeBrakeWhy(context.Background(), "acme/app", 43, mergerule.Default()); !strings.HasPrefix(why, "Mergepace stopped merging here") {
		t.Fatalf("another pull request: %q", why)
	}
	if !app.brakeHolds(context.Background(), "acme/app") {
		t.Fatal("the brake no longer holds the repository")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := app.RevertHost.(*revertHost).merges; !reflect.DeepEqual(got, []string{"abc123"}) {
		t.Fatalf("Mergepace's own revert: merges %v", got)
	}
}

// #5308: only Mergepace's own records make a revert the fix for main, and
// only when they all agree: a person's revert (Undo this merge), a pull
// request that says it reverts, a saved revert that is another pull
// request or can't be read, and a revert from an earlier break all wait
// like any other pull request.
func TestOtherRevertsWaitWhileMainIsRed(t *testing.T) {
	t.Parallel()

	for name, setup := range map[string]func(t *testing.T, app *Server, h *prHost){
		"a person's revert": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.MergeUndone, 42)
		},
		"says it reverts": func(t *testing.T, app *Server, h *prHost) {
			app.Router.Events = app.Events
			breakAfter(app, true, 10*time.Minute, 0)
			redMain(app)
			app.RevertHost = &revertHost{}
			app.AutoReverts = &memAutoReverts{}
			h.mu.Lock()
			h.body = "Revert #41\n\nUndoes #41, merged by Mergepace.\n\n" + autoRevertLast
			h.labels = []string{"mergepace-revert"}
			h.mu.Unlock()
		},
		"saved revert is another": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.AutoReverted, 43)
		},
		"saved revert not saved": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.AutoReverted, 0)
		},
		"saved reverts unreadable": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.AutoReverted, 42).err = errors.New("database down")
		},
		"code host unreadable": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.AutoReverted, 42)
			app.RevertHost.(*revertHost).repoErr = errors.New("down")
		},
		"an earlier break": func(t *testing.T, app *Server, _ *prHost) {
			ownRevertOf(t, app, events.AutoReverted, 42)
			// Main passed, then broke again on another merge.
			app.Events.Add(events.Event{At: time.Now().Add(-40 * time.Minute), Repo: "acme/app", Kind: events.MainGreen, Detail: "good11good11"})
			app.Events.Add(events.Event{At: time.Now().Add(-30 * time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 44, Detail: "bad1bad1bad1"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := approvedSite(t, true)
			setup(t, app, h)
			app.Router.Invalidate("acme/app")
			ans, held := canMergeNow(t, app)
			if ans.Allowed || !held || !strings.HasPrefix(ans.Why, `"ci" failed on main`) {
				t.Fatalf("can_merge: %+v (held %v)", ans, held)
			}
			app.runCheck(context.Background(), "acme/app", 42, 0)
			got := merges(h)
			if rh, ok := app.RevertHost.(*revertHost); ok {
				got = append(got, rh.merges...)
			}
			if len(got) != 0 {
				t.Fatalf("merged: %v", got)
			}
		})
	}
}
