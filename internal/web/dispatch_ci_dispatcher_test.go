package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// Merge rules don't change: a head whose only failure is another app's
// check that isn't required still reads as failing CI (#1365).
func TestOtherAppStillFailsMergeRules(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.extra["/repos/acme/app/commits/h1/check-runs"] = `{"total_count":1,"check_runs":[{"name":"Cloudflare Pages","status":"completed","conclusion":"failure","app":{"id":7,"slug":"cloudflare-workers-and-pages","name":"Cloudflare Pages"}}]}`
	})
	client := h.app.Router.Src.(*github.Client)
	state, err := client.CommitChecks(context.Background(), "acme", "app", "h1", CheckName, 0)
	if err != nil || state != github.ChecksFailing {
		t.Fatalf("CI %q, %v; want failing", state, err)
	}
}

// #910 review: heads the dispatcher won't start a fixer for don't use up
// the reads. With more than dispatchCIRereads failing heads whose first
// ones already had a fixer (for that head, however long ago, or a fixing
// builder still running for the pull request), a later head is still read
// and gets one; the dispatcher starts it.
func TestRepoFactsCIFailingReadSkipsStarted(t *testing.T) {
	t.Parallel()

	n := dispatchCIRereads + 2
	h := failingHeads(t, n)
	var starts []launcher.Start
	for i := 1; i < n; i++ {
		st := launcher.Start{Repo: "acme/app", ID: fmt.Sprintf("s-%d", i), Role: launcher.RoleBuilder, Rule: string(dispatch.RuleCIFailing), PR: i, Head: fmt.Sprintf("h%d", i), At: dispatchNow.Add(-2 * 24 * time.Hour), ClaimGranted: true}
		if i == 1 {
			// A builder for the review's changes, called in a minute ago.
			st.Rule, st.Head, st.At, st.CalledIn = string(dispatch.RuleChanges), "", dispatchNow.Add(-time.Hour), dispatchNow.Add(-time.Minute)
		}
		starts = append(starts, st)
		if i > 1 { // tried CIFailingTries times
			st.ID += "b"
			starts = append(starts, st)
		}
	}
	db := headStartsLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: starts}}
	h.app.Launch.Store = db
	f := h.facts(t)
	if len(f.CIFailing) != n || h.read("ci") != 2 {
		// The fixer's head: its check runs, and its job attempts to name
		// the failing jobs and tests (#6640).
		t.Fatalf("%d listed, %d CI reads; want %d, 2", len(f.CIFailing), h.read("ci"), n)
	}
	var known []dispatch.Start
	for _, st := range starts {
		known = append(known, dispatch.Start{ID: st.ID, Role: dispatch.Role(st.Role), Rule: dispatch.Rule(st.Rule), PR: st.PR, Head: st.Head, At: st.At, CalledIn: !st.CalledIn.IsZero(), LastSeen: st.CalledIn, ClaimGranted: st.ClaimGranted})
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 10, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}, Starts: known}})
	var fixed []int
	for _, s := range d.Starts {
		if s.Rule == dispatch.RuleCIFailing {
			fixed = append(fixed, s.PR)
		}
	}
	if !slices.Equal(fixed, []int{n}) {
		t.Fatalf("fixers for %v, want [%d]; held %+v", fixed, n, d.Held)
	}

	// The same starts, once the changes builder stopped calling in: #1 is
	// read (it passed since) and leaves the list; #n is read and stays.
	h = failingHeads(t, n)
	h.set(func() { h.ci["h1"] = "success" })
	starts[0].CalledIn = dispatchNow.Add(-time.Hour)
	h.app.Launch.Store = headStartsLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: starts}}
	f = h.facts(t)
	if len(f.CIFailing) != n-1 || f.CIFailing[0].PR != 2 || h.read("ci") != 3 {
		// #1 and #n's check runs, and #n's job attempts (#6640).
		t.Fatalf("ended builder: %+v, %d CI reads, want 3", f.CIFailing, h.read("ci"))
	}
}

