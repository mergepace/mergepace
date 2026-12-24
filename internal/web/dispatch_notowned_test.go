package web

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// #228: the dispatcher names a pull request Mergepace's own App wrote that
// needs a builder but isn't a hand-off on record, instead of skipping it.
// A known hand-off (a builder owns it), a person's, a setup branch, a
// draft, an older head and one that needs nothing are left out.
func TestNotOwnedAppPull(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	app.appLogin = func(context.Context) string { return "mergepace-app[bot]" }
	pull := func(author, ref string) github.PullRequest {
		var p github.PullRequest
		p.Number, p.User.Login, p.Head.Ref, p.Head.SHA = 42, author, ref, "abc123"
		p.Base.Repo, p.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		return p
	}
	failing := mergeAnswer{Head: "abc123", CI: github.ChecksFailing}
	ctx := context.Background()
	for name, c := range map[string]struct {
		p    github.PullRequest
		ans  mergeAnswer
		want bool
	}{
		"app's, no record, failing": {pull("mergepace-app[bot]", "feat/12-a"), failing, true},
		"app's, changes asked":      {pull("Mergepace-App[bot]", "feat/12-a"), mergeAnswer{Head: "abc123", changesAsked: true}, true},
		"person's":                  {pull("octo", "feat/12-a"), failing, false},
		"setup branch":              {pull("mergepace-app[bot]", "mergepace/usage-report"), failing, false},
		"draft":                     {pull("mergepace-app[bot]", "feat/12-a"), mergeAnswer{Head: "abc123", CI: github.ChecksFailing, Draft: true}, false},
		"older head":                {pull("mergepace-app[bot]", "feat/12-a"), mergeAnswer{Head: "old999", CI: github.ChecksFailing}, false},
		"needs nothing":             {pull("mergepace-app[bot]", "feat/12-a"), mergeAnswer{Head: "abc123", CI: github.ChecksPending}, false},
	} {
		if got := app.notOwnedAppPull(ctx, "acme/app", c.p.Neutral(), c.ans); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.HandoffPROpened, PR: 42, Task: "#12", Detail: "feat/12-a"})
	if app.notOwnedAppPull(ctx, "acme/app", pull("mergepace-app[bot]", "feat/12-a").Neutral(), failing) {
		t.Fatal("a hand-off on record is named as one no builder may own")
	}
}
