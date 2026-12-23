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

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

// runsUnreadable is a git host whose default branch's runs can't be read.
type runsUnreadable struct{ *fake }

func (runsUnreadable) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return nil, errors.New("runs unavailable")
}

func readMainState(t *testing.T, r *Router) MainState {
	t.Helper()
	// Fresh: without it, a page's read starts a background read when its
	// snapshot is due (with CacheFor -1, always), which would race the
	// fake changing afterwards and could be joined by the next read (#764).
	ms, err := r.MainState(Fresh(context.Background()), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func TestMainStateGreenAndUnknown(t *testing.T) {
	r := newRouter(t, baseFake())
	if ms := readMainState(t, r); ms.Red || !ms.Known || ms.FixPulls != nil {
		t.Fatalf("green main: %+v", ms)
	}
	f := baseFake()
	f.runs = redRuns()
	r = newRouter(t, f)
	r.Src = runsUnreadable{f}
	if ms := readMainState(t, r); ms.Known {
		t.Fatalf("runs can't be read: %+v, want not known (the merge brake then holds)", ms)
	}
}

// The fix for main is recognised from Mergepace's records only: an open
// pull request from the branch Mergepace named for a fix-main claim of this
// break, never from a fork. The "Fixes mergepace:fix-main" line and the
// author don't count: a second pull request from a listed agent account,
// with the line, while another agent holds the claim, is held (the review
// of #1133).
func TestMainStateFixPullNeedsTheClaimsBranch(t *testing.T) {
	f := baseFake()
	f.runs = redRuns()
	marked := fixMainPull(20)
	marked.User.Login = "claude[bot]" // a listed agent account
	f.open = append(f.open, marked)
	r := newRouter(t, f)
	r.CacheFor = -1
	ms := readMainState(t, r)
	if !ms.Red || !ms.Known || len(ms.FixPulls) != 0 {
		t.Fatalf("no claim yet: %+v, want red with no fix", ms)
	}
	l, err := r.Leases.Grant("acme/app", "claude[bot]/builder-1", FixMainRef, nil, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	branch := r.fixBranch("acme/app", l.ID)
	if !strings.HasPrefix(branch, "claude/fix-main-") || branch != FixMainBranch("claude/", l.ID) {
		t.Fatalf("branch %q, want it under the first agent branch prefix", branch)
	}
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a marked pull request on another branch: %+v, want held", ms)
	}
	fix := samePull(22, branch, "someone") // no marker, any author
	fork := samePull(23, branch, "claude[bot]")
	fork.Fixes = []string{FixMainRef}
	fork.Head.Repo = &github.Repo{FullName: "eve/app"}
	f.open = append(f.open, fix, fork)
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{22}) {
		t.Fatalf("fix pulls %v, want [22] (the claim's branch, not the fork, not the marker)", ms.FixPulls)
	}
	r.Leases.ReleaseTaskAs("acme/app", FixMainRef, "done")
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("claim gone and no event: %+v", ms)
	}
}

// A claim given back still counts while its claim_granted event, which
// records its branch, is among the events, but only one made for the
// current break (since the failing workflow last passed).
func TestMainStateFixPullFromAClaimEvent(t *testing.T) {
	f := baseFake()
	f.runs = redRuns() // "ci" last passed an hour ago
	branch := FixMainBranch("claude/", "lease-1")
	f.open = append(f.open, samePull(20, branch, "octo"), fixMainPull(21))
	r := newRouter(t, f)
	r.CacheFor = -1
	r.Events = &events.Log{}
	detail := r.FixMainDetail(lease.Lease{ID: "lease-1", Repo: "acme/app", Task: FixMainRef}, "")
	r.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from an earlier break: %+v", ms)
	}
	// A claim event with no branch (saved before branches were recorded)
	// names no pull request.
	r.Events.Add(events.Event{At: now.Add(-10 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef})
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim with no branch: %+v", ms)
	}
	r.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim for this break: %+v, want [20]", ms)
	}
}

