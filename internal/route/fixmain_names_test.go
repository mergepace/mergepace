package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A failing deploy with the tests green hands out a fix-main task worded
// for the deploy, never "fix the tests" (#309): Mergepace can't tell a
// test run from any other run on main, so the task names the run that
// failed.
func TestFixMainNamesTheFailingRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	f.runs = []codehost.Run{
		{ID: "51", Name: "deploy", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "fedcba9876543210", Created: now.Add(-time.Minute)},
		{ID: "50", Name: "deploy", Result: codehost.RunPassed, Created: now.Add(-time.Hour)},
		{ID: "52", Name: "ci", Result: codehost.RunPassed, SHA: "fedcba9876543210", Created: now.Add(-time.Minute)},
	}
	r := newRouter(t, f)
	for name, get := range map[string]func() (Result, error){
		"claim_task": func() (Result, error) { return r.Claim(ctx, "acme/app", "builder-1", FixMainRef, nil) },
		"next_task":  func() (Result, error) { return r.Next(ctx, "acme/app", "builder-1") },
	} {
		res, err := get()
		if err != nil || res.Status != Assigned || res.Task == nil || res.Task.Ref != FixMainRef {
			t.Fatalf("%s: %+v %v, want the fix-main task", name, res, err)
		}
		task := res.Task
		if task.Title != `Fix "deploy" on main` {
			t.Errorf("%s: title %q, want it to name the deploy", name, task.Title)
		}
		if !strings.HasPrefix(task.Body, `Find why "deploy" fails on main, fix it`) {
			t.Errorf("%s: body %q, want it to start with the deploy", name, task.Body)
		}
		if !strings.HasPrefix(task.DoneWhen, `"deploy" passes on main again.`) {
			t.Errorf("%s: done when %q, want the deploy passing", name, task.DoneWhen)
		}
		for _, s := range []string{task.Title, task.Body, task.DoneWhen, res.Reason} {
			if strings.Contains(strings.ToLower(s), "test") {
				t.Errorf("%s: %q says tests fail, but only the deploy does", name, s)
			}
		}
	}
}

// fixMainTask names every failing run (up to maxFailingNames), and says
// what it always said when no run has a name or none is known.
func TestFixMainTaskWords(t *testing.T) {
	t.Parallel()
	two := fixMainTask(&snapshot{failing: []codehost.Run{{ID: "1", Name: "ci"}, {ID: "2", Name: "deploy"}}}, "")
	if two.Title != `Fix "ci" and "deploy" on main` || !strings.HasPrefix(two.Body, `Find why "ci" and "deploy" fail on main,`) ||
		!strings.HasPrefix(two.DoneWhen, `"ci" and "deploy" pass on main again.`) {
		t.Errorf("two runs: %+v", two)
	}
	odd := fixMainTask(&snapshot{failing: []codehost.Run{{ID: "1", Name: "say \"hi\"\nnext"}}}, "")
	if odd.Title != `Fix "say \"hi\" next" on main` {
		t.Errorf("a name from the git host is quoted and kept on one line: %q", odd.Title)
	}
	for name, snap := range map[string]*snapshot{"no snapshot": nil, "no names": {failing: []codehost.Run{{ID: "1"}}}} {
		task := fixMainTask(snap, "")
		if task.Title != fixMainTitle || !strings.HasPrefix(task.Body, fixMainSteps) || task.DoneWhen != fixMainDone {
			t.Errorf("%s: %+v, want the old words", name, task)
		}
	}
}

// Status names main's failing runs for Today (#309), none while green.
func TestStatusNamesTheFailingRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	f.runs = redRunsWithIDs()
	st, err := newRouter(t, f).Status(ctx, "acme/app")
	if err != nil || !st.MainRed || strings.Join(st.MainFailing, ",") != "test,lint" {
		t.Fatalf("red: %v %+v", err, st.MainFailing)
	}
	st, err = newRouter(t, baseFake()).Status(ctx, "acme/app")
	if err != nil || st.MainRed || st.MainFailing != nil {
		t.Fatalf("green: %v %+v", err, st.MainFailing)
	}
}
