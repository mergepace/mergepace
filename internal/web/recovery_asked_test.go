package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
	srv := httptest.NewServer(h.app.Handler())
	t.Cleanup(srv.Close)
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
	if refs, unread := askedKept(h); refs != nil || !unread {
		t.Fatalf("kept %v, unread %v after dispatcher runs: want nothing read", refs, unread)
	}
}

// A delivery that may change the questions waiting for an answer reads
// them again, so recovery sees a new one without a page visit (#284):
// the question label added, and a comment on an issue carrying it. A
// label that isn't the question label reads nothing.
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
	if refs, unread := askedKept(h); refs != nil || !unread || h.read("questions") != 0 {
		t.Fatalf("another label: kept %v, unread %v, %d reads; want nothing read", refs, unread, h.read("questions"))
	}
	send("issues", askedIssueHook("labeled", "needs-answer"))
	if refs, unread := askedKept(h); len(refs) != 1 || refs[0] != "#11" || unread {
		t.Fatalf("question label added: kept %v, unread %v; want #11", refs, unread)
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
}