// When the failing workflow never passed in the runs read (no greenAt),
// the newest main_green event marks where the current break started:
// fix-main claims, held or given back, from before it are for an earlier
// break.
func TestMainStateFixPullWithoutGreenAtUsesMainGreen(t *testing.T) {
	f := baseFake()
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}}
	branch := FixMainBranch("claude/", "lease-1")
	f.open = append(f.open, samePull(20, branch, "octo"))
	r := newRouter(t, f)
	r.CacheFor = -1
	r.Events = &events.Log{}
	detail := r.FixMainDetail(lease.Lease{ID: "lease-1", Repo: "acme/app", Task: FixMainRef}, "")
	r.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("no break start known, a claim from before the red was seen: %+v, want held (#1326)", ms)
	}
	r.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.MainGreen, Detail: "abc"})
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before main was last green: %+v", ms)
	}
	// A claim still held from before then doesn't count either.
	held, err := r.Leases.Grant("acme/app", "octo/builder-2", FixMainRef, nil, 3*time.Hour, now.Add(-90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	f.open = append(f.open, samePull(21, r.fixBranch("acme/app", held.ID), "octo"))
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a held claim from before main was last green: %+v", ms)
	}
	r.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim for this break: %+v, want [20]", ms)
	}
}

// With no known start of the break (no passing run, no main_green), a
// fix-main pull request counts only if its claim was made since main has
// surely been red (the failing streak in the runs read, else the newest
// main_red event): an old fix-main pull request left open doesn't pass a
// new break (#1326). A main_red recorded after the poll saw red doesn't
// hold a claim made in between (#1338).
func TestMainStateFixPullWithoutBreakStartFailsClosed(t *testing.T) {
	f := baseFake()
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-3 * time.Hour)}}
	branch := FixMainBranch("claude/", "lease-1")
	f.open = append(f.open, samePull(20, branch, "octo"))
	r := newRouter(t, f)
	r.CacheFor = -1
	r.Events = &events.Log{}
	detail := r.FixMainDetail(lease.Lease{ID: "lease-1", Repo: "acme/app", Task: FixMainRef}, "")
	r.Events.Add(events.Event{At: now.Add(-4 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); !ms.Red || len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before the failing run: %+v, want red with no fix", ms)
	}
	// The run's delivery was recorded (main_red) after the poll saw it
	// red: a claim between the two is for this red (#1338).
	r.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.MainRed, Detail: "abc"})
	r.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim after the failing run, before main_red: %+v, want [20]", ms)
	}
	// The run's own finish counts, not only its start: a claim made while
	// it ran is from before main was red.
	r.Events = &events.Log{}
	r.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-3 * time.Hour), Updated: now.Add(-90 * time.Minute)}}
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before the failing run finished: %+v, want held", ms)
	}
	r.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim after the red was seen: %+v, want [20]", ms)
	}
	// main fails again after that claim: its newest failing run is now
	// later than the claim, so the fix is held (fail closed) and a person
	// merges it.
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}}
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); !ms.Red || len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before main's newest failing run: %+v, want held", ms)
	}
	// A cancelled run between the failures may have been the fix (its run
	// cut short by the next push): it ends the streak, so the claim from
	// before it is held (fail closed).
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)},
		{Name: "ci", Result: codehost.RunCancelled, Created: now.Add(-2 * time.Hour)},
		{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-3 * time.Hour)}}
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); !ms.Red || len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before a cancelled run: %+v, want held", ms)
	}
	// With only a run still going in between, main has failed without a
	// break since then: the claim counts again.
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)},
		{Name: "ci", Status: codehost.RunRunning, Created: now.Add(-2 * time.Hour)},
		{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-3 * time.Hour)}}
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim within one failing streak: %+v, want [20]", ms)
	}
	// Without run times, the newest main_red tells when the red was seen.
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests}}
	r.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.MainRed, Detail: "abc"})
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim from before main_red, no run times: %+v, want held", ms)
	}
	// Nothing tells when the red was seen: nothing counts.
	f.runs = []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests}}
	r.Events = &events.Log{}
	r.Invalidate("acme/app")
	held, err := r.Leases.Grant("acme/app", "octo/builder-2", FixMainRef, nil, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	f.open = append(f.open, samePull(21, r.fixBranch("acme/app", held.ID), "octo"))
	if ms := readMainState(t, r); !ms.Red || len(ms.FixPulls) != 0 {
		t.Fatalf("no time known for the red: %+v, want held", ms)
	}
}

