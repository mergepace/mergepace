package web

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

func (p *pullSource) DefaultBranch(context.Context, string, string) (string, error) {
	return "main", nil
}

func (p *pullSource) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return nil, nil
}

func (p *pullSource) OpenPulls(context.Context, string, string) ([]github.PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]github.PullRequest(nil), p.pulls...), p.err
}

func (f *pullSource) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}

func (p *pullSource) PullFiles(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}

func (p *pullSource) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *pullSource) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}

func (p *pullSource) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return nil, nil
}

func (p *pullSource) QueuedRuns(context.Context, string, string) (int, error) { return 0, nil }

// testClock is a clock a test moves while the server reads it.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func TestHours(t *testing.T) {
	t.Parallel()

	for h, want := range map[float64]string{1: "an hour", 2: "2 hours", 1.5: "1.5 hours"} {
		if got := hours(h); got != want {
			t.Errorf("hours(%v) = %q", h, got)
		}
	}
}

// oneRule is a policy with one rule, name: when → then, and def otherwise.
func oneRule(name string, when mergerule.Cond, then string, def mergerule.Outcome) mergerule.Policy {
	return mergerule.Policy{Rules: []mergerule.Rule{{Name: name, When: when, Then: mergerule.Outcome{Kind: then}}}, Default: def}
}
