package route

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
)

// checksFake is a git host whose branch also has check runs and commit
// statuses (#1012). runsErr fails BranchRuns; checksErr fails
// BranchChecks.
type checksFake struct {
	*fake
	checks    []codehost.Run
	runsErr   error
	checksErr error
	skip      string
	actions   bool
	lost      bool // RunnerLost's answer for every run
	lostReads int
}

func (f *checksFake) CIRuns(ctx context.Context, owner, name, branch string, n int) ([]codehost.Run, error) {
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	return f.fake.CIRuns(ctx, owner, name, branch, n)
}

func (f *checksFake) CIChecks(_ context.Context, _, _, _, skip string, actions bool) ([]codehost.Run, error) {
	f.skip, f.actions = skip, actions
	return f.checks, f.checksErr
}

func (f *checksFake) CIRunnerLost(context.Context, string, string, string, int) (bool, error) {
	f.lostReads++
	return f.lost, nil
}

// checksRouter's clock is newRouter's, or a minute after the newest run
// when the runs are later (as TestRerunOfFailedRunOnMain's 13 Nov runs
// are), so no run is in the future and ciRunningMax counts as in real use.
func checksRouter(t *testing.T, runs, checks []codehost.Run) (*Router, *checksFake) {
	t.Helper()
	f := baseFake()
	f.runs = runs
	cf := &checksFake{fake: f, checks: checks}
	r := newRouter(t, f)
	r.Src = cf
	newest := now
	for _, run := range append(append([]codehost.Run(nil), runs...), checks...) {
		if run.Created.After(newest) {
			newest = run.Created
		}
		if run.Started.After(newest) {
			newest = run.Started
		}
	}
	if newest.After(now) {
		clock := newest.Add(time.Minute)
		r.Now = func() time.Time { return clock }
	}
	return r, cf
}

func TestMainRedFromChecksAndStatuses(t *testing.T) {
	ctx := context.Background()
	failedStatus := []codehost.Run{
		{ID: "9", Kind: codehost.KindStatus, Name: "ci/jenkins", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "abcdef1234567", Created: now.Add(-time.Minute), WebURL: "https://jenkins.example/job/1"},
		{ID: "8", Kind: codehost.KindStatus, Name: "ci/jenkins", Result: codehost.RunPassed, SHA: "1111111", Created: now.Add(-time.Hour)},
	}
	failedCheck := []codehost.Run{
		{ID: "7", Kind: codehost.KindCheck, Name: "buildkite", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "abcdef1234567", Created: now.Add(-time.Minute)},
	}
	passing := []codehost.Run{
		{ID: "6", Kind: codehost.KindStatus, Name: "ci/jenkins", Result: codehost.RunPassed, Created: now.Add(-time.Minute)},
		{ID: "5", Kind: codehost.KindCheck, Name: "buildkite", Result: codehost.RunPassed, Created: now.Add(-time.Minute)},
	}
	cases := map[string]struct {
		runs, checks []codehost.Run
		red          bool
		lists        []string
	}{
		"statuses only":                {checks: failedStatus, red: true, lists: []string{"- ci/jenkins: commit abcdef1", "https://jenkins.example/job/1"}},
		"check runs only":              {checks: failedCheck, red: true, lists: []string{"- buildkite: commit abcdef1"}},
		"both":                         {checks: append(append([]codehost.Run{}, failedStatus...), failedCheck...), red: true, lists: []string{"- ci/jenkins", "- buildkite"}},
		"workflow runs and statuses":   {runs: redRuns(), checks: passing, red: true, lists: []string{"- ci: 2026-"}},
		"all passing":                  {runs: []codehost.Run{{Name: "ci", Result: codehost.RunPassed, Created: now}}, checks: passing},
		"a status passed again":        {checks: append([]codehost.Run{{ID: "10", Kind: codehost.KindStatus, Name: "ci/jenkins", Result: codehost.RunPassed, Created: now}}, failedStatus...)},
		"a status named like workflow": {runs: redRuns(), checks: []codehost.Run{{Kind: codehost.KindStatus, Name: "ci", Result: codehost.RunPassed, Created: now}}, red: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, cf := checksRouter(t, tc.runs, tc.checks)
			st, err := r.Status(ctx, "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			if st.MainRed != tc.red {
				t.Fatalf("main red %v, want %v", st.MainRed, tc.red)
			}
			if cf.skip != ownCheck || cf.actions {
				t.Fatalf("checks read leaving out %q, actions %v: want Mergepace's own check and no Actions checks", cf.skip, cf.actions)
			}
			res, err := r.Next(ctx, "acme/app", "builder-1")
			if err != nil {
				t.Fatal(err)
			}
			if !tc.red {
				if res.Task != nil && res.Task.Ref == FixMainRef {
					t.Fatal("fix-main handed out while main passes")
				}
				return
			}
			if res.Status != Assigned || res.Task == nil || res.Task.Ref != FixMainRef {
				t.Fatalf("got %+v, want the fix-main task", res)
			}
			for _, want := range tc.lists {
				if !strings.Contains(res.Task.Body, want) {
					t.Errorf("fix-main body lacks %q:\n%s", want, res.Task.Body)
				}
			}
		})
	}
}

// A failing status with a workflow run whose runner was lost is a real
// failure: no jobs are read for it, and fix-main is handed out.
func TestFailingStatusIsNeverRunnerLost(t *testing.T) {
	ctx := context.Background()
	r, cf := checksRouter(t, []codehost.Run{{ID: "42", Name: "test", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}},
		[]codehost.Run{{ID: "42", Kind: codehost.KindStatus, Name: "ci/jenkins", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}})
	cf.lost = true
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !st.MainRed || st.MainRunnerLost != nil || cf.lostReads != 0 {
		t.Fatalf("main red %v, lost %+v, jobs read %d: want red, not lost, nothing read", st.MainRed, st.MainRunnerLost, cf.lostReads)
	}
}

func TestMainRunsReadErrors(t *testing.T) {
	ctx := context.Background()
	failing := []codehost.Run{{Kind: codehost.KindCheck, Name: "test", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now}}

	// Actions off (or not given to the app): the checks, Actions' own
	// included, still say main is red.
	r, cf := checksRouter(t, nil, failing)
	cf.runsErr = &github.Error{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
	if st, err := r.Status(ctx, "acme/app"); err != nil || !st.MainRed || !cf.actions {
		t.Fatalf("main red %v (err %v), Actions checks read %v: want red from the checks", st.MainRed, err, cf.actions)
	}

	// Any other failed read leaves main's state as it was: a held fix-main
	// claim isn't ended.
	for name, set := range map[string]func(*checksFake){
		"runs":   func(f *checksFake) { f.runsErr = errors.New("host down") },
		"checks": func(f *checksFake) { f.checksErr = errors.New("host down") },
		"rate limited": func(f *checksFake) {
			f.runsErr = &github.Error{Status: 403, Body: "API rate limit exceeded"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, cf := checksRouter(t, nil, nil)
			set(cf)
			r.Leases.Grant("acme/app", "builder-3", FixMainRef, nil, time.Hour, now)
			r.Status(ctx, "acme/app")
			if len(r.Leases.Active("acme/app", now)) != 1 {
				t.Fatal("the fix-main claim ended though main's results couldn't be read")
			}
		})
	}
}
