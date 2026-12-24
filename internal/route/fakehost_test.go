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
