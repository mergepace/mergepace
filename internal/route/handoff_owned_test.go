package route

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// #6643: a hand-off's pull request, opened by Mergepace's own App (an
// unlisted "…[bot]" account), is its task's builder's own when the
// ListedPull hook says so: the claim is granted with it as Own, so a
// builder started to fix it or report its checks isn't refused. Without
// the hook, or for another pull request of that account, it blocks the
// files as before.
func TestClaimOwnsAHandoffPull(t *testing.T) {
	f := baseFake()
	f.open = []github.PullRequest{
		samePull(15, "feat/43-x", "mergepace-app[bot]", 43),
		samePull(16, "feat/44-x", "mergepace-app[bot]", 44),
	}
	f.files = map[int][]string{15: {"api/h.go"}, 16: {"api/i.go"}}
	handoff := func(_ context.Context, _ string, p codehost.Change, _ config.Config) bool { return p.Number == 15 }
	for _, c := range []struct {
		name   string
		hook   bool
		task   string
		path   string
		status string
		own    int
	}{
		{"no hook", false, "#43", "api/h.go", Conflict, 0},
		{"the hand-off's pull request", true, "#43", "api/h.go", Assigned, 15},
		{"the App's other pull request", true, "#44", "api/i.go", Conflict, 0},
	} {
		r := newRouter(t, f)
		if c.hook {
			r.ListedPull = handoff
		}
		res, err := r.Claim(context.Background(), "acme/app", "octo/builder-1", c.task, []string{c.path})
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		if res.Own != nil {
			got = res.Own.Number
		}
		if res.Status != c.status || got != c.own {
			t.Errorf("%s: got %s own #%d (%q), want %s own #%d", c.name, res.Status, got, res.Reason, c.status, c.own)
		}
	}
}