// #910 review: a head that can't be read, or comes after dispatchCIRereads
// reads, leaves the list (no fixer this run), except a fix-main pull
// request: it stays listed, so its "isn't moving" hold keeps its date
// (#740), and its fixer may start from the kept decision, as before.
func TestRepoFactsCIFailingReadKeepsFixMain(t *testing.T) {
	t.Parallel()

	// Over the cap: the first heads all passed since.
	n := dispatchCIRereads + 2
	h := failingHeads(t, n)
	h.set(func() {
		for i := 1; i < n; i++ {
			h.ci[fmt.Sprintf("h%d", i)] = "success"
		}
	})
	f := h.facts(t)
	if len(f.CIFailing) != 0 || h.read("ci") != dispatchCIRereads {
		t.Fatalf("over the cap: %+v, %d CI reads; want none, %d", f.CIFailing, h.read("ci"), dispatchCIRereads)
	}

	// Main red, its fix's CI can't be read: still listed. Main's failures
	// aren't known, so the other pull request's failure counts as its own
	// (#4738): its CI is read again before a fixer is started, and it
	// passed since, so it leaves the list.
	h = newDispatchHost(t)
	h.people = true
	fix := fixMainOnClaim(h, 1, "h1")
	h.set(func() {
		h.pulls = []string{fix, agentPull(2, "h2", -time.Hour)}
		h.bodies[1] = "Fixes mergepace:fix-main"
		h.bodies[2] = "Closes #102"
		h.red = true
		h.failing["ci"] = true
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksFailing, mergerule.ReviewerAgent, false))
	// The router's snapshot, read first: with its events (the fix-main
	// claim's record) it reads the heads' checks for its own counts.
	if _, err := h.app.Router.MainState(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	before := h.read("ci")
	f = h.facts(t)
	if len(f.CIFailing) != 1 || !f.CIFailing[0].FixMain || h.read("ci")-before <= githubtest.Attempts {
		t.Fatalf("red main, unread fix: %+v, %d CI reads; want the fix listed, 1 failed read (%d attempts) and the other pull request read", f.CIFailing, h.read("ci")-before, githubtest.Attempts)
	}
}

// Stopped CI first seen counts from now, even when an older merge check
// "failure" (CI failing earlier on the same head) is in the events: that
// event doesn't say why the check failed, so it can't date the stop.
func TestCIStoppedFirstSeenIgnoresOlderFailure(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	clock := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return clock }
	failed := clock.Add(-3 * time.Hour)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PROpened, PR: 42, At: failed.Add(-time.Hour)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MergeCheck, PR: 42, Detail: "failure", At: failed})
	decide := func() mergeAnswer {
		t.Helper()
		h.mu.Lock()
		h.ci = "cancelled"
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
	if ans := decide(); !ans.ciStoppedAt.Equal(clock) {
		t.Fatalf("first seen stopped: since %v, want now (%v), not the older failure (%v)", ans.ciStoppedAt, clock, failed)
	}
	first := clock
	clock = clock.Add(time.Hour)
	if ans := decide(); !ans.ciStoppedAt.Equal(first) {
		t.Fatalf("an hour later: since %v, want when first seen (%v)", ans.ciStoppedAt, first)
	}
}

