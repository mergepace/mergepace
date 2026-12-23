package route

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// rerunFake is a code host that can re-run failed jobs and read the
// branch's head, counting the re-run calls.
type rerunFake struct {
	*fake
	mu      sync.Mutex
	calls   []int64
	result  codehost.RerunResult
	head    string
	headErr error
}

func (f *rerunFake) RerunCI(_ context.Context, repo string, runID string) (codehost.RerunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runNumber(runID))
	if f.result == codehost.RerunStarted {
		return f.result, nil
	}
	return f.result, errors.New("refused")
}

func (f *rerunFake) BranchHead(context.Context, string, string, string) (string, error) {
	return f.head, f.headErr
}

func (f *rerunFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

const (
	rerunSHA = "c0ffee0123456789"
	oldSHA   = "0ld0000123456789"
)

// failedMain is run 7 of workflow ci failing on main's newest commit, its
// first attempt; the run before it passed.
func failedMain() []codehost.Run {
	return []codehost.Run{
		{ID: "7", Name: "ci", Branch: "main", SHA: rerunSHA, Event: "push", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1, Created: now.Add(-2 * time.Minute)},
		{ID: "6", Name: "ci", Branch: "main", SHA: oldSHA, Event: "push", Status: codehost.RunFinished, Result: codehost.RunPassed, Attempt: 1, Created: now.Add(-time.Hour)},
	}
}

// rerunRouter is a router over a rerunFake whose clock the test moves, with
// ci.rerun_failed_on_main set to on.
func rerunRouter(t *testing.T, on bool) (*Router, *rerunFake, *time.Time) {
	t.Helper()
	f := &rerunFake{fake: baseFake(), result: codehost.RerunStarted, head: rerunSHA}
	f.runs = failedMain()
	r := newRouter(t, f.fake)
	r.Src = f
	r.Config.CI.RerunFailedOnMain = on
	clock := now
	r.Now = func() time.Time { return clock }
	return r, f, &clock
}

func noteMain(t *testing.T, r *Router, run codehost.Run) *events.Event {
	t.Helper()
	e, err := r.NoteMainRun(context.Background(), "acme/app", "main", run, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mainStatus(t *testing.T, r *Router) Status {
	t.Helper()
	r.Invalidate("acme/app")
	st, err := r.Status(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRerunOffMakesNoCall(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, false)
	noteMain(t, r, failedMain()[0])
	// The repository's own file says no either.
	r.RerunOn = func(context.Context, string) bool { return false }
	noteMain(t, r, codehost.Run{ID: "8", Name: "lint", Branch: "main", SHA: rerunSHA, Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1, Created: now.Add(-time.Minute)})
	if n := f.count(); n != 0 {
		t.Fatalf("off: %d re-run calls, want none", n)
	}
	// Today's behaviour: main is red and nothing holds the fixer.
	if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
		t.Errorf("off: red %v, CI running %v; want red with the fixer free to start", st.MainRed, st.MainCIRunning)
	}
}

func TestRerunUnreadableSettingsCountAsOff(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, true)
	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("settings unreadable") }
	r.RerunOn = func(context.Context, string) bool { return true }
	noteMain(t, r, failedMain()[0])
	if n := f.count(); n != 0 {
		t.Fatalf("settings that can't be read: %d re-run calls, want none (fail closed)", n)
	}
}

func TestRerunFromTheRepositorysOwnFile(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, false)
	r.RerunOn = func(_ context.Context, repo string) bool { return repo == "acme/app" }
	noteMain(t, r, failedMain()[0])
	if n := f.count(); n != 1 {
		t.Fatalf("on in the repository's own file: %d re-run calls, want 1", n)
	}
}

func TestRerunOncePerRun(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, true)
	run := failedMain()[0]
	noteMain(t, r, run)
	noteMain(t, r, run) // redelivered
	if n := f.count(); n != 1 || f.calls[0] != 7 {
		t.Fatalf("got calls %v, want run 7 once", f.calls)
	}
	// The re-run's own failure is never re-run.
	again := run
	again.Attempt = 2
	noteMain(t, r, again)
	if n := f.count(); n != 1 {
		t.Fatalf("a failed re-run was re-run: %d calls", n)
	}

	// After a restart (a new router, nothing in memory), the code host
	// lists the run at attempt 2: a redelivered first failure isn't re-run.
	r2, f2, _ := rerunRouter(t, true)
	f2.runs[0].Attempt = 2
	noteMain(t, r2, run)
	// Nor while the code host lists it going again.
	r3, f3, _ := rerunRouter(t, true)
	f3.runs[0].Status, f3.runs[0].Result = codehost.RunRunning, ""
	noteMain(t, r3, run)
	if f2.count()+f3.count() != 0 {
		t.Fatalf("after a restart: %d and %d re-run calls, want none", f2.count(), f3.count())
	}
}