// A workflow whose newest finished run was cancelled or skipped still
// fails (as failingRuns counts it): its failing streak below that run
// tells when main went red, so a fix-main claim from an earlier break,
// with a cancelled run between the breaks, is held even when an old
// main_red is all the events show (fail closed).
func TestMainStateNewestCancelledStillHoldsOldFix(t *testing.T) {
	for _, newest := range []string{"cancelled", "skipped", "neutral"} {
		f := baseFake()
		f.runs = []codehost.Run{
			ended(codehost.Run{Name: "ci", Created: now.Add(-time.Minute)}, newest),
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-2 * time.Hour)},
			{Name: "ci", Result: codehost.RunCancelled, Created: now.Add(-3 * time.Hour)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-5 * time.Hour)},
		}
		branch := FixMainBranch("claude/", "lease-1")
		f.open = append(f.open, samePull(20, branch, "octo"))
		r := newRouter(t, f)
		r.CacheFor = -1
		r.Events = &events.Log{}
		r.Events.Add(events.Event{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.MainRed, Detail: "abc"})
		detail := r.FixMainDetail(lease.Lease{ID: "lease-1", Repo: "acme/app", Task: FixMainRef}, "")
		r.Events.Add(events.Event{At: now.Add(-4 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: FixMainRef, Detail: detail})
		if ms := readMainState(t, r); !ms.Red || len(ms.FixPulls) != 0 {
			t.Errorf("newest run %s, a claim from an earlier break: %+v, want red and held", newest, ms)
		}
	}
}

// FixMainDetail records the branch last; FixBranchIn reads it back, and a
// session name in "from …" can't pass for it.
func TestFixMainDetail(t *testing.T) {
	r := newRouter(t, baseFake())
	l := lease.Lease{ID: "lease-1", Repo: "acme/app", Task: FixMainRef}
	b := FixMainBranch("claude/", "lease-1")
	for detail, want := range map[string]string{"": "branch " + b, "from octo/b1": "from octo/b1; branch " + b} {
		got := r.FixMainDetail(l, detail)
		if got != want {
			t.Errorf("FixMainDetail(%q) = %q, want %q", detail, got, want)
		}
		if br, rest := FixBranchIn(got); br != b || rest != detail {
			t.Errorf("FixBranchIn(%q) = %q, %q", got, br, rest)
		}
	}
	if got := r.FixMainDetail(lease.Lease{ID: "lease-1", Repo: "acme/app", Task: "#7"}, "from x"); got != "from x" {
		t.Errorf("another task's detail: %q", got)
	}
	evil := r.FixMainDetail(l, "from x; branch claude/fix-main-evil")
	if br, _ := FixBranchIn(evil); br != b {
		t.Errorf("injected name: branch %q, want %q", br, b)
	}
	for _, d := range []string{"from octo/b1", "takeover", "branch ", "branch claude/other", "branch claude/fix-main-1 x"} {
		if br, rest := FixBranchIn(d); br != "" || rest != d {
			t.Errorf("FixBranchIn(%q) = %q, %q, want none", d, br, rest)
		}
	}
	if FixMainBranch("claude/", "") != "" || !strings.HasPrefix(FixMainBranch("", "x"), "agent/fix-main-") {
		t.Error("FixMainBranch: want none for no claim, agent/ when no prefix is listed")
	}
}

// The fix-main task names its claim's branch, the same on every renewal.
func TestFixMainTaskNamesTheBranch(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("got %+v, %v, want the fix-main task", res, err)
	}
	b := r.fixBranch("acme/app", res.Lease.ID)
	if !strings.Contains(res.Task.Body, "Push the fix to the branch "+b+" ") {
		t.Fatalf("body %q, want it to name %s", res.Task.Body, b)
	}
	again, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || again.Task == nil || !strings.Contains(again.Task.Body, b) {
		t.Fatalf("renewed: %+v, %v, want the same branch", again, err)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err == nil {
		for _, it := range q.Tasks {
			if it.Ref == FixMainRef && strings.Contains(it.Body, "fix-main-") {
				t.Errorf("the queue names a claim's branch: %q", it.Body)
			}
		}
	}
}

