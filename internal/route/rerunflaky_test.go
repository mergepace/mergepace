package route

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// flakyRerunFake is a code host that lists one commit's runs and re-runs
// failed jobs, counting the re-run calls (pullRerunFake's).
type flakyRerunFake struct {
	*pullRerunFake
	runs    []codehost.Run
	runsErr error
}

func (f *flakyRerunFake) CICommitRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return f.runs, f.runsErr
}

func (f *flakyRerunFake) ids() []int64 {
	f.rerunCalls.mu.Lock()
	defer f.rerunCalls.mu.Unlock()
	return append([]int64(nil), f.calls...)
}

func flakyRun(id int64, conclusion string, attempt int) codehost.Run {
	return ended(codehost.Run{ID: strconv.FormatInt(id, 10), Name: "ci", SHA: rerunSHA, Event: "pull_request", Status: codehost.RunFinished, Attempt: attempt}, conclusion)
}

func flakyRouter(t *testing.T, on bool, runs ...codehost.Run) (*Router, *flakyRerunFake) {
	t.Helper()
	f := &flakyRerunFake{pullRerunFake: &pullRerunFake{fake: baseFake(), rerunCalls: rerunCalls{result: codehost.RerunStarted}}, runs: runs}
	r := newRouter(t, f.fake)
	r.Src = f
	r.Config.CI.RerunReportedFlakyOnPulls = on
	return r, f
}

// Only the head's finished first-attempt failed runs are re-run, once.
func TestRerunReportedFlakyRerunsTheFailedRuns(t *testing.T) {
	t.Parallel()
	pending := flakyRun(4, "", 1)
	pending.Status = codehost.RunRunning
	other := flakyRun(5, "failure", 1)
	other.SHA = "deadbeef00000000"
	check := flakyRun(6, "failure", 0)
	check.Kind = codehost.KindCheck
	r, f := flakyRouter(t, true, flakyRun(1, "failure", 1), flakyRun(2, "success", 1), flakyRun(3, "failure", 0), pending, other, check)
	claims := 0
	got, err := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, func() bool { claims++; return true })
	if err != nil || got != FlakyRerunStarted {
		t.Fatalf("got %q err %v, want started", got, err)
	}
	if ids := f.ids(); len(ids) != 2 || ids[0] != 1 || ids[1] != 3 || claims != 1 {
		t.Fatalf("re-ran %v with %d claims, want runs 1 and 3 with one claim", ids, claims)
	}
}

// Every refusal writes nothing and takes no claim (fail closed).
func TestRerunReportedFlakyWritesNothingWhenItMayNot(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		on    bool
		runs  []codehost.Run
		err   error
		claim bool
		want  FlakyRerun
	}{
		"setting off":              {false, []codehost.Run{flakyRun(1, "failure", 1)}, nil, true, FlakyRerunOff},
		"runs unread":              {true, nil, errors.New("down"), true, FlakyRerunUnread},
		"already re-run by anyone": {true, []codehost.Run{flakyRun(1, "failure", 2)}, nil, true, FlakyRerunDone},
		"a second attempt beside":  {true, []codehost.Run{flakyRun(1, "failure", 1), flakyRun(2, "success", 2)}, nil, true, FlakyRerunDone},
		"nothing failed":           {true, []codehost.Run{flakyRun(1, "success", 1)}, nil, true, FlakyRerunNothing},
		"still running":            {true, []codehost.Run{{ID: "1", SHA: rerunSHA, Status: codehost.RunRunning, Attempt: 1}}, nil, true, FlakyRerunNothing},
		"asked before (claim)":     {true, []codehost.Run{flakyRun(1, "failure", 1)}, nil, false, FlakyRerunDone},
	} {
		r, f := flakyRouter(t, c.on, c.runs...)
		f.runsErr = c.err
		claimed := false
		got, _ := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, func() bool { claimed = true; return c.claim })
		if got != c.want || len(f.ids()) != 0 {
			t.Errorf("%s: got %q with %d calls, want %q and none", name, got, len(f.ids()), c.want)
		}
		if claimed && c.claim {
			t.Errorf("%s: took the saved claim though nothing was re-run", name)
		}
	}
}

// The repository's own file turns it on too; a code host that can't list a
// commit's runs re-runs nothing.
func TestRerunReportedFlakyOwnFileAndSource(t *testing.T) {
	t.Parallel()
	r, f := flakyRouter(t, false, flakyRun(1, "failure", 1))
	own := func(context.Context, string) bool { return true }
	if got, err := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, own, yes); got != FlakyRerunStarted || err != nil || len(f.ids()) != 1 {
		t.Fatalf("own file on: got %q err %v calls %d", got, err, len(f.ids()))
	}
	plain, _ := flakyRouter(t, true, flakyRun(1, "failure", 1))
	plain.Src = &pullRerunFake{fake: baseFake(), rerunCalls: rerunCalls{result: codehost.RerunStarted}}
	if got, _ := plain.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, yes); got != FlakyRerunOff {
		t.Fatalf("a source without CommitRuns: got %q, want off", got)
	}
}

// A refusal for permission says so and stops at the first run.
func TestRerunReportedFlakyNotAllowed(t *testing.T) {
	t.Parallel()
	r, f := flakyRouter(t, true, flakyRun(1, "failure", 1), flakyRun(2, "failure", 1))
	f.result = codehost.RerunNotAllowed
	got, _ := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, yes)
	if got != FlakyRerunNotAllowed || len(f.ids()) != 1 {
		t.Fatalf("got %q with calls %v, want not_allowed after one call", got, f.ids())
	}
}
