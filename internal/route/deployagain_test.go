package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A deploy that failed once may have been a hiccup. One that failed again,
// on its re-run or on the next commit, is handed out as the fix-main task,
// so main isn't left waiting for a person.
func TestDeployThatFailsAgainGetsAFixer(t *testing.T) {
	t.Parallel()
	const ci, deploy = ".github/workflows/ci.yml", ".github/workflows/deploy.yml"
	at := now.Add(-time.Hour)
	run := func(id, sha string, ago time.Duration, attempt int, result codehost.RunResult) codehost.Run {
		r := codehost.Run{ID: id, Name: "deploy", SHA: sha, Branch: "main", Status: codehost.RunFinished, Result: result,
			Event: "push", WorkflowPath: deploy, Attempt: attempt, Created: at.Add(-ago)}
		if result == codehost.RunFailed {
			r.Failure = codehost.FailureTests
		}
		return r
	}
	const m = time.Minute
	failed, passed, cancelled := codehost.RunFailed, codehost.RunPassed, codehost.RunCancelled
	tests := []struct {
		name  string
		runs  []codehost.Run
		fixer bool
	}{
		{"failed once", []codehost.Run{run("3", "c3", 0, 1, failed), run("2", "c2", m, 1, passed)}, false},
		{"attempts not counted by the host", []codehost.Run{run("3", "c3", 0, 0, failed)}, false},
		{"failed again on its re-run", []codehost.Run{run("3", "c3", 0, 2, failed), run("2", "c2", m, 1, passed)}, true},
		{"failed on two commits in a row", []codehost.Run{run("3", "c3", 0, 1, failed), run("2", "c2", m, 1, failed)}, true},
		{"a cancelled run between them", []codehost.Run{run("3", "c3", 0, 1, failed), run("2", "c2", m, 1, cancelled), run("1", "c1", 2*m, 1, failed)}, true},
		{"passed between them", []codehost.Run{run("3", "c3", 0, 1, failed), run("2", "c2", m, 1, passed), run("1", "c1", 2*m, 1, failed)}, false},
		{"two runs of one commit", []codehost.Run{run("3", "c3", 0, 1, failed), run("2", "c3", m, 1, failed)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := baseFake()
			f.runs = tc.runs
			r := newRouter(t, f)
			r.PullWorkflows = pullPaths{paths: []string{ci}}
			st, err := r.Status(context.Background(), "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			if !st.MainRed || st.MainDeployOnly == tc.fixer {
				t.Fatalf("status: red %v, deploy only %v; want red, deploy only %v", st.MainRed, st.MainDeployOnly, !tc.fixer)
			}
			res, err := r.Next(context.Background(), "acme/app", "builder-1")
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Task != nil && res.Task.Ref == FixMainRef; got != tc.fixer {
				t.Fatalf("fix-main handed out: %v, want %v (%+v)", got, tc.fixer, res)
			}
		})
	}
}
