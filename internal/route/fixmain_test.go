package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/usage"
)

func TestFixMainBodyLinksTheRun(t *testing.T) {
	body := fixMainBody("main", "", []codehost.Run{
		{ID: "1", Name: "ci", WebURL: "https://git.example/o/r/actions/runs/1"},
		{ID: "2", Name: "lint"},
	})
	if !strings.Contains(body, "- ci: run 1\n  https://git.example/o/r/actions/runs/1") {
		t.Fatalf("link missing:\n%s", body)
	}
	if strings.Contains(body, "run 2\n") || strings.Count(body, "https://") != 1 {
		t.Fatalf("a run without a link should have none:\n%s", body)
	}
}

func TestFixMainBodyCleansTheLink(t *testing.T) {
	body := fixMainBody("main", "", []codehost.Run{{ID: "1", Name: "ci", WebURL: "https://git.example/x\n- injected: run 9\x00"}})
	if strings.Contains(body, "\n- injected") || strings.ContainsRune(body, 0) {
		t.Fatalf("link not cleaned:\n%s", body)
	}
	long := fixMainBody("main", "", []codehost.Run{{ID: "1", Name: "ci", WebURL: "https://git.example/" + strings.Repeat("a", 1000)}})
	if len(long) > 1000 {
		t.Fatalf("link not capped: %d bytes", len(long))
	}
}

// lostFake is a git host that tells which failed runs lost their runner
// (#852): lost by run ID; err fails every read.
type lostFake struct {
	*fake
	lost  map[int64]bool
	err   error
	mu    sync.Mutex
	reads []int64
}

func (f *lostFake) CIRunnerLost(_ context.Context, owner, name string, runID string, _ int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if owner != "acme" || name != "app" {
		return false, errors.New("wrong repository")
	}
	f.reads = append(f.reads, runNumber(runID))
	return f.lost[runNumber(runID)], f.err
}

// lostRouter is a router whose main has the red runs of redRunsWithIDs
// (runs 42 and 41 failing), with lost and err as the git host answers.
func lostRouter(t *testing.T, lost map[int64]bool, err error) (*Router, *lostFake) {
	t.Helper()
	f := baseFake()
	f.runs = redRunsWithIDs()
	f.runs[1].WebURL = "https://git.example/acme/app/actions/runs/42"
	lf := &lostFake{fake: f, lost: lost, err: err}
	r := newRouter(t, f)
	r.Src = lf
	return r, lf
}

func TestRunnerLostHandsOutNoFixMain(t *testing.T) {
	ctx := context.Background()
	r, lf := lostRouter(t, map[int64]bool{41: true, 42: true}, nil)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	// A red main stops merges, not work (#3939): with nothing to fix,
	// next_task hands out other work.
	if res.Status != Assigned || res.Task == nil || res.Task.Ref == FixMainRef {
		t.Fatalf("next_task: %+v, want another task, not fix-main", res)
	}
	if res, _ := r.Claim(ctx, "acme/app", "builder-2", FixMainRef, nil); res.Status != Wait || res.Why != MainBroken || res.Reason != runnerLostReason || res.Lease != nil {
		t.Fatalf("claim_task: %+v, want a wait saying the runner was lost", res)
	}
	if res, _ := r.Claim(ctx, "acme/app", "builder-3", "fix-css", []string{"web/src/app.css"}); res.Status != Assigned {
		t.Fatalf("claim_task on other work: %+v, want it granted", res)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Fatal("the fix-main task is listed while only runners were lost")
		}
	}
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := LostRun{ID: 42, Name: "test", Link: "https://git.example/acme/app/actions/runs/42"}
	if !st.MainRed || st.MainRunnerLost == nil || *st.MainRunnerLost != want {
		t.Fatalf("status: main red %v, lost %+v; want main red, run %+v", st.MainRed, st.MainRunnerLost, want)
	}
	// Each run attempt is read once, even when the runs are read again.
	r.Invalidate("acme/app")
	if _, err := r.Next(ctx, "acme/app", "builder-1"); err != nil {
		t.Fatal(err)
	}
	if len(lf.reads) != 2 {
		t.Fatalf("read the jobs of %v, want runs 42 and 41 once each", lf.reads)
	}
}