// redStart is since when each failing workflow has failed without a pass,
// the earliest of them: any finished run below the newest failure that
// isn't a failure ends a streak, cancelled or skipped runs newer than it
// and runs not finished don't, passing workflows don't count, and a
// run's finish counts when known.
func TestRedStart(t *testing.T) {
	at := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	for _, tc := range []struct {
		name string
		runs []codehost.Run
		want time.Time
	}{
		{"nothing fails", []codehost.Run{{Name: "ci", Result: codehost.RunPassed, Created: at(1)}}, time.Time{}},
		{"one failing run", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}}, at(1)},
		{"a streak", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, at(3)},
		{"a pass ends it", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "ci", Result: codehost.RunPassed, Created: at(2)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, at(1)},
		{"cancelled ends it too", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "ci", Result: codehost.RunCancelled, Created: at(2)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, at(1)},
		{"skipped ends it too", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureOther, Created: at(2)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, at(1)},
		{"newest cancelled: still failing", []codehost.Run{{Name: "ci", Result: codehost.RunCancelled, Created: at(1)}, {Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(2)}}, at(2)},
		{"newest skipped, then a pass: not failing", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureOther, Created: at(1)}, {Name: "ci", Result: codehost.RunPassed, Created: at(2)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, time.Time{}},
		{"newest cancelled, a cancelled one below the failure ends it", []codehost.Run{{Name: "ci", Result: codehost.RunCancelled, Created: at(1)}, {Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(2)},
			{Name: "ci", Result: codehost.RunCancelled, Created: at(3)}, {Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(5)}}, at(2)},
		{"not finished doesn't", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "ci", Status: codehost.RunRunning, Created: at(2)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3)}}, at(3)},
		{"the finish", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(3), Updated: at(2)}}, at(2)},
		{"passing workflows don't count", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "lint", Result: codehost.RunPassed, Created: at(1)},
			{Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(5)}}, at(1)},
		{"the earliest workflow", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(1)}, {Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at(4)}}, at(4)},
		{"no times", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests}}, time.Time{}},
	} {
		if got := redStart(tc.runs); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// #1482: while main is red, a newer commit with CI still running may be
// the fix, so no fixer starts yet; once it finishes red the fixer starts,
// and once it finishes green nothing fails.
func TestCIRunningHoldsFixer(t *testing.T) {
	at := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC)
	failed := codehost.Run{ID: "1", Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}
	for _, c := range []struct {
		name string
		next codehost.Run
		want bool
	}{
		{name: "newer commit still running", next: codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunRunning, Created: at.Add(time.Hour)}, want: true},
		{name: "newer commit queued", next: codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunQueued, Created: at.Add(time.Hour)}, want: true},
		{name: "newer commit finished red", next: codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at.Add(time.Hour)}},
		{name: "re-run of the failing commit", next: codehost.Run{ID: "2", Name: "ci", SHA: "aaa", Status: codehost.RunRunning, Created: at.Add(time.Hour)}, want: true}, // #1932
		{name: "older commit running", next: codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunRunning, Created: at.Add(-time.Hour)}},
		{name: "another workflow running", next: codehost.Run{ID: "2", Name: "lint", SHA: "bbb", Status: codehost.RunRunning, Created: at.Add(time.Hour)}},
	} {
		runs := []codehost.Run{failed, c.next}
		if got := ciRunning(runs, failingRuns(runs), at.Add(90*time.Minute)); got != c.want {
			t.Errorf("%s: ciRunning %v, want %v", c.name, got, c.want)
		}
	}
	// Finished green: nothing fails, so nothing is held.
	green := []codehost.Run{failed, {ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunFinished, Result: codehost.RunPassed, Created: at.Add(time.Hour)}}
	if f := failingRuns(green); len(f) != 0 || ciRunning(green, f, at.Add(90*time.Minute)) {
		t.Errorf("finished green: failing %v, want none held", f)
	}
}

// #1923: GitHub lists a workflow run once, at its latest attempt, so while
// main's failing run is re-run the list holds it only as running. Main
// then reads as the workflow's newest finished run before it: green after
// an older pass (no fixer needed), or red after an older failure, held by
// the re-run as a run on a newer commit.
func TestRerunAsGitHubListsIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 19, 0, 0, 0, time.UTC)
	rerun := codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunRunning, Attempt: 2, Created: at.Add(time.Hour)}
	for _, c := range []struct {
		name              string
		older             string
		wantRed, wantHeld bool
	}{
		{name: "older run passed", older: "success"},
		{name: "older run failed", older: "failure", wantRed: true, wantHeld: true},
	} {
		runs := []codehost.Run{rerun, ended(codehost.Run{ID: "1", Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Attempt: 1, Created: at}, c.older)}
		failing := failingRuns(runs)
		if red := len(failing) > 0; red != c.wantRed {
			t.Errorf("%s: red %v, want %v", c.name, red, c.wantRed)
		}
		if held := ciRunning(runs, failing, at.Add(90*time.Minute)); held != c.wantHeld {
			t.Errorf("%s: fixer held %v, want %v", c.name, held, c.wantHeld)
		}
	}
}

