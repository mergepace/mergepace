package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// madeUpHost is fake with its CI on the made-up code host, whose run IDs
// aren't numbers: nothing about a run comes from a real vendor.
type madeUpHost struct {
	*fake
	host *codehosttest.Fake
}

func (m madeUpHost) CIRuns(ctx context.Context, _, _, branch string, n int) ([]codehost.Run, error) {
	return m.host.BranchRuns(ctx, "repo-1", branch, n)
}

func TestRedMainOnAMadeUpHost(t *testing.T) {
	t.Parallel()
	host := codehosttest.NewFake()
	host.AddRepo("repo-1", "acme/app")
	run := codehost.Run{ID: "{p-1}", Name: "pipeline", Branch: "main", SHA: "aaa111", Kind: codehost.KindCI, Status: codehost.RunFinished,
		Result: codehost.RunPassed, Attempt: 1, Created: now.Add(-time.Hour)}
	host.AddRun("repo-1", run)
	r := newRouter(t, baseFake())
	r.Src = madeUpHost{fake: baseFake(), host: host}
	if st, err := r.Status(context.Background(), "acme/app"); err != nil || st.MainRed {
		t.Fatalf("after a pass: red %v, %v; want green", st.MainRed, err)
	}
	run.ID, run.SHA, run.Result, run.Failure, run.Created = "{p-2}", "bbb222", codehost.RunFailed, codehost.FailureTests, now.Add(-time.Minute)
	host.AddRun("repo-1", run)
	r.Changed("acme/app", Change{Main: true})
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != FixMainRef || !strings.Contains(res.Task.Body, "- pipeline: run {p-2}, commit bbb222") {
		t.Fatalf("after a failure: %+v, %v; want the fix-main task naming the run", res, err)
	}
}

func (m madeUpHost) OpenChanges(ctx context.Context, _, _ string) ([]codehost.Change, error) {
	return m.host.OpenChanges(ctx, "repo-1")
}

func (m madeUpHost) PullFiles(ctx context.Context, _, _ string, n int) ([]string, error) {
	files, err := m.host.ChangeFiles(ctx, "repo-1", n)
	return files.Paths, err
}

// A change open on the made-up host keeps its files busy, and the next task
// handed out is one that doesn't touch them.
func TestTaskHandedOutOnAMadeUpHost(t *testing.T) {
	t.Parallel()
	free := func(files ...string) *Task {
		t.Helper()
		host := codehosttest.NewFake()
		host.AddRepo("repo-1", "acme/app")
		if len(files) > 0 {
			host.AddChange("repo-1", 5, "abc123", codehost.Files{Paths: files})
		}
		r := newRouter(t, baseFake())
		r.Src = madeUpHost{fake: baseFake(), host: host}
		res, err := r.Next(context.Background(), "acme/app", "builder-1")
		if err != nil {
			t.Fatal(err)
		}
		return res.Task
	}
	first := free()
	if first == nil || len(first.Paths) == 0 {
		t.Fatalf("nothing open: %+v, want a task with files", first)
	}
	if next := free(first.Paths[0]); next == nil || next.Ref == first.Ref {
		t.Fatalf("with %s's files busy: %+v, want another task", first.Ref, next)
	}
}