// #870: a test job still running plus Mergepace's own merge rules check
// marked failing is CI pending, not failing: no builder is started to fix
// it. Here the app isn't known (no GitHub App set), so the own check is
// left out by its name.
func TestRepoFactsOwnCheckNeverFailsCI(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "x", -time.Hour)}
		h.bodies[1] = "Closes #11"
		h.extra["/repos/acme/app/commits/x/check-runs"] = `{"total_count":2,"check_runs":[
			{"name":"test","status":"in_progress","started_at":"` + dts(-time.Minute) + `","app":{"id":15368}},
			{"name":"` + CheckName + `","status":"completed","conclusion":"failure","app":{"id":5556814}}]}`
		h.extra["/repos/acme/app/commits/x/status"] = `{"state":"pending","total_count":0}`
		h.extra["/repos/acme/app/commits/x"] = `{"sha":"x","author":{"login":"alex"},"committer":{"login":"alex"}}`
		h.extra["/repos/acme/app/pulls/1/commits"] = `[{"sha":"x","author":{"login":"alex"},"committer":{"login":"alex"}}]`
	})
	f := h.facts(t)
	if len(f.CIFailing) != 0 {
		t.Fatalf("CI failing: %+v", f.CIFailing)
	}
	ans, _, ok := h.app.keptDecision("acme/app", 1)
	if !ok || ans.CI != github.ChecksPending {
		t.Fatalf("kept decision: ok %v, %+v", ok, ans)
	}
}

// #956: the reviewer worker's work check doesn't use CIFailing, so it makes
// no CI reads; the dispatcher's RepoFacts does.
func TestRepoFactsWithoutCIReread(t *testing.T) {
	t.Parallel()

	h := failingHeads(t, 2)
	f, err := h.app.repoFacts(context.Background(), "acme/app", false)
	if err != nil {
		t.Fatal(err)
	}
	runs := h.read("runs") // other facts (the CI hold) may read runs; the re-read adds more
	if h.read("ci") != 0 || len(f.CIFailing) != 2 {
		t.Fatalf("%d CI reads, %d listed; want 0, 2", h.read("ci"), len(f.CIFailing))
	}
	if _, err := h.app.RepoFacts(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if h.read("ci") == 0 || h.read("runs") <= runs {
		t.Fatalf("the dispatcher's facts didn't read CI again: %d CI reads, runs %d → %d", h.read("ci"), runs, h.read("runs"))
	}
}

// #957: main red only because CI lost its runner starts no fixer, and the
// held reason says to re-run the run.
func TestRepoFactsMainRunnerLostStartsNoFixer(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.red = true
		h.extra["/repos/acme/app/actions/runs/1/jobs"] = lostJobs
	})
	f := h.facts(t)
	if !f.MainRed || f.MainRunnerLost != "run 1" {
		t.Fatalf("main red %v, runner lost %q; want red, run 1", f.MainRed, f.MainRunnerLost)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{
		Budget: 24, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1}}})
	for _, s := range d.Starts {
		if s.Rule == dispatch.RuleFixMain {
			t.Fatalf("a fixer was started while only the runner was lost: %+v", d)
		}
	}
	found := false
	for _, hd := range d.Held {
		found = found || strings.Contains(hd.Why, "CI on main lost its runner: re-run the run (run 1).")
	}
	if !found {
		t.Fatalf("held %+v, want the re-run reason", d.Held)
	}
}

// When the dispatcher's reading finds a hold, or lifts one, the check is
// posted again, so its "On hold" line follows; an unchanged reading posts
// nothing.
func TestDispatcherHoldRequeuesCheck(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	key := testAppKey(t)
	h.app.App = ghapp.New(99, key, "http://unused.invalid")
	keep := func() { // a decision for the head, so only a hold queues the check
		h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.AgentMerges, true))
	}
	due := func() bool {
		q := h.app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, ok := q.due[checkKey("acme/app", 1)]
		delete(q.due, checkKey("acme/app", 1))
		return ok
	}
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
		h.perms["rev"] = "write"
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-2*time.Hour) + `"}]`
	})
	keep()
	h.facts(t)
	if !due() {
		t.Fatal("a hold found, but the check isn't posted again")
	}
	h.set(func() { h.pulls = []string{agentPull(1, "h1", -30*time.Minute)} }) // read again, same verdict
	keep()
	h.facts(t)
	if due() {
		t.Fatal("the same hold posted the check again")
	}
	h.set(func() {
		h.reviews[1] = `[{"state":"APPROVED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Minute) + `"}]`
		h.pulls = []string{agentPull(1, "h1", -time.Minute)}
	})
	keep()
	h.facts(t)
	if !due() {
		t.Fatal("a hold lifted, but the check isn't posted again")
	}
}

