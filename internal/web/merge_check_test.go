package web

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestMergeCheckFollowsEvents(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, "http://unused.invalid")
	app.WebhookSecret = "s3cret"
	app.CheckDelay = -time.Nanosecond // due at once: settleBackground then waits for it
	app.NoStartupChecks = true
	startChecks(t, app)

	posts := func() []string { h.mu.Lock(); defer h.mu.Unlock(); return append([]string(nil), h.posted...) }
	waitFor := func(n int) []string {
		t.Helper()
		waitUntil(t, fmt.Sprintf("%d check writes", n), func() bool { return len(posts()) >= n })
		return posts()
	}
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s delivery: %d", event, code)
		}
	}
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`

	// A push to the pull request: waiting for a reviewer agent.
	send("pull_request", `{"action":"synchronize",`+repo+`,"pull_request":{"number":42,"state":"open","head":{"ref":"claude/x"}}}`)
	if p := waitFor(1); p[0] != "POST in_progress  Waiting: reviewer agent approves" {
		t.Fatalf("first check: %v", p)
	}
	// The same events again don't post the same result again.
	send("pull_request", `{"action":"labeled",`+repo+`,"pull_request":{"number":42,"state":"open","head":{"ref":"claude/x"}}}`)
	settleBackground(t, app)
	if p := posts(); len(p) != 1 {
		t.Fatalf("an unchanged result was posted again: %v", p)
	}
	// A reviewer approves in a comment: the check turns green (updated).
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`
	h.mu.Unlock()
	send("issue_comment", `{"action":"created",`+repo+`,"issue":{"number":42,"pull_request":{}}}`)
	if p := waitFor(2); p[1] != "PATCH completed success Can be merged: reviewer agent approves" {
		t.Fatalf("after approval: %v", p)
	}
	// Someone asks to re-run our check: it's posted again even unchanged.
	send("check_run", `{"action":"rerequested",`+repo+`,"check_run":{"head_sha":"abc123","app":{"id":99},"pull_requests":[{"number":42}]}}`)
	if p := waitFor(3); p[2] != "PATCH completed success Can be merged: reviewer agent approves" {
		t.Fatalf("re-run: %v", p)
	}
	// The re-run's post is recorded before its job ends: let it end, so
	// nothing is still reading CI when it turns red below.
	waitUntil(t, "the re-run's check to finish", func() bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		// A later backstop look (not from an event) may stay waiting.
		return !q.running["acme/app#42"] && !q.due["acme/app#42"].event
	})
	h.mu.Lock()
	h.posted = h.posted[:2] // keep the numbering below
	h.mu.Unlock()
	// Our own check changing isn't news; a comment on a plain issue isn't either.
	send("check_run", `{"action":"completed",`+repo+`,"check_run":{"head_sha":"abc123","app":{"id":99},"pull_requests":[{"number":42}]}}`)
	send("issue_comment", `{"action":"created",`+repo+`,"issue":{"number":42}}`)
	// CI goes red: the rules say don't merge.
	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	settleBackground(t, app)
	if p := posts(); len(p) != 2 {
		t.Fatalf("checked again without news: %v", p)
	}
	send("check_suite", `{"action":"completed",`+repo+`,"check_suite":{"head_sha":"abc123","app":{"id":15368},"pull_requests":[{"number":42}]}}`)
	if p := waitFor(3); p[2] != "PATCH completed failure CI failed: ci" {
		t.Fatalf("red CI: %v", p)
	}
	// CI still running: waiting, not failing.
	h.mu.Lock()
	h.ci, h.statuses = "success", `{"state":"pending","total_count":1}`
	h.mu.Unlock()
	send("check_run", `{"action":"created",`+repo+`,"check_run":{"head_sha":"abc123","app":{"id":15368},"pull_requests":[{"number":42}]}}`)
	if p := waitFor(4); p[3] != "PATCH in_progress  Waiting for CI to finish" {
		t.Fatalf("CI running: %v", p)
	}
	// GitHub refuses the check (no permission): the page says what to do.
	h.mu.Lock()
	h.refuse, h.statuses = true, `{"state":"failure","total_count":1}`
	h.mu.Unlock()
	send("pull_request", `{"action":"synchronize",`+repo+`,"pull_request":{"number":42,"state":"open","head":{"ref":"claude/x"}}}`)
	waitUntil(t, "the check to be turned off", func() bool { return app.checkOff("acme/app") })
	if _, body := get(t, noFollow(), srv.URL+"/r/acme/app/rules"); !strings.Contains(body, "GitHub refused Mergepace's check") {
		t.Fatalf("the rules page doesn't say the check was refused (off=%v, posts %v)\n%s", app.checkOff("acme/app"), posts(), body)
	}
}