// #1502: Status (through readSnapshot) says main's CI is running when main
// is red and a newer commit's CI is still going, and never when main is
// green, even with a run going.
func TestStatusMainCIRunning(t *testing.T) {
	ctx := context.Background()
	at := now.Add(-2 * time.Hour)
	failed := codehost.Run{ID: "1", Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: at}
	passed := codehost.Run{ID: "1", Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Result: codehost.RunPassed, Created: at}
	running := codehost.Run{ID: "2", Name: "ci", SHA: "bbb", Status: codehost.RunRunning, Created: at.Add(time.Hour)}
	for _, c := range []struct {
		name         string
		runs         []codehost.Run
		red, running bool
	}{
		{name: "red, newer commit running", runs: []codehost.Run{running, failed}, red: true, running: true},
		{name: "red, nothing newer", runs: []codehost.Run{failed}, red: true},
		{name: "green, newer commit running", runs: []codehost.Run{running, passed}},
	} {
		f := baseFake()
		f.runs = c.runs
		r := newRouter(t, f)
		st, err := r.Status(ctx, "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if st.MainRed != c.red || st.MainCIRunning != c.running {
			t.Errorf("%s: main red %v, CI running %v; want %v, %v", c.name, st.MainRed, st.MainCIRunning, c.red, c.running)
		}
	}
}

