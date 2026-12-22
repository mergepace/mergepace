package web

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/recovery"
)

// askedHost is a dispatch host with recovery on (the improver off, as by
// default), one issue carrying the question label, and a webhook server.
func askedHost(t *testing.T) (*dispatchHost, string) {
	t.Helper()
	h := newDispatchHost(t)
	h.set(func() {
		h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`}
		h.extra["/repos/acme/app/issues/11/events"] = `[]`
	})
	h.app.Recovery.Store = &fakeRecoveryStore{}
	h.app.WebhookSecret = "s3cret"
	h.app.EventOnce = &savedOnce{}
	srv := serveApp(t, h.app)
	return h, srv.URL
}

// askedKept is the kept questions as the dispatcher's run reads them.
func askedKept(h *dispatchHost) (refs []string, unread bool) {
	list, unread := questionsOf(h.app.Router).AskedKept("acme/app")
	for _, q := range list {
		refs = append(refs, q.Ref)
	}
	return refs, unread
}

// askedIssueHook is an issues delivery about #11 carrying the question label.
func askedIssueHook(action, label string) string {
	return fmt.Sprintf(`{"action":%q,"label":{"name":%q},"repository":{"full_name":"acme/app","default_branch":"main"},`+
		`"issue":{"number":11,"state":"open","updated_at":%q,"labels":[{"name":"needs-answer"}]}}`, action, label, dts(0))
}

// The dispatcher's runs never read the questions waiting for an answer,
// cold or stale (#284): the kept list stays unknown however many runs go
// by.
func TestRecoveryDispatcherMakesNoAskedSinceCall(t *testing.T) {
	t.Parallel()
	h, _ := askedHost(t)
	h.facts(t) // cold
	settleBackground(t, h.app)
	later := dispatchNow.Add(2 * time.Minute) // past the questions' minute
	h.clock = func() time.Time { return later }
	h.app.Now, h.app.Router.Now = h.clock, h.clock
	h.facts(t)
	settleBackground(t, h.app)
	if refs, unread := askedKept(h); refs != nil || !unread || h.read("questions") != 0 {
		t.Fatalf("kept %v, unread %v, %d question reads after dispatcher runs: want nothing read", refs, unread, h.read("questions"))
	}
}

// A delivery that may change the questions waiting for an answer reads
// them again, so recovery sees a new one without a page visit (#284):
// the question label added, a comment on an issue carrying it, and the
// issue reopened, closed, deleted or transferred. A label that isn't the
// question label reads only as any activity does (once a minute).
func TestRecoveryAskedRefreshedByEvents(t *testing.T) {
	t.Parallel()
	h, url := askedHost(t)
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, url, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s delivery: %d", event, code)
		}
		h.app.mainFollowing().Wait() // the webhook work queue
		settleBackground(t, h.app)
	}
	send("issues", askedIssueHook("labeled", "bug"))
	if h.read("questions") != 1 {
		t.Fatalf("another label, cold: %d reads; want the one read any activity makes", h.read("questions"))
	}
	send("issues", askedIssueHook("labeled", "docs"))
	if h.read("questions") != 1 {
		t.Fatalf("another label within the minute: %d reads; want none more", h.read("questions"))
	}
	send("issues", askedIssueHook("labeled", "needs-answer"))
	if refs, unread := askedKept(h); len(refs) != 1 || refs[0] != "#11" || unread || h.read("questions") != 2 {
		t.Fatalf("question label added: kept %v, unread %v, %d reads; want #11 read again at once", refs, unread, h.read("questions"))
	}
	// A comment within the minute reads again: the issue's question is
	// gone from the source now.
	reads := h.read("questions")
	h.set(func() { h.issues = nil })
	comment := fmt.Sprintf(`{"action":"created","repository":{"full_name":"acme/app","default_branch":"main"},`+
		`"issue":{"number":11,"state":"open","updated_at":%q,"labels":[{"name":"needs-answer"}]},`+
		`"comment":{"id":5,"body":"Answered.","updated_at":%q,"user":{"login":"o"}}}`, dts(0), dts(0))
	send("issue_comment", comment)
	if refs, unread := askedKept(h); refs != nil || unread || h.read("questions") != reads+1 {
		t.Fatalf("after a comment: kept %v, unread %v, %d reads (was %d); want read again, none waiting", refs, unread, h.read("questions"), reads)
	}
	// Reopened, closed, deleted or transferred while carrying the label:
	// read again each time.
	h.set(func() {
		h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`}
	})
	for i, action := range []string{"reopened", "closed", "deleted", "transferred"} {
		if action == "closed" {
			h.set(func() { h.issues = nil })
		}
		send("issues", askedIssueHook(action, ""))
		if got := h.read("questions"); got != reads+2+i {
			t.Fatalf("%s: %d reads, want %d", action, got, reads+2+i)
		}
		want := 0
		if action == "reopened" {
			want = 1
		}
		if refs, _ := askedKept(h); len(refs) != want {
			t.Fatalf("%s: kept %v", action, refs)
		}
	}
}

