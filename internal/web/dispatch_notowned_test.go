package web

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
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

// #927: any other bot's pull request that needs a fix and that no builder
// may own is named too; a person's, a fork's, the app's own, a draft and
// one that needs nothing are not.
func TestNotOwnedBotPull(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	app.appLogin = func(context.Context) string { return "mergepace-app[bot]" }
	pull := func(author, ref string, fork bool) github.PullRequest {
		var p github.PullRequest
		p.Number, p.User.Login, p.Head.Ref, p.Head.SHA = 42, author, ref, "abc123"
		p.Base.Repo, p.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		if fork {
			p.Head.Repo = &github.Repo{FullName: "other/app"}
		}
		return p
	}
	failing := mergeAnswer{Head: "abc123", CI: github.ChecksFailing}
	asked := mergeAnswer{Head: "abc123", changesAsked: true}
	ctx := context.Background()
	for name, c := range map[string]struct {
		p    github.PullRequest
		ans  mergeAnswer
		want bool
	}{
		"bot's, failing":       {pull("dependabot[bot]", "dependabot/go/x", false), failing, true},
		"bot's, changes":       {pull("Dependabot[bot]", "dependabot/go/x", false), asked, true},
		"bot's, needs nothing": {pull("dependabot[bot]", "dependabot/go/x", false), mergeAnswer{Head: "abc123", CI: github.ChecksPending}, false},
		"bot's, draft":         {pull("dependabot[bot]", "dependabot/go/x", false), mergeAnswer{Head: "abc123", CI: github.ChecksFailing, Draft: true}, false},
		"bot's, fork":          {pull("dependabot[bot]", "dependabot/go/x", true), failing, false},
		"the app's own":        {pull("mergepace-app[bot]", "feat/12-a", false), failing, false},
		"person's":             {pull("octo", "feat/12-a", false), failing, false},
	} {
		if got := notOwnedBotPull(c.p.Neutral(), c.ans, app.appAuthoredPull(ctx, c.p.Neutral())); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// #976 (from #1037): a bot's pull request that isn't an agent's (a
// dependency updater's) that needs a fix is named by the dispatcher too,
// though it is skipped as a person's before the agents' are looked at; a
// person's, a fork's and one that needs nothing are not.
func TestRepoFactsNotOwnedBotNotAgent(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	pull := func(n int, login, from string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"%s","updated_at":"%s","head":{"ref":"dependabot/go/x-%d","sha":"h%d","repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":%q,"type":"Bot"}}`,
			n, dts(-48*time.Hour), dts(-time.Hour), n, n, from, login)
	}
	h.set(func() {
		h.pulls = []string{pull(1, "dependabot[bot]", "acme/app"), pull(2, "octo", "acme/app"), pull(3, "dependabot[bot]", "someone/app"), pull(4, "dependabot[bot]", "acme/app")}
	})
	for n := 1; n <= 3; n++ {
		h.app.keepAnswer(answer(n, fmt.Sprintf("h%d", n), github.ChecksFailing, mergerule.ReviewerAgent, false))
	}
	h.app.keepAnswer(answer(4, "h4", github.ChecksPending, mergerule.ReviewerAgent, false))
	if f := h.facts(t); !slices.Equal(f.NotOwnedBot, []int{1}) {
		t.Fatalf("named %v, want only #1 (the updater's failing pull request)", f.NotOwnedBot)
	}
}