// A fix-main claim granted before the break but renewed during it is this
// break's: a claim taken again soon after it was given back keeps its first
// grant (#2232), so only its renewal says it is still working (#2258).
func TestMainStateFixPullFromAClaimRenewedInTheBreak(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns() // "ci" last passed an hour ago
	r := newRouter(t, f)
	r.CacheFor = -1
	l, err := r.Leases.Grant("acme/app", "octo/builder-1", FixMainRef, nil, 4*time.Hour, now.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	f.open = append(f.open, samePull(20, r.fixBranch("acme/app", l.ID), "octo"))
	if ms := readMainState(t, r); len(ms.FixPulls) != 0 {
		t.Fatalf("a claim granted before the break, not renewed since: %+v, want no fix", ms)
	}
	if _, err := r.Leases.Renew(l.ID, 4*time.Hour, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	r.Invalidate("acme/app")
	if ms := readMainState(t, r); !slices.Equal(ms.FixPulls, []int{20}) {
		t.Fatalf("a claim renewed in the break: %+v, want [20]", ms)
	}
}

// MainState says when main's runs were read, also when it answers from the
// kept view: a caller that knows main turned since can tell the answer is
// stale (#4000).
func TestMainStateSaysWhenMainWasRead(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	var mu sync.Mutex
	clock := now
	r.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	if ms := readMainState(t, r); !ms.Known || ms.Red || !ms.ReadAt.Equal(now) {
		t.Fatalf("fresh read: %+v, want green read at %v", ms, now)
	}
	mu.Lock()
	clock = now.Add(30 * time.Second)
	mu.Unlock()
	ms, err := r.MainState(context.Background(), "acme/app") // the kept view
	if err != nil {
		t.Fatal(err)
	}
	if !ms.Known || !ms.ReadAt.Equal(now) {
		t.Fatalf("kept view: %+v, want read at %v, not the time asked", ms, now)
	}
}

// #3940: a failure on main of only quarantined tests whose flaky issues
// are open leaves main green; the failed tests are read once and saved.
func TestMainStateQuarantinedFailureIsGreen(t *testing.T) {
	t.Parallel()
	r, src, q := quarantineRouter(t)
	if ms := readMainState(t, r); !ms.Known || ms.Red {
		t.Fatalf("only TestRace (quarantined, issue open) failed: %+v, want green", ms)
	}
	if q.list[0].Issue != 77 {
		t.Fatalf("the issue found wasn't recorded: %+v", q.list[0])
	}
	if ms := readMainState(t, r); ms.Red {
		t.Fatalf("read again: %+v, want green", ms)
	}
	if src.failedReads != 1 || src.finds != 1 {
		t.Fatalf("failed tests read %d times, issue looked for %d times; want once each (saved)", src.failedReads, src.finds)
	}
	// Without a list (no store), the same failure is red, as before.
	r2, _, _ := quarantineRouter(t)
	r2.Quarantine = nil
	if ms := readMainState(t, r2); !ms.Red {
		t.Fatalf("no quarantine store: %+v, want red", ms)
	}
}

// Anything Mergepace can't tell apart from a real failure counts as red
// (fail closed).
func TestMainStateQuarantineFailsClosed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		set  func(*Router, *quarantineSrc, *memQuarantine)
	}{
		{"another test failed too", func(_ *Router, s *quarantineSrc, _ *memQuarantine) {
			s.failed[5] = []events.FailedTest{{Name: "TestRace"}, {Name: "TestOther"}}
		}},
		{"another job failed with no tests named", func(_ *Router, s *quarantineSrc, _ *memQuarantine) {
			s.attempts[flakySHA] = append(s.attempts[flakySHA], at(0, 6, "build", "failure"))
		}},
		{"the runner failed", func(_ *Router, s *quarantineSrc, _ *memQuarantine) { s.runner = map[int64]bool{5: true} }},
		{"a job still going", func(_ *Router, s *quarantineSrc, _ *memQuarantine) {
			a := at(5, 6, "lint", "")
			a.Status = "in_progress"
			s.attempts[flakySHA] = append(s.attempts[flakySHA], a)
		}},
		{"a job cancelled", func(_ *Router, s *quarantineSrc, _ *memQuarantine) {
			s.attempts[flakySHA] = append(s.attempts[flakySHA], at(5, 6, "e2e", "cancelled"))
		}},
		{"no failed job found", func(_ *Router, s *quarantineSrc, _ *memQuarantine) {
			s.attempts[flakySHA] = []github.JobAttempt{at(0, 4, "lint", "success")}
		}},
		{"the test isn't listed", func(_ *Router, _ *quarantineSrc, q *memQuarantine) { q.list[0].Test = "TestOther" }},
		{"no flaky issue", func(_ *Router, s *quarantineSrc, _ *memQuarantine) { s.titled = nil }},
		{"no way to find issues", func(r *Router, _ *quarantineSrc, _ *memQuarantine) { r.FlakyIssues = nil }},
		{"the issue can't be read", func(_ *Router, s *quarantineSrc, q *memQuarantine) {
			q.list[0].Issue = 78
		}},
		{"the list can't be read", func(_ *Router, _ *quarantineSrc, q *memQuarantine) { q.err = errors.New("database down") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, src, q := quarantineRouter(t)
			c.set(r, src, q)
			if ms := readMainState(t, r); !ms.Red {
				t.Fatalf("%+v, want red", ms)
			}
		})
	}
}

// A test leaves the list when its flaky issue closes, and main is red
// again when it fails.
func TestMainStateQuarantineEndsWhenIssueCloses(t *testing.T) {
	t.Parallel()
	r, src, q := quarantineRouter(t)
	q.list[0].Issue = 77
	src.states[77] = "closed"
	if ms := readMainState(t, r); !ms.Red {
		t.Fatalf("issue closed: %+v, want red", ms)
	}
	if got := q.tests(); len(got) != 0 {
		t.Fatalf("list after the issue closed: %v, want empty", got)
	}
	// Found closed by its title the first time: off the list too.
	r, src, q = quarantineRouter(t)
	src.states[77] = "closed"
	if ms := readMainState(t, r); !ms.Red || len(q.tests()) != 0 {
		t.Fatalf("issue found closed: %+v, list %v; want red and empty", ms, q.tests())
	}
}

