package web

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// A reviewer start for the head counts for Stuck now even when the event
// log has no hand-out for it (dropped from memory, or made before the
// deploy): no review_not_started (#761, item 8). A refused start doesn't.
func TestStuckReviewerStartedByHead(t *testing.T) {
	t.Parallel()

	now := time.Now()
	st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}
	for name, c := range map[string]struct {
		start launcher.Start
		want  string
	}{
		"started":           {launcher.Start{ID: "s-00000000c1", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 2, Head: "abc123", Result: launcher.ResultSent}, stuck.ReviewWaiting},
		"refused":           {launcher.Start{ID: "s-00000000c2", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 2, Head: "abc123", Result: launcher.ResultFailed}, stuck.ReviewNotStarted},
		"an older head":     {launcher.Start{ID: "s-00000000c3", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 2, Head: "old999", Result: launcher.ResultSent}, stuck.ReviewNotStarted},
		"a builder's start": {launcher.Start{ID: "s-00000000c4", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "ci_failing", PR: 2, Head: "abc123", Result: launcher.ResultSent}, stuck.ReviewNotStarted},
	} {
		app, _ := boardServer(t)
		c.start.At = now.Add(-3 * time.Hour)
		reviews := launcher.Launcher{ID: "l-1", Repo: "acme/app", Role: launcher.RoleReviewer}
		app.Launch.Store = headStartsLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{"l-1": reviews}, starts: []launcher.Start{c.start}}}
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Needs: "A reviewer agent approves (0 so far)."}})
		app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.CIPassed, PR: 2})
		items := app.stuckNow(context.Background(), "acme/app", st, nil)
		if len(items) != 1 || items[0].Kind != c.want {
			t.Errorf("%s: got %+v, want %s", name, items, c.want)
		}
	}
}

// A pull request whose tests fail shows as failing_not_fixed only while no
// agent is on it: none holds its task or runs for it, and the builder
// started for its head, if any, started 20 minutes ago or more (#965).
func TestStuckFailingNobodyOn(t *testing.T) {
	t.Parallel()

	now := time.Now()
	fixer := launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "ci_failing", PR: 2, Head: "abc123", Result: launcher.ResultSent}
	for name, c := range map[string]struct {
		claim   string             // a task an agent holds
		running route.RunningAgent // an agent working now
		start   *launcher.Start
		startAt time.Duration // how long ago start was made
		want    string        // the kind for PR #2, "" for none
		why     string        // part of its Why
	}{
		"nobody":                       {want: stuck.FailingNotFixed, why: "for 2 h 40 min. No agent has tried yet. Nobody is on it now."},
		"its issue is claimed":         {claim: "#7"},
		"its branch is claimed":        {claim: "claude/7-fix"},
		"another task is claimed":      {claim: "#8", want: stuck.FailingNotFixed},
		"a fixer run is going":         {running: route.RunningAgent{Name: "s-00000000f1", Role: "fixer", PR: 2, State: "starting"}},
		"a reviewer run doesn't count": {running: route.RunningAgent{Name: "s-00000000f2", Role: "reviewer", PR: 2, State: "working"}, want: stuck.FailingNotFixed},
		"its fixer just started":       {start: &fixer, startAt: 10 * time.Minute},
		"its fixer stopped":            {start: &fixer, startAt: 155 * time.Minute, want: stuck.FailingNotFixed, why: "An agent last tried 2 h 35 min ago and stopped without a fix"},
		"a fixer for an older head": {start: func() *launcher.Start { s := fixer; s.Head = "old999"; return &s }(), startAt: 10 * time.Minute,
			want: stuck.FailingNotFixed, why: "Nobody is on it now."},
	} {
		app, _ := boardServer(t)
		var starts []launcher.Start
		if c.start != nil {
			st := *c.start
			st.At = now.Add(-c.startAt)
			starts = append(starts, st)
		}
		app.Launch.Store = headStartsLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: starts}}
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "failing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}})
		app.Events.Add(events.Event{At: now.Add(-3 * time.Hour), Repo: "acme/app", Kind: events.PROpened, PR: 2, Task: "#7", Detail: "agent claude/7-fix"})
		app.Events.Add(events.Event{At: now.Add(-160 * time.Minute), Repo: "acme/app", Kind: events.CIFailed, PR: 2})
		if c.claim != "" {
			app.Router.Leases.Grant("acme/app", "octo/b1", c.claim, nil, time.Hour, now)
		}
		st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2, Branch: "claude/7-fix"}}}
		if c.running.Name != "" {
			st.Running = []route.RunningAgent{c.running}
		}
		var got []stuck.Item
		for _, it := range app.stuckNow(context.Background(), "acme/app", st, nil) {
			if it.Ref == "PR #2" {
				got = append(got, it)
			}
		}
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: got %+v, want nothing", name, got)
		case c.want != "" && (len(got) != 1 || got[0].Kind != c.want || !strings.Contains(got[0].Why, c.why) || got[0].Fix == ""):
			t.Errorf("%s: got %+v, want %s with %q", name, got, c.want, c.why)
		}
	}
}