func TestRerunOnlyMainsNewestCommit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit func(*rerunFake, *codehost.Run)
	}{
		{"an older commit", func(f *rerunFake, _ *codehost.Run) { f.head = "newer000123456789" }},
		{"head unreadable", func(f *rerunFake, _ *codehost.Run) { f.headErr = errors.New("down") }},
		{"a pull request's branch", func(_ *rerunFake, run *codehost.Run) { run.Branch = "agent/fix" }},
		{"a check run", func(_ *rerunFake, run *codehost.Run) { run.Kind = codehost.KindCheck }},
		{"a pass", func(_ *rerunFake, run *codehost.Run) { run.Result, run.Failure = codehost.RunPassed, "" }},
		{"no commit", func(_ *rerunFake, run *codehost.Run) { run.SHA = "" }},
	} {
		r, f, _ := rerunRouter(t, true)
		run := failedMain()[0]
		c.edit(f, &run)
		noteMain(t, r, run)
		if n := f.count(); n != 0 {
			t.Errorf("%s: %d re-run calls, want none", c.name, n)
		}
	}
}

func TestRerunHoldsTheFixerAndMainStaysBroken(t *testing.T) {
	t.Parallel()
	r, f, clock := rerunRouter(t, true)
	noteMain(t, r, failedMain()[0])
	if f.count() != 1 {
		t.Fatalf("got %d re-run calls, want 1", f.count())
	}
	// The code host doesn't list the re-run yet: the fixer waits.
	if st := mainStatus(t, r); !st.MainRed || !st.MainCIRunning {
		t.Errorf("re-run asked for: red %v, CI running %v; want red and the fixer waiting", st.MainRed, st.MainCIRunning)
	}
	// The re-run goes: the code host lists the run unfinished, and the run
	// before it passed. Main still counts as broken for new work.
	started := *clock
	f.runs[0].Status, f.runs[0].Result, f.runs[0].Attempt, f.runs[0].Started = codehost.RunRunning, "", 2, started
	st := mainStatus(t, r)
	if !st.MainRed || !st.MainCIRunning {
		t.Errorf("re-run going: red %v, CI running %v; want red and the fixer waiting", st.MainRed, st.MainCIRunning)
	}
	if res, _ := r.Next(context.Background(), "acme/app", "builder-2"); res.Status == Assigned && res.Task != nil && res.Task.Ref != FixMainRef {
		t.Errorf("re-run going: next_task handed out %s; want new work held", res.Task.Ref)
	}
	// 30 minutes and it hasn't finished: the fixer starts, main stays red.
	*clock = clock.Add(rerunWait)
	if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
		t.Errorf("after 30 minutes: red %v, CI running %v; want red and the fixer free to start", st.MainRed, st.MainCIRunning)
	}
}

func TestRerunPassesTurnsMainGreen(t *testing.T) {
	t.Parallel()
	r, f, clock := rerunRouter(t, true)
	if e := noteMain(t, r, failedMain()[0]); e == nil || e.Kind != events.MainRed {
		t.Fatalf("first failure: got %+v, want main_red", e)
	}
	*clock = clock.Add(5 * time.Minute)
	pass := failedMain()[0]
	pass.Result, pass.Failure, pass.Attempt = codehost.RunPassed, "", 2
	f.runs[0] = pass
	if e := noteMain(t, r, pass); e == nil || e.Kind != events.MainGreen {
		t.Fatalf("re-run passed: got %+v, want main_green", e)
	}
	if st := mainStatus(t, r); st.MainRed || st.MainCIRunning {
		t.Errorf("re-run passed: red %v, CI running %v; want green", st.MainRed, st.MainCIRunning)
	}
	if f.count() != 1 {
		t.Errorf("got %d re-run calls, want 1", f.count())
	}
}

func TestRerunFailsStartsTheFixer(t *testing.T) {
	t.Parallel()
	r, f, clock := rerunRouter(t, true)
	noteMain(t, r, failedMain()[0])
	*clock = clock.Add(5 * time.Minute)
	started := now
	fail := failedMain()[0]
	fail.Attempt, fail.Started = 2, started
	// Listed failed before its delivery comes: the fixer starts already.
	f.runs[0] = fail
	if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
		t.Errorf("re-run failed (listed): red %v, CI running %v; want red and the fixer free to start", st.MainRed, st.MainCIRunning)
	}
	// And once delivered.
	noteMain(t, r, fail)
	if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
		t.Errorf("re-run failed: red %v, CI running %v; want red and the fixer free to start", st.MainRed, st.MainCIRunning)
	}
}

func TestRerunNotAllowedStartsTheFixer(t *testing.T) {
	t.Parallel()
	for _, res := range []codehost.RerunResult{codehost.RerunNotAllowed, codehost.RerunFailed} {
		r, f, _ := rerunRouter(t, true)
		f.result = res
		run := failedMain()[0]
		noteMain(t, r, run)
		if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
			t.Errorf("%s: red %v, CI running %v; want red and the fixer free to start", res, st.MainRed, st.MainCIRunning)
		}
		noteMain(t, r, run) // redelivered: not asked again
		if f.count() != 1 {
			t.Errorf("%s: %d re-run calls, want 1", res, f.count())
		}
	}
}