func TestRunnerLostNeedsEveryFailure(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		lost map[int64]bool
		err  error
	}{
		"one run really failed": {lost: map[int64]bool{42: true}},
		"steps can't be read":   {lost: map[int64]bool{41: true, 42: true}, err: errors.New("404")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, _ := lostRouter(t, tc.lost, tc.err)
			res, err := r.Next(ctx, "acme/app", "builder-1")
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != Assigned || res.Task == nil || res.Task.Ref != FixMainRef {
				t.Fatalf("got %+v, want the fix-main task as before", res)
			}
			if st, _ := r.Status(ctx, "acme/app"); !st.MainRed || st.MainRunnerLost != nil {
				t.Fatalf("status: main red %v, lost %+v; want red, no lost run", st.MainRed, st.MainRunnerLost)
			}
		})
	}
}

// A failed read isn't kept: once the steps can be read, the lost runner
// is seen.
func TestRunnerLostReadAgainAfterAnError(t *testing.T) {
	ctx := context.Background()
	r, lf := lostRouter(t, map[int64]bool{41: true, 42: true}, errors.New("timeout"))
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	lf.mu.Lock()
	lf.err = nil
	lf.mu.Unlock()
	r.Invalidate("acme/app")
	r.Now = func() time.Time { return now.Add(time.Minute) }
	if st, _ := r.Status(ctx, "acme/app"); st.MainRunnerLost == nil {
		t.Fatal("the lost runner wasn't seen once the steps could be read")
	}
}

// fixMainBranches looks up a branch only for fix-main claims (#1201): other
// claims never read the settings, and only the fix-main claim's branch is
// named.
func TestFixMainBranchesOnlyFixMainClaims(t *testing.T) {
	r := newRouter(t, baseFake())
	r.Now = func() time.Time { return now }
	var reads int
	cfg := config.Default()
	cfg.Agents.BranchPrefixes = []string{"claude/"}
	r.ConfigFor = func(string) (config.Config, error) { reads++; return cfg, nil }
	if _, err := r.Leases.Grant("acme/app", "builder-1", "#10", []string{"api/**"}, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if got := r.fixMainBranches("acme/app", time.Time{}, r.claimsShown("acme/app")); len(got) != 0 || reads != 0 {
		t.Fatalf("only a task claim: branches %v, %d settings reads; want none", got, reads)
	}
	fix, err := r.Leases.Grant("acme/app", "builder-2", FixMainRef, nil, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	want := FixMainBranch("claude/", fix.ID)
	if got := r.fixMainBranches("acme/app", time.Time{}, r.claimsShown("acme/app")); len(got) != 1 || !got[want] || reads != 1 {
		t.Fatalf("with a fix-main claim: branches %v, %d settings reads; want only %q after one read", got, reads, want)
	}
}

// #1932: while a failed run on main is being run again on its own commit,
// main stays red but reads as CI still running, so no fixer is started; a
// failed run nobody re-runs, or a re-run that fails again, reads red with
// nothing running (a fixer starts). The runs are what GitHub returned on
// 13 Nov for 234497a: the workflow-run list has one entry per run, at its
// latest attempt; the head commit's check runs are those of both attempts.
func TestRerunOfFailedRunOnMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 11, 13, 19, 0, 0, 0, time.UTC)
	passed := codehost.Run{ID: "1", Name: "ci", SHA: "41de83c", Status: codehost.RunFinished, Result: codehost.RunPassed, Attempt: 1, Created: at.Add(7 * time.Minute)}
	listed := func(status codehost.RunStatus, conclusion string, attempt int) codehost.Run {
		return ended(codehost.Run{ID: "2", Name: "ci", SHA: "234497a", Status: status, Attempt: attempt, Created: at.Add(21 * time.Minute)}, conclusion)
	}
	check := func(id string, status codehost.RunStatus, conclusion string, minute int) codehost.Run {
		return ended(codehost.Run{ID: id, Kind: codehost.KindCheck, Name: "test (web-1)", SHA: "234497a", Status: status, Created: at.Add(time.Duration(minute) * time.Minute)}, conclusion)
	}
	failedCheck := check("10", codehost.RunFinished, "failure", 23)
	for _, c := range []struct {
		name         string
		runs, checks []codehost.Run
		running      bool
	}{
		{name: "re-run going, check runs of both attempts",
			runs:   []codehost.Run{listed(codehost.RunRunning, "", 2), passed},
			checks: []codehost.Run{check("11", codehost.RunQueued, "", 25), failedCheck}, running: true},
		{name: "re-run going, list still carries the failed attempt's conclusion",
			runs: []codehost.Run{listed(codehost.RunRunning, "failure", 2), passed}, running: true},
		{name: "failed check, no re-run",
			runs: []codehost.Run{listed(codehost.RunFinished, "success", 1), passed}, checks: []codehost.Run{failedCheck}},
		{name: "failed run, no re-run",
			runs: []codehost.Run{listed(codehost.RunFinished, "failure", 1), passed}},
		{name: "re-run failed again",
			runs:   []codehost.Run{listed(codehost.RunFinished, "failure", 2), passed},
			checks: []codehost.Run{check("11", codehost.RunFinished, "failure", 30), failedCheck}},
	} {
		r, _ := checksRouter(t, c.runs, c.checks)
		st, err := r.Status(ctx, "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !st.MainRed || st.MainCIRunning != c.running {
			t.Errorf("%s: main red %v, CI running %v; want true, %v", c.name, st.MainRed, st.MainCIRunning, c.running)
		}
	}
}