// A failing pull request that isn't a draft gets FailedEarly from the git
// host's runs and jobs; a draft or a passing one isn't asked.
func TestStuckPRsFailedEarly(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	var mu sync.Mutex
	asked := 0
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			mu.Lock()
			asked++
			mu.Unlock()
			io.WriteString(w, `{"workflow_runs":[
				{"id":2,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"},
				{"id":1,"status":"completed","conclusion":"failure","created_at":"2026-11-06T08:00:00Z"}]}`)
		case strings.Contains(r.URL.Path, "/actions/runs/"):
			io.WriteString(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
		default:
			h.serve(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}
	run := func(ci string, draft bool) []stuck.Item {
		h.mu.Lock()
		h.ci, h.draft = ci, draft
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		app.keepAnswer(ans)
		return app.stuckNow(context.Background(), "acme/app", inFlight, nil)
	}
	has := func(items []stuck.Item) bool {
		for _, it := range items {
			if it.Kind == stuck.CINotStarted {
				return true
			}
		}
		return false
	}
	if items := run("success", false); has(items) || asked != 0 {
		t.Fatalf("passing: %+v, asked %d runs, want none", items, asked)
	}
	// Stuck reads the open pull requests' times from the router's snapshot
	// (#4285); in the page it is warm, as the status it is given came from it.
	app.Router.OpenPulls(context.Background(), "acme/app")
	app.Router.WaitReads()
	mu.Lock()
	asked = 0
	mu.Unlock()
	if items := run("failure", true); has(items) || asked != 0 {
		t.Fatalf("draft: %+v, asked %d runs, want none", items, asked)
	}
	if items := run("failure", false); !has(items) || asked == 0 {
		t.Fatalf("failing: %+v, asked %d, want a ci_not_started item", items, asked)
	}
}

// #852: main red only because its CI runner was lost shows one main_red
// item on Stuck whose fix is a re-run, with the run's link, or the run's
// number when there is no link.
func TestStuckMainRunnerLost(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	for _, tc := range []struct {
		repo string
		lost route.LostRun
		want string
	}{
		{"acme/lost-link", route.LostRun{ID: 42, Name: "ci", Link: "https://github.com/acme/lost-link/actions/runs/42"}, stuck.RunnerLostFix + " https://github.com/acme/lost-link/actions/runs/42"},
		{"acme/lost-nolink", route.LostRun{ID: 43, Name: "ci"}, stuck.RunnerLostFix + " run 43"},
	} {
		lost := tc.lost
		st := route.Status{Repo: tc.repo, At: now.Add(-time.Hour), MainRed: true, MainRunnerLost: &lost}
		items := app.stuckNow(context.Background(), tc.repo, st, nil)
		if len(items) != 1 || items[0].Kind != stuck.MainRed || items[0].Fix != tc.want ||
			!strings.Contains(items[0].Why, "runner was lost") {
			t.Fatalf("%s: stuck %+v; want one main_red item with fix %q", tc.repo, items, tc.want)
		}
		// Green again: nothing stuck, and the tracker forgets the repo.
		if items := app.stuckNow(context.Background(), tc.repo, route.Status{Repo: tc.repo, At: now}, nil); len(items) != 0 {
			t.Fatalf("%s: green main still stuck: %+v", tc.repo, items)
		}
	}
}

// A stopped head counts from when Mergepace first saw it stopped, not from
// the merge check's latest verdict change, and its item links the pull
// request's Checks (#966).
func TestStuckCIStoppedSinceFirstSeen(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	stopped := now.Add(-2 * time.Hour)
	ans := mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: github.ChecksStopped, ciStoppedAt: stopped,
		Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}}
	app.keepAnswer(ans)
	// A later verdict change on the merge check.
	app.Events.Add(events.Event{At: now.Add(-40 * time.Minute), Repo: "acme/app", Kind: events.MergeCheck, PR: 2, Detail: "in_progress"})
	st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}
	items := app.stuckNow(context.Background(), "acme/app", st, nil)
	if len(items) != 1 || items[0].Kind != stuck.CIStopped || !items[0].Since.Equal(stopped) {
		t.Fatalf("got %+v, want ci_stopped since %v", items, stopped)
	}
	if want := "https://github.com/acme/app/pull/2/checks"; !strings.HasSuffix(items[0].Fix, " "+want) {
		t.Errorf("fix = %q, want it to end with the Checks link", items[0].Fix)
	}
	if lines := stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", items); lines[0].URL != "https://github.com/acme/app/pull/2/checks" {
		t.Errorf("row link = %q, want the pull request's Checks", lines[0].URL)
	}
}

