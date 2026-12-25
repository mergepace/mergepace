package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
)

// With the GitHub App, whose webhooks bring every event about a pull
// request, the Rules page keeps a pull request's facts for its head until
// such an event (rulesKeep), not for a fixed 10 minutes: a later view
// asks the code host nothing, an event about the pull request makes the
// next view read it again, and rulesFactsKeep is the backstop.
func TestRulesFactsKeptUntilAnEvent(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, now, reads, page, _ := rulesSite(t, src)
	app.App = ghapp.New(99, testAppKey(t), app.GitHub.BaseURL)
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &inFlightHost{inner: inner}
	app.GitHub.HTTP.Transport = host
	_ = h
	// view loads the page and waits for the background read it may start
	// (the Rules snapshot, which settleBackground does not wait for), so the
	// counts below see that read and no more (#6284).
	view := func(path string) string {
		t.Helper()
		body := page(path)
		app.WaitRulesReads()
		settleBackground(t, app)
		return body
	}
	// The calls about #42 itself: the page's own reads (who may change
	// the rules, the repository's settings) are kept apart.
	calls := func() int {
		host.mu.Lock()
		defer host.mu.Unlock()
		n := 0
		for _, c := range host.calls {
			if strings.Contains(c, "/pulls/42") || strings.Contains(c, "abc123") || strings.Contains(c, "/issues/42") || strings.Contains(c, "/alerts") {
				n++
			}
		}
		return n
	}

	view("/r/acme/app/rules")
	if *reads != 1 {
		t.Fatalf("cold view read #42 %d times, want 1", *reads)
	}
	// Past the old 10 minutes, with no event: nothing about #42 is asked.
	now.Add(rulesFactsFresh + time.Minute)
	before := calls()
	if r := prRow(t, view("/r/acme/app/rules"), 42); r == "" {
		t.Fatal("no row for #42")
	}
	if got := calls() - before; got != 0 || *reads != 1 {
		t.Errorf("warm view with no event: %d calls about #42, read %d times; want 0 and 1", got, *reads)
	}

	// An event about #42 (a review, a comment, a push: every webhook about
	// it queues its check, which drops what is kept): read again.
	app.queueCheck("acme/app", 42)
	view("/r/acme/app/rules")
	if *reads != 2 {
		t.Errorf("after an event #42 was read %d times, want 2", *reads)
	}

	// CI on its head (a status or check event): read again.
	app.dropHeadAnswers("acme/app", "abc123")
	view("/r/acme/app/rules")
	if *reads != 3 {
		t.Errorf("after a CI event #42 was read %d times, want 3", *reads)
	}

	// A ruleset changed (which checks the base requires): read again.
	app.setupEvent("repository_ruleset", &webhookPayload{Repository: &webhookRepo{FullName: "acme/app"}})
	view("/r/acme/app/rules")
	if *reads != 4 {
		t.Errorf("after a ruleset event #42 was read %d times, want 4", *reads)
	}

	// No event for longer than the backstop: read again.
	now.Add(rulesFactsKeep + time.Minute)
	view("/r/acme/app/rules")
	// The visit starts the page's own read and the snapshot's refresh at
	// once: when they overlap, both read #42 (6), when one ends first, the
	// other finds its facts (5). Either way it was read again, and no more
	// than those two reads.
	if *reads < 5 || *reads > 6 {
		t.Errorf("past the backstop #42 was read %d times, want 5 (or 6 when the page's read and the snapshot's refresh overlap)", *reads)
	}
}

// Without the App no webhook drops them, so facts stand rulesFactsFresh.
func TestRulesFactsWithoutAppKeepTenMinutes(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, _, now, reads, page, _ := rulesSite(t, src)
	// The Rules read a page starts runs behind it: wait for it, as view does
	// above, so the count sees that read and no more (#6284).
	page("/r/acme/app/rules")
	app.WaitRulesReads()
	settleBackground(t, app)
	if *reads != 1 {
		t.Fatalf("cold view read #42 %d times, want 1", *reads)
	}
	now.Add(rulesFactsFresh + time.Minute)
	page("/r/acme/app/rules")
	app.WaitRulesReads()
	settleBackground(t, app)
	// Past the limit the visit starts the page's own read and the snapshot's
	// refresh at once: when they overlap both read #42 (3), when one ends
	// first the other finds its facts (2). Kept too long would be 1.
	if *reads < 2 || *reads > 3 {
		t.Errorf("#42 read %d times, want 2 (or 3 when the page's read and the snapshot's refresh overlap)", *reads)
	}
}
