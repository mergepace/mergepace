package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/config"
)

// hostOnly is the made-up code host with nothing but code: it lists no
// issues (no IssueList).
type hostOnly struct{ host *codehosttest.Fake }

func (h hostOnly) DefaultBranch(context.Context, string, string) (string, error) { return "main", nil }
func (h hostOnly) OpenChanges(ctx context.Context, _, _ string) ([]codehost.Change, error) {
	return h.host.OpenChanges(ctx, "repo-1")
}
func (h hostOnly) PullFiles(ctx context.Context, _, _ string, n int) ([]string, error) {
	files, err := h.host.ChangeFiles(ctx, "repo-1", n)
	return files.Paths, err
}
func (h hostOnly) ChangesActiveSince(context.Context, string, string, time.Time) ([]codehost.Change, error) {
	return nil, nil
}
func (h hostOnly) CIRuns(ctx context.Context, _, _, branch string, n int) ([]codehost.Run, error) {
	return h.host.BranchRuns(ctx, "repo-1", branch, n)
}
func (h hostOnly) QueuedRuns(context.Context, string, string) (int, error) { return 0, nil }

// A code host with no issues gives its tasks from a connected tracker, and
// GitHub's issues are never asked for, switched on or not.
func TestCodeHostWithoutIssues(t *testing.T) {
	t.Parallel()
	host := codehosttest.NewFake()
	host.AddRepo("repo-1", "acme/app")
	r := newRouter(t, baseFake())
	r.Src = hostOnly{host}
	for _, on := range [][]string{nil, {config.SourceGitHub}} {
		cfg := config.Default()
		cfg.Tasks.Sources = on
		if got := r.sources("acme/app", cfg); len(got) != 0 {
			t.Errorf("sources %v: %v, want none", on, got)
		}
	}
	tracker := trackerSource{trackerOf("tracker", "ENG-1"), true, nil}
	r.TaskSources = []TaskSource{GitHubIssues{}, tracker}
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task == nil || res.Task.SourceName != tracker.Name() {
		t.Fatalf("with a connected tracker: %+v, %v; want its task", res, err)
	}
}