// #1494 (from PR #1499's review): repoFacts copies MainCIRunning from the
// router's status while main is red: a newer commit's CI still running on
// main holds the fixer.
func TestRepoFactsCopiesMainCIRunning(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.extra["runs"] = fmt.Sprintf(`{"workflow_runs":[`+
			`{"id":2,"name":"ci","head_branch":"main","head_sha":"new","event":"push","status":"in_progress","conclusion":null,"created_at":"%s"},`+
			`{"id":1,"name":"ci","head_branch":"main","head_sha":"old","event":"push","status":"completed","conclusion":"failure","created_at":"%s"}]}`,
			dts(-10*time.Minute), dts(-time.Hour))
	})
	f := h.facts(t)
	if !f.MainRed || !f.MainCIRunning {
		t.Fatalf("main red %v, CI running %v; want both", f.MainRed, f.MainCIRunning)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{
		Budget: 24, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}}})
	for _, s := range d.Starts {
		if s.Rule == dispatch.RuleFixMain {
			t.Fatalf("a fixer was started while main's newer CI runs: %+v", d)
		}
	}
	// Green main: nothing to copy.
	h.set(func() { delete(h.extra, "runs") })
	h.app.Router.Invalidate("acme/app")
	if f := h.facts(t); f.MainRed || f.MainCIRunning {
		t.Fatalf("green main: red %v, CI running %v", f.MainRed, f.MainCIRunning)
	}
}

// docs/design/launch/README.md, "Flaky tests don't stop the team": a
// pull request whose CI failed only in a test that was flaky on main in the
// last 7 days gets "probably flaky" in the facts, and one that failed in
// another test does not.
func TestRepoFactsCIFailingNamesFailedTests(t *testing.T) {
	t.Parallel()

	const checks = `{"total_count":1,"check_runs":[{"id":77,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
	const runs = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	const jobs = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Run go test","status":"completed","conclusion":"failure"}]}]}`
	for _, c := range []struct {
		name, failedTest string
		flakyAt          time.Duration
		pr               int
		want             []string
	}{
		{"flaky test", "TestA", -2 * time.Hour, 0, []string{"TestA"}},
		{"flaky event older than 7 days", "TestA", -8 * 24 * time.Hour, 0, nil},
		{"flaky on a pull request only", "TestA", -2 * time.Hour, 5, nil},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1/check-runs"] = checks
			h.extra["runs/h1"] = runs
			h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = jobs
			h.extra["/repos/acme/app/check-runs/77/annotations"] = fmt.Sprintf(`[{"annotation_level":"failure","title":%q,"message":"--- FAIL: %s"}]`, c.failedTest, c.failedTest)
		})
		h.app.Events.Add(events.Event{At: dispatchNow.Add(c.flakyAt), Repo: "acme/app", Kind: events.Flaky, PR: c.pr, Detail: events.FlakyDetail("abc", "test", []string{"TestA"})})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		f := h.facts(t)
		if len(f.CIFailing) != 1 {
			t.Fatalf("%s: CI failing %+v", c.name, f.CIFailing)
		}
		// The jobs are named whether or not something flaky is known: the
		// fixer's start text names them (#6640).
		if got := f.CIFailing[0].Failed; len(got) != 1 || got[0].Name != "test" || !slices.Equal(got[0].Tests, []string{c.failedTest}) {
			t.Fatalf("%s: failed jobs %+v, want job test with test %s", c.name, got, c.failedTest)
		}
		if c.want == nil {
			// Nothing flaky is known.
			if len(f.Flaky) != 0 {
				t.Fatalf("%s: flaky %+v, want none", c.name, f.Flaky)
			}
			continue
		}
		var known []string
		for _, k := range f.Flaky {
			known = append(known, k.Tests...)
		}
		if !slices.Equal(known, c.want) {
			t.Fatalf("%s: flaky on main %+v, want tests %v", c.name, f.Flaky, c.want)
		}
	}
}