// A run on the failing run's own commit holds only while it is newer and
// unfinished, of the same name, and the failing run has a commit (a run on
// another commit holds as a newer commit's, TestCIRunningHoldsFixer).
func TestRerunRunningOnlyTheSameCommit(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 19, 0, 0, 0, time.UTC)
	failed := codehost.Run{ID: "1", Kind: codehost.KindCheck, Name: "lint", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}
	for _, c := range []struct {
		name   string
		failed codehost.Run
		other  codehost.Run
	}{
		{name: "older", failed: failed, other: codehost.Run{Kind: codehost.KindCheck, Name: "lint", SHA: "aaa", Status: codehost.RunQueued, Created: at.Add(-time.Minute)}},
		{name: "finished", failed: failed, other: codehost.Run{Kind: codehost.KindCheck, Name: "lint", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunCancelled, Created: at.Add(time.Minute)}},
		{name: "other name", failed: failed, other: codehost.Run{Kind: codehost.KindCheck, Name: "test", SHA: "aaa", Status: codehost.RunQueued, Created: at.Add(time.Minute)}},
		{name: "no commit", failed: codehost.Run{Name: "lint", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}, other: codehost.Run{Name: "lint", Status: codehost.RunQueued, Created: at.Add(time.Minute)}},
	} {
		runs := []codehost.Run{c.failed, c.other}
		if ciRunning(runs, []codehost.Run{c.failed}, at.Add(time.Hour)) {
			t.Errorf("%s: counted as a re-run", c.name)
		}
	}
}