// End to end (#1201): a real dispatcher run held because the builder
// started for a review never called in, then the board's stuck list, whose
// fix names that pull request.
func TestStuckNowNamesTheSilentFixersPR(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges),
		PR: 9, ReviewID: "r1", Task: "#3", At: time.Now().Add(-3 * time.Hour)})
	db.mu.Unlock()
	fake := &launcher.Fake{KindName: "pasted", Pasted: true}
	kinds := new(launcher.Registry)
	kinds.Register(fake)
	runner := &dispatch.Runner{
		RepoFacts: func(_ context.Context, repo string) (dispatch.RepoFacts, error) {
			return dispatch.RepoFacts{Repo: repo, ChangesRequested: []dispatch.ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}}, nil
		},
		Store: pausedRunStore{db}, Kinds: kinds, Sealer: app.Launch.Sealer,
	}
	if err := runner.Run(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.Calls()); n != 0 {
		t.Fatalf("%d starts, want none (the last builder never called in)", n)
	}
	app.Launch.Held = runner.Held
	// Seen once it has lasted long enough to count as stuck.
	later := time.Now().Add(stuck.HeldAfter + time.Minute)
	app.Now = func() time.Time { return later }
	items := app.stuckNow(context.Background(), "acme/app", route.Status{Repo: "acme/app", At: later}, nil)
	var fix string
	for _, it := range items {
		if strings.Contains(it.Why, "never called Mergepace") {
			fix = it.Fix
		}
	}
	if !strings.Contains(fix, "fix #9 yourself") {
		t.Fatalf("stuck %+v; want the silent builder's item, its fix naming #9", items)
	}
}

// #1517: while everything is paused, a pull request that could merge says
// the pause is why and points to Resume, not to "Mergepace merges" or the
// app's permissions, and the pace reason says no agent starts. With only
// starts paused, merges go on: its usual fix stays.
func TestStuckWhilePaused(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 42, Detail: "success"})
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.Allowed {
		t.Fatalf("decision: %+v %v, want allowed", ans, err)
	}
	app.keepAnswer(ans)
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}
	merge := func() stuck.Item {
		t.Helper()
		items := app.stuckNow(context.Background(), "acme/app", inFlight, nil)
		if len(items) != 1 || items[0].Kind != stuck.ApprovedNotMerged {
			t.Fatalf("items: %+v, want approved_not_merged", items)
		}
		return items[0]
	}
	const onTime = "pull requests are merging on time, so one more agent can work"
	pace := func() string { return app.pacePaused("acme/app", route.Status{PaceReason: onTime}).PaceReason }

	// No agent claimed a task here, so Mergepace doesn't merge it itself (#1683).
	if it := merge(); it.Fix != stuck.OthersMergeFix(hostName) || app.pauseNow("acme/app") != stuck.PauseNone || pace() != onTime {
		t.Fatalf("not paused: %+v, pace %q", it, pace())
	}

	update := func(f func(st *settings.Settings)) {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", f); err != nil {
			t.Fatal(err)
		}
	}
	update(func(st *settings.Settings) { st.StartsPaused = true })
	if it := merge(); it.Fix != stuck.OthersMergeFix(hostName) || app.pauseNow("acme/app") != stuck.PauseStarts {
		t.Fatalf("starts paused: %+v", it)
	}
	if got := pace(); got == onTime || !strings.Contains(got, "paused") {
		t.Fatalf("starts paused: pace %q", got)
	}
	// The target is 0 too, so "starts no agents" never sits next to "target 3".
	if got := app.pacePaused("acme/app", route.Status{Target: 3, PaceReason: onTime}); got.Target != 0 {
		t.Fatalf("starts paused: target %d, want 0", got.Target)
	}

	update(func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: now.Add(-time.Hour)} })
	items := app.stuckNow(context.Background(), "acme/app", inFlight, nil)
	if len(items) != 1 || items[0].Kind != stuck.PausedWork || items[0].Fix != stuck.ResumeFix || !slices.Equal(items[0].Refs, []string{"PR #42"}) {
		t.Fatalf("everything paused: %+v", items)
	}
	if app.pauseNow("acme/app") != stuck.PauseAll {
		t.Fatalf("pauseNow: %q", app.pauseNow("acme/app"))
	}
	if got := pace(); got == onTime || !strings.Contains(got, "paused") {
		t.Fatalf("everything paused: pace %q", got)
	}
}