func TestRerunAfterRestartHoldsAtMost30Minutes(t *testing.T) {
	t.Parallel()
	// A re-run going that this copy didn't ask for (asked before a
	// restart): with the setting on it holds the fixer for 30 minutes from
	// its start, not the 2 hours a person's re-run holds.
	r, f, clock := rerunRouter(t, true)
	started := now.Add(-time.Minute)
	f.runs[0].Status, f.runs[0].Attempt, f.runs[0].Started = codehost.RunRunning, 2, started
	if st := mainStatus(t, r); !st.MainRed || !st.MainCIRunning {
		t.Errorf("re-run going: red %v, CI running %v; want the fixer waiting", st.MainRed, st.MainCIRunning)
	}
	*clock = started.Add(rerunWait)
	if st := mainStatus(t, r); st.MainCIRunning {
		t.Error("a re-run going for 30 minutes still holds the fixer")
	}
	// With the setting off, a person's re-run holds as before.
	r.Config.CI.RerunFailedOnMain = false
	if st := mainStatus(t, r); !st.MainCIRunning {
		t.Error("setting off: a person's re-run no longer holds the fixer")
	}
}

// The GitHub client is a code host that can re-run and read the head.
var (
	_ MainRerunner = (*github.Client)(nil)
	_ branchHeader = (*github.Client)(nil)
)

// rerunNote is one call of Router.RerunRefused.
type rerunNote struct {
	repo    string
	refused bool
	at      time.Time
}

// noteRerunsTo has r tell each re-run's outcome to the list it returns.
func noteRerunsTo(r *Router) func() []rerunNote {
	var mu sync.Mutex
	var got []rerunNote
	r.RerunRefused = func(_ context.Context, repo string, refused bool, at time.Time) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, rerunNote{repo, refused, at})
	}
	return func() []rerunNote {
		mu.Lock()
		defer mu.Unlock()
		return append([]rerunNote(nil), got...)
	}
}

// A re-run the code host refuses as not allowed is told to RerunRefused
// (Setup's row), and main is still red with the fixer free to start; a
// later re-run that is accepted clears it. Other failures, and no re-run
// asked for, tell nothing.
func TestRerunRefusedIsNoted(t *testing.T) {
	t.Parallel()
	r, f, clock := rerunRouter(t, true)
	notes := noteRerunsTo(r)
	f.result = codehost.RerunNotAllowed
	noteMain(t, r, failedMain()[0])
	if got := notes(); len(got) != 1 || got[0] != (rerunNote{"acme/app", true, now}) {
		t.Fatalf("not allowed: told %+v, want one refusal", got)
	}
	if st := mainStatus(t, r); !st.MainRed || st.MainCIRunning {
		t.Errorf("not allowed: red %v, CI running %v; want red and the fixer free to start", st.MainRed, st.MainCIRunning)
	}
	noteMain(t, r, failedMain()[0]) // redelivered: not asked, nothing told
	if got := notes(); len(got) != 1 {
		t.Fatalf("redelivered: told %d times, want once", len(got))
	}

	// The permission accepted since: the next failing run is re-run, and
	// that clears the refusal.
	*clock = clock.Add(time.Hour)
	f.result = codehost.RerunStarted
	next := codehost.Run{ID: "9", Name: "ci", Branch: "main", SHA: rerunSHA, Event: "push", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1, Created: clock.Add(-time.Minute)}
	f.runs = append([]codehost.Run{next}, f.runs...)
	noteMain(t, r, next)
	if got := notes(); len(got) != 2 || got[1] != (rerunNote{"acme/app", false, *clock}) {
		t.Fatalf("accepted: told %+v, want the refusal cleared", got)
	}
}

func TestRerunOtherFailureTellsNothing(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, true)
	notes := noteRerunsTo(r)
	f.result = codehost.RerunFailed
	noteMain(t, r, failedMain()[0])
	if f.count() != 1 || len(notes()) != 0 {
		t.Fatalf("failed: %d calls, told %+v; want one call and nothing told", f.count(), notes())
	}
	// Off: no re-run, nothing told.
	off, _, _ := rerunRouter(t, false)
	offNotes := noteRerunsTo(off)
	noteMain(t, off, failedMain()[0])
	if len(offNotes()) != 0 {
		t.Fatalf("off: told %+v", offNotes())
	}
}

// A lock or a stricter off above holds the re-run off, whatever the
// repository's own file says (#29).
func TestRerunHeldOffIgnoresTheRepositorysFile(t *testing.T) {
	t.Parallel()
	r, f, _ := rerunRouter(t, false)
	r.Config.CI.RerunFailedOnMainHeldOff = true
	r.RerunOn = func(context.Context, string) bool { return true }
	noteMain(t, r, failedMain()[0])
	if n := f.count(); n != 0 {
		t.Fatalf("held off above, file says on: %d re-run calls, want none", n)
	}
	if r.RerunOnFor(context.Background(), "acme/app") {
		t.Error("RerunOnFor says on while a lock holds it off")
	}
}