// #1938: a run still going holds the fixer only for two hours (the default
// claim length) after it started, so a re-run or a newer run that stays
// queued (say, waiting on an environment approval) doesn't hold it forever.
// Main stays red either way.
func TestCIRunningHoldsAtMostTwoHours(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 19, 0, 0, 0, time.UTC)
	failed := codehost.Run{ID: "1", Kind: codehost.KindCheck, Name: "lint", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}
	queued := func(sha string) codehost.Run {
		return codehost.Run{ID: "2", Kind: codehost.KindCheck, Name: "lint", SHA: sha, Status: codehost.RunQueued, Created: at.Add(time.Minute)}
	}
	started := at.Add(3 * time.Hour)
	// The failed workflow run itself going again: its creation time is the
	// first attempt's, so the re-run's own start counts.
	again := codehost.Run{ID: "3", Name: "ci", SHA: "aaa", Status: codehost.RunRunning, Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 2, Created: at, Started: started}
	for _, c := range []struct {
		name    string
		runs    []codehost.Run
		failing codehost.Run
		age     time.Duration // since the running run started
		held    bool
	}{
		{name: "re-run queued an hour", runs: []codehost.Run{failed, queued("aaa")}, failing: failed, age: time.Hour, held: true},
		{name: "re-run queued two hours", runs: []codehost.Run{failed, queued("aaa")}, failing: failed, age: 2 * time.Hour},
		{name: "newer commit queued an hour", runs: []codehost.Run{failed, queued("bbb")}, failing: failed, age: time.Hour, held: true},
		{name: "newer commit queued two hours", runs: []codehost.Run{failed, queued("bbb")}, failing: failed, age: 2 * time.Hour},
		{name: "failed run going again an hour", runs: []codehost.Run{again}, failing: again, age: time.Hour, held: true},
		{name: "failed run going again two hours", runs: []codehost.Run{again}, failing: again, age: 2 * time.Hour},
	} {
		start := at.Add(time.Minute)
		if !c.failing.Started.IsZero() {
			start = c.failing.Started
		}
		clock := start.Add(c.age)
		if got := ciRunning(c.runs, []codehost.Run{c.failing}, clock); got != c.held {
			t.Errorf("%s: fixer held %v, want %v", c.name, got, c.held)
		}
	}
	// Through the router: main still reads red, with CI no longer running.
	runs := []codehost.Run{{ID: "1", Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}, {ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunQueued, Created: at.Add(time.Minute)}}
	for _, c := range []struct {
		age     time.Duration
		running bool
	}{{time.Hour, true}, {2 * time.Hour, false}} {
		r, _ := checksRouter(t, append([]codehost.Run(nil), runs...), nil)
		r.Now = func() time.Time { return at.Add(time.Minute + c.age) }
		st, err := r.Status(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if !st.MainRed || st.MainCIRunning != c.running {
			t.Errorf("queued %v: main red %v, CI running %v; want true, %v", c.age, st.MainRed, st.MainCIRunning, c.running)
		}
	}
}

// A claim with no estimate handed out, while estimates are kept, closes its
// Detail, so a session named like an estimate isn't read back as one; a
// claim with an estimate still reads it back unchanged.
func TestNoEstimateIgnoresSessionName(t *testing.T) {
	t.Parallel()
	evil := "from x; estimate 1 1 1 good 1"
	l := lease.Lease{ID: "lease-1", Repo: "acme/app", Task: "#11"}

	r, _ := estimateRouter(t, nil, errors.New("database down"))
	d := r.FixMainDetail(l, evil)
	if e, rest, ok := stats.CutEstimate(d); ok || e != (usage.Estimate{}) {
		t.Fatalf("CutEstimate(%q) = %+v, %q, %v; want no estimate", d, e, rest, ok)
	}
	if _, rest := FixBranchIn(d); rest != evil && !strings.HasPrefix(rest, evil) {
		t.Fatalf("FixBranchIn(%q) rest = %q; want the session name kept", d, rest)
	}

	r, _ = estimateRouter(t, nil, nil)
	d = r.FixMainDetail(l, "from x")
	if e, rest, ok := stats.CutEstimate(d); !ok || rest != "from x" || e.Median != 200_000 {
		t.Fatalf("CutEstimate(%q) = %+v, %q, %v; want the estimate", d, e, rest, ok)
	}
}

// Only a pull request from the task's branch counts, so the text doesn't
// ask for a "Fixes" line.
func TestFixMainBodyAsksForNoFixesLine(t *testing.T) {
	t.Parallel()
	body := fixMainBody("main", "agent/fix-main-ab12", nil)
	if strings.Contains(body, "Fixes") {
		t.Fatalf("the text still asks for a Fixes line:\n%s", body)
	}
	if !strings.Contains(body, "Push the fix to the branch agent/fix-main-ab12") {
		t.Fatalf("the branch sentence is missing:\n%s", body)
	}
}

