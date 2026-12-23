package route

import (
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"context"
	"errors"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/config"

	"github.com/mergepace/mergepace/internal/github"
)

// pullRerunFake is a code host that re-runs failed jobs and reads one pull
// request, counting the re-run calls.
type pullRerunFake struct {
	*fake
	mu     sync.Mutex
	calls  []int64
	result codehost.RerunResult
	pull   github.PullDetail
	getErr error
}

func (f *pullRerunFake) RerunCI(_ context.Context, _ string, runID string) (codehost.RerunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runNumber(runID))
	if f.result == codehost.RerunStarted {
		return f.result, nil
	}
	return f.result, errors.New("refused")
}

func (f *pullRerunFake) GetPull(context.Context, string, string, int) (github.PullDetail, error) {
	return f.pull, f.getErr
}

func (f *pullRerunFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func stoppedPull(t *testing.T, on bool) (*Router, *pullRerunFake) {
	t.Helper()
	f := &pullRerunFake{fake: baseFake(), result: codehost.RerunStarted}
	f.pull.State = "open"
	f.pull.Head.SHA = rerunSHA
	r := newRouter(t, f.fake)
	r.Src = f
	r.Config.CI.RerunStoppedOnPulls = on
	return r, f
}

func stoppedRun(conclusion string, attempt int) codehost.Run {
	return ended(codehost.Run{ID: "9", Name: "ci", Branch: "feat", SHA: rerunSHA, Event: "pull_request", Status: codehost.RunFinished, Attempt: attempt}, conclusion)
}

func yes() bool { return true }

func TestRerunStoppedPullCancelledAndStartupFailed(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"cancelled", "startup_failure"} {
		for _, attempt := range []int{0, 1} {
			r, f := stoppedPull(t, true)
			res, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun(c, attempt), 5, nil, yes)
			if err != nil || !asked || res != codehost.RerunStarted || f.count() != 1 {
				t.Errorf("%s attempt %d: res %q asked %v err %v calls %d, want one started re-run", c, attempt, res, asked, err, f.count())
			}
		}
	}
}

func TestRerunStoppedPullNeverRerunsOtherRuns(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*codehost.Run, *pullRerunFake){
		"failed tests": func(r *codehost.Run, _ *pullRerunFake) {
			r.Result, r.Failure = codehost.RunFailed, codehost.FailureTests
		},
		"success":      func(r *codehost.Run, _ *pullRerunFake) { r.Result, r.Failure = codehost.RunPassed, "" },
		"second try":   func(r *codehost.Run, _ *pullRerunFake) { r.Attempt = 2 },
		"older commit": func(_ *codehost.Run, f *pullRerunFake) { f.pull.Head.SHA = oldSHA },
		"closed":       func(_ *codehost.Run, f *pullRerunFake) { f.pull.State = "closed" },
		"merged":       func(_ *codehost.Run, f *pullRerunFake) { f.pull.Merged = true },
		"check run":    func(r *codehost.Run, _ *pullRerunFake) { r.Kind = codehost.KindCheck },
		"no run ID":    func(r *codehost.Run, _ *pullRerunFake) { r.ID = "" },
		"no commit":    func(r *codehost.Run, _ *pullRerunFake) { r.SHA = "" },
	}
	for name, mod := range cases {
		r, f := stoppedPull(t, true)
		run := stoppedRun("cancelled", 1)
		mod(&run, f)
		if _, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", run, 5, nil, yes); asked || err != nil || f.count() != 0 {
			t.Errorf("%s: asked %v err %v calls %d, want no call", name, asked, err, f.count())
		}
	}
}

func TestRerunStoppedPullOffMakesNoCall(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, false)
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 0 {
		t.Fatalf("off: asked %v, calls %d, want none", asked, f.count())
	}
	// A repository's own file turns it on; one that can't be read stays off.
	on := func(context.Context, string) bool { return true }
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, on, yes); !asked || f.count() != 1 {
		t.Fatalf("own file on: asked %v, calls %d, want one", asked, f.count())
	}
}

func TestRerunStoppedPullUnreadableSettingsCountAsOff(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, true)
	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("unreadable") }
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 0 {
		t.Fatalf("unreadable settings: asked %v, calls %d, want none", asked, f.count())
	}
}

func TestRerunStoppedPullFailsClosed(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, true)
	f.getErr = errors.New("down")
	if _, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || err == nil || f.count() != 0 {
		t.Fatalf("unread pull request: asked %v err %v calls %d, want an error and no call", asked, err, f.count())
	}
}

func TestRerunStoppedPullOnlyOnce(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, true)
	claimed := false
	first := func() bool { d := !claimed; claimed = true; return d }
	for range 3 {
		r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, first)
	}
	if f.count() != 1 {
		t.Fatalf("calls = %d, want 1: a saved claim keeps it once", f.count())
	}
}

func TestRerunStoppedPullRefusedIsNoted(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, true)
	f.result = codehost.RerunNotAllowed
	var refused []bool
	r.RerunRefused = func(_ context.Context, _ string, v bool, _ time.Time) { refused = append(refused, v) }
	res, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes)
	if res != codehost.RerunNotAllowed || !asked || err == nil || len(refused) != 1 || !refused[0] {
		t.Fatalf("res %q asked %v err %v refused %v, want a refusal noted", res, asked, err, refused)
	}
}

func TestStoppedRerunAskedRemembersTheHead(t *testing.T) {
	t.Parallel()
	r, _ := stoppedPull(t, true)
	if r.StoppedRerunAsked("acme/app", rerunSHA) {
		t.Fatal("asked before any re-run")
	}
	if _, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); err != nil || !asked {
		t.Fatalf("asked %v err %v", asked, err)
	}
	if !r.StoppedRerunAsked("Acme/App", rerunSHA) || r.StoppedRerunAsked("acme/app", "other") {
		t.Error("the re-run of the head should be remembered, and only that head")
	}
	var nilRouter *Router
	if nilRouter.StoppedRerunAsked("acme/app", rerunSHA) {
		t.Error("a nil router asked nothing")
	}
}