// A delivered failing run of only quarantined tests records no main_red
// and isn't re-run.
func TestNoteMainRunQuarantinedFailureIsNotRed(t *testing.T) {
	t.Parallel()
	r, _, _ := quarantineRouter(t)
	run := codehost.Run{ID: "42", Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Status: codehost.RunFinished, SHA: flakySHA, Branch: "main", Created: now.Add(-time.Minute), Attempt: 1}
	e, err := r.NoteMainRun(context.Background(), "acme/app", "main", run, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e != nil {
		t.Fatalf("event = %+v, want none (main isn't red)", e)
	}
	r2, _, q := quarantineRouter(t)
	q.list = nil
	if e, _ := r2.NoteMainRun(context.Background(), "acme/app", "main", run, nil); e == nil || e.Kind != events.MainRed {
		t.Fatalf("not quarantined: event = %+v, want main_red", e)
	}
}

// After a restart, the state seeded from main's runs counts a quarantined
// failure as passed, so another workflow's pass records no main_red.
func TestNoteMainRunSeedLeavesQuarantined(t *testing.T) {
	t.Parallel()
	for _, quarantined := range []bool{true, false} {
		r, src, q := quarantineRouter(t)
		if !quarantined {
			q.list = nil
		}
		lint := codehost.Run{ID: "50", Name: "lint", Result: codehost.RunPassed, Status: codehost.RunFinished, SHA: flakySHA, Branch: "main", Created: now, Attempt: 1}
		src.fake.runs = append(src.fake.runs, lint)
		green := func() (bool, bool) { return false, true }
		e, err := r.NoteMainRun(context.Background(), "acme/app", "main", lint, green)
		if err != nil {
			t.Fatal(err)
		}
		if quarantined && e != nil {
			t.Fatalf("quarantined failure seeded as red: event %+v", e)
		}
		if !quarantined && (e == nil || e.Kind != events.MainRed) {
			t.Fatalf("not quarantined: event %+v, want main_red", e)
		}
	}
}

// A commit status counts like a check run of its name on main: a newer
// green "ci" status after a failing "ci" check run makes main green, and a
// newer failing one after a passing run makes it red. A workflow run of
// that name stays apart.
func TestMainStatusLikeCheckRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	run := func(kind codehost.RunKind, conclusion string, d time.Duration) codehost.Run {
		return ended(codehost.Run{ID: d.String(), Kind: kind, Name: "ci", SHA: "aaa", Status: codehost.RunFinished, Created: at.Add(d)}, conclusion)
	}
	for _, c := range []struct {
		name    string
		runs    []codehost.Run
		wantRed bool
	}{
		{"newer green status after a failing check run", []codehost.Run{run(codehost.KindCheck, "failure", 0), run(codehost.KindStatus, "success", time.Minute)}, false},
		{"older green status before a failing check run", []codehost.Run{run(codehost.KindCheck, "failure", time.Minute), run(codehost.KindStatus, "success", 0)}, true},
		{"newer failing status after a passing check run", []codehost.Run{run(codehost.KindCheck, "success", 0), run(codehost.KindStatus, "failure", time.Minute)}, true},
		{"green status doesn't hide a failing workflow", []codehost.Run{run("", "failure", 0), run(codehost.KindStatus, "success", time.Minute)}, true},
	} {
		if red := len(failingRuns(c.runs)) > 0; red != c.wantRed {
			t.Errorf("%s: red %v, want %v", c.name, red, c.wantRed)
		}
	}
}

// MainState names main's failing workflows (#270), newest first and each
// once, so the merge brake can say which one holds merges; passing and
// running ones aren't named, and none while main is green.
func TestMainStateNamesFailing(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRunsWithIDs()
	f.runs = append(f.runs,
		codehost.Run{ID: "45", Name: "dep\nloy", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-2 * time.Minute)},
		codehost.Run{ID: "46", Name: strings.Repeat("x", 80), Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-4 * time.Minute)})
	r := newRouter(t, f)
	ms := readMainState(t, r)
	if want := []string{"test", "dep loy", "lint"}; !ms.Red || !slices.Equal(ms.Failing, want) {
		t.Fatalf("failing %q (red %v), want %q: cleaned, newest first, at most %d", ms.Failing, ms.Red, want, maxFailingNames)
	}
	if got := failingNames([]codehost.Run{{Name: strings.Repeat("é", 80)}, {Name: " "}}); len(got) != 1 || len([]rune(got[0])) != maxFailingName || !strings.HasSuffix(got[0], "…") {
		t.Fatalf("long name: %q, want cut to %d runes", got, maxFailingName)
	}
	r = newRouter(t, baseFake())
	if ms := readMainState(t, r); ms.Failing != nil {
		t.Fatalf("green main names %q", ms.Failing)
	}
}