// #4738: MainFailingHead names the one commit main's red is on, from the
// kept runs; none when main is green, or the failing runs are on more than
// one commit or are a commit status, so nothing is matched against main.
func TestMainFailingHead(t *testing.T) {
	head := func(runs []codehost.Run) string {
		t.Helper()
		f := baseFake()
		f.runs = runs
		sha, err := newRouter(t, f).MainFailingHead(Fresh(context.Background()), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	if sha := head(nil); sha != "" {
		t.Errorf("green main: %q, want none", sha)
	}
	one := []codehost.Run{
		{ID: "2", Name: "test", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "abc123", Created: now.Add(-time.Minute)},
		{ID: "1", Name: "test", Result: codehost.RunPassed, SHA: "000aaa", Created: now.Add(-time.Hour)},
	}
	if sha := head(one); sha != "abc123" {
		t.Errorf("red on one commit: %q, want abc123", sha)
	}
	if sha := head(redRunsWithIDs()); sha != "" {
		t.Errorf("red on two commits: %q, want none", sha)
	}
	status := append(slices.Clone(one), codehost.Run{ID: "3", Name: "deploy", Kind: codehost.KindStatus, Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "abc123", Created: now.Add(-time.Minute)})
	if sha := head(status); sha != "" {
		t.Errorf("a failing commit status: %q, want none", sha)
	}
}

// revertRouter is a router whose main is red since #41 merged (its task #10
// claimed by octo/builder-a in an earlier run), with #51 open as the revert
// Mergepace opened by itself (recorded as kind; "" records none) at
// now-20m.
func revertRouter(t *testing.T, kind string) *Router {
	t.Helper()
	f := baseFake()
	f.runs = redRuns() // "ci" last passed an hour ago
	f.open = append(f.open, samePull(51, "revert-41", "claude[bot]"))
	r := newRouter(t, f)
	r.CacheFor = -1
	r.Events = &events.Log{}
	r.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-1111", Task: "#10"})
	r.Events.Add(events.Event{At: now.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Agent: "claude[bot]", Task: "#10", Detail: "agent claude/10"})
	// A claim on the same task after the merge didn't make the change.
	r.Events.Add(events.Event{At: now.Add(-25 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-c", Task: "#10"})
	r.Events.Add(events.Event{At: now.Add(-28 * time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "0123456789ab"})
	if kind != "" {
		r.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: kind, PR: 41, Detail: "51"})
	}
	return r
}

// #5308: while Mergepace's own revert of #41 is open, the fix-main task is
// titled "Fix #41: it broke main", links the revert, and is kept for the
// agent that made #41 (same stable name, any run) for a claim's length
// from the revert; then the first agent that asks gets it, as before.
func TestFixMainOfferedFirstToTheAgentThatBrokeMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := revertRouter(t, events.AutoReverted)

	res, err := r.Claim(ctx, "acme/app", "octo/builder-b", FixMainRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "Tests are failing on main since #41 merged, and the task to fix them is kept for octo/builder-a, who made that change, until 16:40 UTC. Call next_task for other work."
	if res.Status != Wait || res.Why != MainBroken || res.Lease != nil || res.Reason != want {
		t.Fatalf("another agent's claim: %+v\nwant reason %q", res, want)
	}
	// next_task hands another agent other work meanwhile.
	if res, err := r.Next(ctx, "acme/app", "octo/builder-b"); err != nil || res.Status != Assigned || res.Task == nil || res.Task.Ref == FixMainRef {
		t.Fatalf("another agent's next_task: %+v %v, want other work", res, err)
	}

	res, err = r.Next(ctx, "acme/app", "octo/builder-a-s-2222")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != FixMainRef || res.Task.Title != "Fix #41: it broke main" ||
		!strings.HasPrefix(res.Task.Body, "Mergepace opened #51 to undo #41, whose merge made tests fail on main. Find why #41 broke them") ||
		strings.Count(res.Task.Body, "fix it in one small pull request") != 1 {
		t.Fatalf("the agent that made #41: %+v", res)
	}
}

// #5308: once a claim's length has passed since the revert opened, and the
// agent that made the change hasn't asked, the first agent that asks gets
// the fix-main task (fake clock).
func TestFixMainGoesToAnyoneAfterTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := revertRouter(t, events.AutoReverted)
	r.Now = func() time.Time { return now.Add(99 * time.Minute) }
	if res, _ := r.Claim(ctx, "acme/app", "octo/builder-b", FixMainRef, nil); res.Status != Wait {
		t.Fatalf("a minute before the wait ends: %+v", res)
	}
	r.Now = func() time.Time { return now.Add(100 * time.Minute) }
	res, err := r.Claim(ctx, "acme/app", "octo/builder-b", FixMainRef, nil)
	if err != nil || res.Status != Assigned || res.Task == nil || res.Task.Title != "Fix #41: it broke main" {
		t.Fatalf("after the wait: %+v %v", res, err)
	}
}

// #5308: only Mergepace's own revert, still open and made for this break,
// keeps the task for anyone; otherwise it goes to the first agent that
// asks, with its usual title.
func TestFixMainWithoutOwnRevertGoesToTheFirst(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(r *Router){
		"no revert": func(r *Router) {},
		"a person's revert": func(r *Router) {
			r.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.MergeUndone, PR: 41, Detail: "51"})
		},
		"revert closed": func(r *Router) {
			r.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.AutoReverted, PR: 41, Detail: "52"})
		},
		"an earlier break": func(r *Router) {
			r.Events.Add(events.Event{At: now.Add(-90 * time.Minute), Repo: "acme/app", Kind: events.AutoReverted, PR: 41, Detail: "51"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := revertRouter(t, "")
			setup(r)
			res, err := r.Claim(context.Background(), "acme/app", "octo/builder-b", FixMainRef, nil)
			if err != nil || res.Status != Assigned || res.Task == nil || res.Task.Title != `Fix "ci" on main` || !strings.HasPrefix(res.Task.Body, `Find why "ci" fails on main`) {
				t.Fatalf("%+v %v, want the task as before", res, err)
			}
		})
	}
}