func TestMergeCheckRetriesAndRunsOnePerPR(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.RetryBase = 20 * time.Millisecond
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, "http://unused.invalid")
	app.WebhookSecret = "s3cret"
	app.CheckDelay = -time.Nanosecond // due at once: settleBackground then waits for it
	app.NoStartupChecks = true
	startChecks(t, app)
	posts := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.posted) }
	wait := func(n int) {
		t.Helper()
		waitUntil(t, fmt.Sprintf("%d check writes", n), func() bool { return posts() >= n })
	}
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	ev := `{"action":"synchronize",` + repo + `,"pull_request":{"number":42,"state":"open","head":{"ref":"claude/x"}}}`

	// GitHub fails twice: the check is tried again until it's posted.
	h.mu.Lock()
	h.fail = 2
	h.mu.Unlock()
	deliver(t, srv.URL, "pull_request", ev, sign("s3cret", ev))
	wait(1)

	// Events arriving while a check is being made don't start a second one.
	h.mu.Lock()
	h.hold, h.comments = make(chan struct{}), `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`
	hold := h.hold
	h.mu.Unlock()
	deliver(t, srv.URL, "pull_request", ev, sign("s3cret", ev))
	// The check is now reading the pull request, held by the fake.
	waitUntil(t, "the check to be reading", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.inside > 0 })
	for i := 0; i < 3; i++ {
		deliver(t, srv.URL, "pull_request", ev, sign("s3cret", ev))
	}
	close(hold)
	wait(2)
	settleBackground(t, app)
	h.mu.Lock()
	most := h.most
	last := h.posted[len(h.posted)-1]
	h.hold = nil
	h.mu.Unlock()
	if most != 1 {
		t.Fatalf("%d checks of one pull request ran at once, want 1", most)
	}
	if !strings.Contains(last, "success") {
		t.Fatalf("last check: %s", last)
	}

	// Tightening the rules checks open pull requests again.
	before := posts()
	v := rulesForm()
	v.Set("action", "save")
	v.Set("default_then", "never")
	if resp, _ := sendMerge(t, noFollow(), srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	wait(before + 1)
	h.mu.Lock()
	last = h.posted[len(h.posted)-1]
	h.mu.Unlock()
	if !strings.Contains(last, "failure") {
		t.Fatalf("after tightening the rules: %s", last)
	}
}

// While the repository's ID can't be read, the rules form says so
// (mergeFormFor), and a redraw with no problem of its own (a preview, Add)
// keeps that text rather than clearing it.
func TestRenderMergeKeepsIDUnknownText(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	withRepoIDs(app, &repoIDHost{})
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil)
	f := app.mergeFormFor(r, "acme/app", true)
	if f.Problem != settings.ErrRepoIDUnknown.Error() {
		t.Fatalf("form problem %q", f.Problem)
	}
	w := httptest.NewRecorder()
	app.renderMerge(w, r, "acme/app", f, "")
	if f.Problem != settings.ErrRepoIDUnknown.Error() || !strings.Contains(w.Body.String(), html.EscapeString(settings.ErrRepoIDUnknown.Error())) {
		t.Fatalf("after a redraw: problem %q\n%s", f.Problem, w.Body.String())
	}
	// A problem of the redraw's own replaces it.
	app.renderMerge(httptest.NewRecorder(), r, "acme/app", f, "Only the repository's admins can change its merge rules.")
	if !strings.HasPrefix(f.Problem, "Only the repository's admins") {
		t.Fatalf("own problem: %q", f.Problem)
	}
}