// The fixer's start text names what failed on main now, so it can say a
// test was flaky before.
func TestRepoFactsMainFailedJobs(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.people = true
	h.set(func() {
		h.red = true
		h.extra["/repos/acme/app/branches/main"] = `{"name":"main","protected":false,"commit":{"sha":"m1"}}`
		h.extra["/repos/acme/app/commits/m1/check-runs"] = `{"total_count":1,"check_runs":[{"id":88,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
		h.extra["/repos/acme/app/check-runs/88/annotations"] = `[{"annotation_level":"failure","title":"TestA","message":"--- FAIL: TestA"}]`
	})
	f := h.facts(t)
	if len(f.MainFailed) != 0 {
		t.Fatalf("nothing flaky is known, yet main's jobs were read: %+v", f.MainFailed)
	}
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-time.Hour), Repo: "acme/app", Kind: events.Flaky, Detail: events.FlakyDetail("abc", "test", []string{"TestA"})})
	h.app.Router.Invalidate("acme/app")
	f = h.facts(t)
	if !f.MainRed || len(f.MainFailed) != 1 || f.MainFailed[0].Name != "test" || !slices.Equal(f.MainFailed[0].Tests, []string{"TestA"}) {
		t.Fatalf("red %v, main failed %+v, want job test with TestA", f.MainRed, f.MainFailed)
	}
}

// #2271: the head's author and committer the merge decision read are used
// by the CI re-read: the commit isn't read again. Without them it is.
func TestRepoFactsCIFailingUsesDecisionsHeadPeople(t *testing.T) {
	t.Parallel()

	for _, known := range []bool{true, false} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.ci["h1"] = "failure"
			h.runs["h1"] = "completed"
		})
		a := answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false)
		a.headPeople, a.headRead = []string{"alice", "bob"}, known
		h.app.keepAnswer(a)
		if f := h.facts(t); len(f.CIFailing) != 1 {
			t.Fatalf("known %v: CI failing %+v", known, f.CIFailing)
		}
		want := 1
		if known {
			want = 0
		}
		if got := h.read("people"); got != want {
			t.Fatalf("known %v: commit read %d times, want %d", known, got, want)
		}
	}
}

// The CI runner wait reaches the dispatcher (launch design, "From 1 agent to
// 1,000 or more", step 3): jobs that waited over 10 minutes for a runner hold
// new builders, and `held` says so; nothing known keeps today's behaviour.
func TestRepoFactsRunnerWaitHoldsNewBuilders(t *testing.T) {
	t.Parallel()

	decide := func(f dispatch.RepoFacts) dispatch.Decision {
		f.FreeTask, f.PaceTarget = true, 3
		return dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{
			Budget: 24, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}}})
	}
	builders := func(d dispatch.Decision) int {
		n := 0
		for _, s := range d.Starts {
			if s.Role == dispatch.RoleBuilder && s.Rule == dispatch.RuleNewWork {
				n++
			}
		}
		return n
	}

	h := newDispatchHost(t)
	h.set(func() {
		h.extra["waitruns"] = fmt.Sprintf(`{"workflow_runs":[{"id":7,"created_at":%q}]}`, dts(-20*time.Minute))
		h.extra["/repos/acme/app/actions/runs/7/jobs"] = fmt.Sprintf(`{"jobs":[
			{"status":"completed","created_at":%q,"started_at":%q},
			{"status":"queued","created_at":%q,"started_at":null}]}`, dts(-20*time.Minute), dts(-5*time.Minute), dts(-20*time.Minute))
	})
	f := h.facts(t)
	if f.RunnerWait < 15*time.Minute || f.RunnerWait > 20*time.Minute {
		t.Fatalf("runner wait %v, want about 17 minutes (one job waited 15, one is still queued at 20)", f.RunnerWait)
	}
	d := decide(f)
	if builders(d) != 0 {
		t.Fatalf("a builder started while jobs wait for a runner: %+v", d.Starts)
	}
	found := false
	for _, hd := range d.Held {
		found = found || strings.HasPrefix(hd.Why, "No new builder: CI jobs wait about 18 min for a runner.") && hd.Reason == dispatch.HeldRunnerWait
	}
	if !found {
		t.Fatalf("held %+v, want the runner wait hold", d.Held)
	}

	// Jobs that began at once: no hold, the builder starts.
	h2 := newDispatchHost(t)
	h2.set(func() {
		h2.extra["waitruns"] = fmt.Sprintf(`{"workflow_runs":[{"id":7,"created_at":%q}]}`, dts(-10*time.Minute))
		h2.extra["/repos/acme/app/actions/runs/7/jobs"] = fmt.Sprintf(`{"jobs":[{"status":"completed","created_at":%q,"started_at":%q}]}`, dts(-10*time.Minute), dts(-10*time.Minute+20*time.Second))
	})
	if d := decide(h2.facts(t)); builders(d) != 1 {
		t.Fatalf("starts %+v held %+v, want a builder when jobs start at once", d.Starts, d.Held)
	}

	// Not known (no job in the last 30 minutes): today's behaviour.
	h3 := newDispatchHost(t)
	f3 := h3.facts(t)
	if f3.RunnerWait != 0 {
		t.Fatalf("runner wait %v with no jobs, want 0 (not known)", f3.RunnerWait)
	}
	if d := decide(f3); builders(d) != 1 {
		t.Fatalf("starts %+v held %+v, want a builder when the wait isn't known", d.Starts, d.Held)
	}
}

// #5111: a failed attempt's tests are read from the code host once and
// saved: the second failedJobs call for it makes no call. The names are the
// form the flaky events are matched in, so "probably flaky" gives the same
// answer for a name with characters a flaky issue can't hold (written as
// "_" in both) as for a plain one.
func TestFailedJobsReadsAnAttemptOnce(t *testing.T) {
	t.Parallel()

	const annotations = `/repos/acme/app/check-runs/77/annotations`
	h := newDispatchHost(t)
	h.set(func() {
		h.extra["runs/h1"] = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
		h.extra["/repos/acme/app/commits/h1/check-runs"] = `{"total_count":1,"check_runs":[{"id":77,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
		h.extra[annotations] = `[{"annotation_level":"failure","title":"TestA/case@1","message":"--- FAIL: TestA/case@1"},{"annotation_level":"failure","title":"TestB","message":"--- FAIL: TestB"}]`
	})
	h.app.Router.Quarantine = &memFailedTests{}
	ci := github.CI{State: github.ChecksFailing, Failed: []github.FailedCheck{{Name: "test"}}}
	want := []string{"TestA/case_1", "TestB"}
	for i := 0; i < 2; i++ {
		got := h.app.failedJobs(context.Background(), "acme", "app", "h1", ci)
		if len(got) != 1 || got[0].Name != "test" || !slices.Equal(got[0].Tests, want) {
			t.Fatalf("call %d: failed jobs %+v, want job test with %v", i+1, got, want)
		}
	}
	if n := h.read(annotations); n != 1 {
		t.Fatalf("the attempt's tests were read %d times, want once", n)
	}

	// The flaky event names the same test; both sides are in one form.
	known := flakyKnown([]events.Event{{At: dispatchNow, Repo: "acme/app", Kind: events.Flaky, Detail: events.FlakyDetail("abc", "test", []string{"TestA/case@1"})}}, dispatchNow)
	if len(known) != 1 || !slices.Equal(known[0].Tests, []string{"TestA/case_1"}) {
		t.Fatalf("flaky on main %+v, want the test in the saved form", known)
	}
}
