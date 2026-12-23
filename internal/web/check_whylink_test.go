package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
)

// withPublicURL gives app a public address, as a configured server has.
func withPublicURL(t *testing.T, app *Server) {
	t.Helper()
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "https://merge.example", GitHubURL: app.GitHub.BaseURL, APIURL: app.GitHub.BaseURL, HTTP: app.GitHub.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
}

// A decided check and an undecided one link the same way: details to the
// why page, a "Why:" line, then the rules line. Without a public address
// neither is added.
func TestCheckLinksToWhyPage(t *testing.T) {
	t.Parallel()

	why := "https://merge.example/r/acme/app/pr/42"
	rules := "https://merge.example/r/acme/app/rules?pr=42"
	app, _ := checkSite(t, "", "")
	undecided := &undecidedError{head: "abc123"}

	bare := app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123"})
	bareU := app.renderCheck(undecidedDraft(undecided), "acme/app", 42)
	for name, run := range map[string]string{"decided": bare.DetailsURL + bare.Output.Summary, "undecided": bareU.DetailsURL + bareU.Output.Summary} {
		if strings.Contains(run, "Why it waits") || strings.Contains(run, "merge.example") || strings.Contains(run, "See the rules") {
			t.Errorf("%s without a public address: %q", name, run)
		}
	}

	withPublicURL(t, app)
	decided := app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123"})
	undec := app.renderCheck(undecidedDraft(undecided), "acme/app", 42)
	for name, run := range map[string]struct{ url, summary string }{
		"decided":   {decided.DetailsURL, decided.Output.Summary},
		"undecided": {undec.DetailsURL, undec.Output.Summary},
	} {
		if run.url != why {
			t.Errorf("%s details %q, want %q", name, run.url, why)
		}
		if !strings.HasSuffix(run.summary, "\n\n[Why it waits]("+why+") · [See the rules]("+rules+")") {
			t.Errorf("%s summary %q: want the link to its page, then the rules link", name, run.summary)
		}
	}
}

// The links aren't part of what decides a repost: the same decision posts
// nothing new within checkSameFor, so open checks get the link only when
// they are posted for another reason.
func TestCheckWhyLinkPostsNothingNew(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "", "")
	withPublicURL(t, app)
	for i := 0; i < 2; i++ {
		app.runCheck(context.Background(), "acme/app", 42, 0)
	}
	h.mu.Lock()
	n := len(h.posted)
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d posts for one unchanged decision, want 1", n)
	}
}