// Any other issue or comment delivery reads the questions again only
// once the kept answer is a minute old (#284): a burst of them reads
// once, and the next one after the minute reads again, so a missed change
// is put right by the repository's next activity, with no timer.
func TestRecoveryAskedReadOnActivityOnceAMinute(t *testing.T) {
	t.Parallel()
	h, url := askedHost(t)
	other := fmt.Sprintf(`{"action":"edited","repository":{"full_name":"acme/app","default_branch":"main"},`+
		`"issue":{"number":12,"state":"open","updated_at":%q,"labels":[{"name":"bug"}]}}`, dts(0))
	for range 3 {
		if code := deliver(t, url, "issues", other, sign("s3cret", other)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
		h.app.mainFollowing().Wait()
		settleBackground(t, h.app)
	}
	if refs, _ := askedKept(h); h.read("questions") != 1 || len(refs) != 1 {
		t.Fatalf("burst: %d reads, kept %v; want one read finding #11", h.read("questions"), refs)
	}
	later := dispatchNow.Add(time.Minute)
	h.clock = func() time.Time { return later }
	h.app.Now, h.app.Router.Now = h.clock, h.clock
	// Once something is kept, a comment reads only on a question (#297):
	// not on #12; any issues delivery reads, once a minute.
	note := func(event string, p *webhookPayload) {
		h.app.noteAskedEvent(context.Background(), event, "acme/app", p)
		h.app.mainFollowing().Wait()
		settleBackground(t, h.app)
	}
	note("issue_comment", &webhookPayload{Action: "created", Issue: &webhookIssue{Number: 12, State: "open"}})
	if h.read("questions") != 1 {
		t.Fatalf("a minute on, a comment on another issue: %d reads, want still 1", h.read("questions"))
	}
	note("issues", &webhookPayload{Action: "edited", Issue: &webhookIssue{Number: 12, State: "open"}})
	if h.read("questions") != 2 {
		t.Fatalf("a minute on, another issue edited: %d reads, want 2", h.read("questions"))
	}
	later = later.Add(time.Minute)
	note("issues", &webhookPayload{Action: "edited", Issue: &webhookIssue{Number: 11, State: "open", Labels: []webhookLabel{{Name: "needs-answer"}}}})
	if h.read("questions") != 3 {
		t.Fatalf("another minute on, the question edited: %d reads, want 3", h.read("questions"))
	}
}

// While the kept answer is unread (a source failed and its last list
// stands in), a comment on any issue tries again, once a minute (#297).
func TestRecoveryAskedUnreadRetriedOnActivity(t *testing.T) {
	t.Parallel()
	h, _ := askedHost(t)
	note := func(event string, p *webhookPayload) {
		h.app.noteAskedEvent(context.Background(), event, "acme/app", p)
		h.app.mainFollowing().Wait()
		settleBackground(t, h.app)
	}
	labelled := &webhookPayload{Action: "labeled", Label: &webhookLabel{Name: "needs-answer"}, Issue: &webhookIssue{Number: 11, State: "open", Labels: []webhookLabel{{Name: "needs-answer"}}}}
	note("issues", labelled) // read: #11
	h.set(func() { h.failing["questions"] = true })
	note("issues", labelled) // fails: #11 kept, unread
	if refs, unread := askedKept(h); len(refs) != 1 || !unread {
		t.Fatalf("failed read: kept %v, unread %v", refs, unread)
	}
	reads := h.read("questions") // the failed read may be tried more than once
	comment := &webhookPayload{Action: "created", Issue: &webhookIssue{Number: 12, State: "open"}}
	note("issue_comment", comment)
	if h.read("questions") != reads {
		t.Fatalf("within the minute: %d reads, want still %d", h.read("questions"), reads)
	}
	later := dispatchNow.Add(time.Minute)
	h.clock = func() time.Time { return later }
	h.app.Now, h.app.Router.Now = h.clock, h.clock
	h.set(func() { h.failing["questions"] = false })
	note("issue_comment", comment)
	if refs, unread := askedKept(h); h.read("questions") != reads+1 || unread || len(refs) != 1 {
		t.Fatalf("a minute on: %d reads, kept %v, unread %v; want tried again and read", h.read("questions"), refs, unread)
	}
	// Read again: a comment on another issue no longer reads.
	later = later.Add(time.Minute)
	note("issue_comment", comment)
	if h.read("questions") != reads+1 {
		t.Fatalf("read, a minute on: %d reads, want still %d", h.read("questions"), reads+1)
	}
}

// The read volume of activity on a busy repository (#297), measured: an
// hour with pull request comments and comments on other issues every
// minute, and one edit to the question halfway. Every delivery was due
// once a minute before, so the hour made about 60 reads of the list, each
// with its calls per question; now only the first issue comment (nothing
// kept yet) and the question's own edit read.
func TestRecoveryAskedReadVolumeOnABusyHour(t *testing.T) {
	t.Parallel()
	h, _ := askedHost(t)
	calls := func() (n int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.reads {
			n += c
		}
		return n
	}
	prComment := &webhookPayload{Action: "created", Issue: &webhookIssue{Number: 40, State: "open", PullRequest: &struct{}{}}}
	other := &webhookPayload{Action: "created", Issue: &webhookIssue{Number: 12, State: "open", Labels: []webhookLabel{{Name: "bug"}}}}
	question := &webhookPayload{Action: "edited", Issue: &webhookIssue{Number: 11, State: "open", Labels: []webhookLabel{{Name: "needs-answer"}}}}
	deliveries := 0
	for minute := range 60 {
		at := dispatchNow.Add(time.Duration(minute) * time.Minute)
		h.clock = func() time.Time { return at }
		h.app.Now, h.app.Router.Now = h.clock, h.clock
		for range 5 {
			h.app.noteAskedEvent(context.Background(), "issue_comment", "acme/app", prComment)
		}
		h.app.noteAskedEvent(context.Background(), "issue_comment", "acme/app", other)
		h.app.noteAskedEvent(context.Background(), "issue_comment", "acme/app", other)
		deliveries += 7
		if minute == 30 {
			h.app.noteAskedEvent(context.Background(), "issues", "acme/app", question)
			deliveries++
		}
		h.app.mainFollowing().Wait()
		settleBackground(t, h.app)
	}
	t.Logf("a busy hour: %d deliveries, %d reads of the questions list, %d calls", deliveries, h.read("questions"), calls())
	if got := h.read("questions"); got != 2 {
		t.Fatalf("%d reads of the questions list in the hour; want 2 (the first comment, and the question's edit)", got)
	}
}

// No read when recovery is off or has no store, nor for another
// repository's delivery.
func TestRecoveryAskedNoReadWhenNotNeeded(t *testing.T) {
	t.Parallel()
	labelled := func() *webhookPayload {
		return &webhookPayload{Action: "labeled", Label: &webhookLabel{Name: "needs-answer"}, Issue: &webhookIssue{Number: 11, Labels: []webhookLabel{{Name: "needs-answer"}}}}
	}
	for _, c := range []struct {
		name string
		set  func(h *dispatchHost)
		repo string
	}{
		{"recovery off", func(h *dispatchHost) {
			cfg := config.Default()
			cfg.Recovery.Mode = string(recovery.ModeOff)
			h.app.Router.Config = cfg
		}, "acme/app"},
		{"no store", func(h *dispatchHost) { h.app.Recovery.Store = nil }, "acme/app"},
		{"another repository", func(*dispatchHost) {}, "acme/other"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h, _ := askedHost(t)
			c.set(h)
			h.app.noteAskedEvent(context.Background(), "issues", c.repo, labelled())
			h.app.mainFollowing().Wait()
			settleBackground(t, h.app)
			if refs, unread := askedKept(h); refs != nil || !unread || h.read("questions") != 0 {
				t.Fatalf("kept %v, unread %v, %d reads: want nothing read for acme/app", refs, unread, h.read("questions"))
			}
		})
	}
}

// A read that finds a change runs the dispatcher; one that finds the same
// answer doesn't. A read already under way when the event came counts:
// its new answer is compared with the one before it.
func TestRecoveryAskedKicksOnChange(t *testing.T) {
	t.Parallel()
	h, _ := askedHost(t)
	var kicks atomic.Int32
	h.app.Launch.KickIfLaunchers = func(string) { kicks.Add(1) }
	run := func() {
		(&askedFacts{}).run(context.Background(), h.app, "acme/app")
		settleBackground(t, h.app)
	}
	run() // cold, then #11
	if kicks.Load() != 1 {
		t.Fatalf("first answer: %d kicks, want 1", kicks.Load())
	}
	run() // the same
	if kicks.Load() != 1 {
		t.Fatalf("same answer: %d kicks, want still 1", kicks.Load())
	}
	h.set(func() { h.issues = nil })
	run() // #11 gone
	if kicks.Load() != 2 {
		t.Fatalf("changed answer: %d kicks, want 2", kicks.Load())
	}
}