// With its kept decision, an agent's pull request with a merge conflict is
// listed; when that decision is lost (a restart, its head unchanged), the
// merge check is asked to decide it again, and once it has, it is listed
// again. A person's pull request stays out; an agent's isn't read as a
// person's after a restart (no opened event left in the log).
func TestStuckConflictListed(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.keepAnswer(conflictedAnswer())
	p, ok := conflictStuck(t, app, nil)
	if !ok || !p.Conflict.Equal(dispatchNow.Add(-time.Hour)) || p.Base != "main" {
		t.Fatalf("with its kept decision: %+v (listed %v)", p, ok)
	}
	items := stuck.Find(stuck.Facts{Now: dispatchNow, Repo: "acme/app", PRs: []stuck.PR{p}, MainTests: stuck.TestsPassing, Starting: true})
	if len(items) == 0 || items[0].Kind != stuck.MergeConflict {
		t.Fatalf("items %+v, want merge_conflict", items)
	}

	// A person's pull request stays out.
	person := []events.Event{{Repo: "acme/app", Kind: events.PROpened, PR: 1, At: dispatchNow.Add(-2 * time.Hour), Detail: "person feature/x"}}
	if _, ok := conflictStuck(t, app, person); ok {
		t.Fatal("a person's pull request is listed")
	}

	// The kept decision is lost.
	app = newDispatchHost(t).app
	app.App = &ghapp.App{} // the merge check runs
	if _, ok := conflictStuck(t, app, nil); ok {
		t.Fatal("listed with no decision at all")
	}
	if !app.checkWaiting("acme/app", 1) {
		t.Fatal("the merge check wasn't asked to decide the pull request again")
	}
	app.keepAnswer(conflictedAnswer()) // the check decided it
	if p, ok := conflictStuck(t, app, nil); !ok || p.Conflict.IsZero() {
		t.Fatalf("after the check decided it again: %+v (listed %v)", p, ok)
	}
}

// The one builder started for a conflicted head that left without a push
// (no agent on the pull request now) is reported, so the item says no
// builder will come; one still on its way isn't.
func TestStuckConflictFixerLeft(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.keepAnswer(conflictedAnswer())
	started := dispatchNow.Add(-50 * time.Minute)
	fake := &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: []launcher.Start{{Repo: "acme/app", ID: "s-1", Role: launcher.RoleBuilder,
		Rule: string(dispatch.RuleConflict), PR: 1, Head: "h1", At: started, CalledIn: started.Add(time.Minute), Result: launcher.ResultSent}}}
	app.Launch.Store = endlessHeadStarts{fake} // finds starts by head, as *store.DB
	p, ok := conflictStuck(t, app, nil)
	if !ok || !p.ConflictFixerLeft.Equal(started) {
		t.Fatalf("fixer left: %+v (listed %v)", p, ok)
	}
	items := stuck.Find(stuck.Facts{Now: dispatchNow, Repo: "acme/app", PRs: []stuck.PR{p}, MainTests: stuck.TestsPassing, Starting: true})
	if len(items) == 0 || !strings.Contains(items[0].Fix, "No agent will be started for this commit: merge main into the branch, or close the pull request so its task is handed out again.") {
		t.Fatalf("items %+v", items)
	}
	// The builder still holds the pull request's branch as its claim: it
	// is on it, so nothing is said yet.
	if _, err := h.leases.Grant("acme/app", "builder-1", "agent/x", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	if p, _ := conflictStuck(t, app, nil); !p.ConflictFixerLeft.IsZero() {
		t.Fatalf("a builder on the pull request counts as left: %+v", p)
	}
}

// A task issue waiting for an answer is a needs_answer item of Stuck now,
// read through the task source, when the tasks could be read (#504).
func TestStuckNeedsAnswer(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	since := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	app.Router.TaskSources = []route.TaskSource{askedSource{list: []route.Question{{Ref: "#448", At: since}}}}
	items := app.stuckNow(context.Background(), "acme/app", route.Status{}, &route.Queue{})
	if len(items) != 1 || items[0].Kind != stuck.NeedsAnswer || items[0].Ref != "#448" || !items[0].Since.Equal(since) {
		t.Fatalf("got %+v, want one needs_answer for #448", items)
	}
	if want := stuck.AskedFix("needs-answer"); items[0].Fix != want {
		t.Errorf("fix %q, want %q", items[0].Fix, want)
	}
}