// #5308: the agent that made the change isn't known (no claim on the
// merged pull request's task): the task is titled for the revert and goes
// to the first agent that asks.
func TestFixMainRevertWithUnknownAgent(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns()
	f.open = append(f.open, samePull(51, "revert-41", "claude[bot]"))
	r := newRouter(t, f)
	r.CacheFor = -1
	r.Events = &events.Log{}
	r.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.AutoReverted, PR: 41, Detail: "51"})
	res, err := r.Claim(context.Background(), "acme/app", "octo/builder-b", FixMainRef, nil)
	if err != nil || res.Status != Assigned || res.Task == nil || res.Task.Title != "Fix #41: it broke main" {
		t.Fatalf("%+v %v", res, err)
	}
}

// #5536: a renewed fix-main claim and the queue listing keep the title
// "Fix #41: it broke main" while Mergepace's own revert is open, and Status
// names the agent the task is kept for until a claim's length has passed.
func TestFixMainRevertTitleKeptOnRenewalAndQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := revertRouter(t, events.AutoReverted)
	r.CacheFor = time.Hour // a renewal reads the cached snapshot, never the host

	st, err := r.Status(ctx, "acme/app")
	if err != nil || st.FixMainFor != "octo/builder-a-s-1111" {
		t.Fatalf("status FixMainFor %q (%v), want the agent that made #41", st.FixMainFor, err)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil || q.Titles[FixMainRef] != "Fix #41: it broke main" {
		t.Fatalf("queue title %q (%v)", q.Titles[FixMainRef], err)
	}
	if len(q.Tasks) == 0 || q.Tasks[0].Task.Title != "Fix #41: it broke main" {
		t.Fatalf("queue tasks %+v, want the fix task first, titled for the revert", q.Tasks)
	}

	first, err := r.Next(ctx, "acme/app", "octo/builder-a-s-2222")
	if err != nil || first.Task == nil || first.Task.Ref != FixMainRef {
		t.Fatalf("first call: %+v %v", first, err)
	}
	again, err := r.Next(ctx, "acme/app", "octo/builder-a-s-2222")
	if err != nil || again.Task == nil || again.Task.Ref != FixMainRef || again.Task.Title != "Fix #41: it broke main" {
		t.Fatalf("renewed claim: %+v %v, want the revert title", again, err)
	}

	r.Now = func() time.Time { return now.Add(100 * time.Minute) }
	if st, err := r.Status(ctx, "acme/app"); err != nil || st.FixMainFor != "" {
		t.Fatalf("after the wait: FixMainFor %q (%v), want none", st.FixMainFor, err)
	}
}
