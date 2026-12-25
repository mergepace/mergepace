package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// #650: too many sign-in codes says the same wait in words as its
// Retry-After, and that wait is how long an ask counts (deviceFor).
func TestDeviceTooManySaysItsWait(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	tooManyDeviceAsks(rec)
	secs, _ := strconv.Atoi(rec.Header().Get("Retry-After"))
	words := "Try again in " + strconv.Itoa(secs/60) + " minutes."
	if rec.Code != http.StatusTooManyRequests || secs != int(deviceFor.Seconds()) || !strings.Contains(rec.Body.String(), words) {
		t.Fatalf("%d Retry-After %q %s, want %d seconds and %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String(), int(deviceFor.Seconds()), words)
	}
}

// #650: a setup form that can't be read says what to do next, in the
// messages design's words.
func TestSetupFormUnreadSaysWhatNext(t *testing.T) {
	t.Parallel()
	app := &Server{}
	for name, h := range map[string]http.HandlerFunc{"make": app.cliSetupMake, "decide": app.cliSetupDecide} {
		r := httptest.NewRequest(http.MethodPost, "/cli/setup", strings.NewReader("a=%zz"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h(rec, r)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != msgFormUnread {
			t.Errorf("%s: %d %q, want %q", name, rec.Code, rec.Body.String(), msgFormUnread)
		}
	}
}

// #890: a task that is too big names every long field, any of which can
// fill the body while within its own limit.
func TestTaskTooBigNamesLongFields(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"done_when", "what", "how_to_check", "not_in_task", "design", "paths"} {
		if !strings.Contains(msgTaskTooBig, f) {
			t.Errorf("%q doesn't name %s", msgTaskTooBig, f)
		}
	}
}

// #465: a replaced repository's notice says connections, and settings
// and launchers say the one same sentence.
func TestReplacedSaysConnections(t *testing.T) {
	t.Parallel()
	if launcher.ErrReplaced.Error() != settings.ErrReplaced.Error() {
		t.Errorf("launcher %q, settings %q: want one sentence", launcher.ErrReplaced, settings.ErrReplaced)
	}
	for _, p := range []staleParts{{Settings: true}, {Agents: true}, {Settings: true, Agents: true}} {
		got := p.notice().Text
		if !strings.Contains(got, "connections") || strings.Contains(got, "launcher") {
			t.Errorf("%+v: %q", p, got)
		}
	}
}

// #494: the digest page leaves out the lines that are zero, as its text
// does, and shows them once they aren't.
func TestDigestLeavesOutZeroLines(t *testing.T) {
	t.Parallel()
	app := newWebTest(t).App
	show := func(d digest.Digest) string {
		rec := httptest.NewRecorder()
		app.render(rec, "digest", "digest-part", &digestView{Repo: "acme/app", Repos: []digest.Digest{d}})
		return rec.Body.String()
	}
	lines := []string{"Merged: ", "Stuck now: ", "Needs you: ", "Tasks ready: ", "Agents seen: ", "Questions waiting: "}
	zero := show(digest.Digest{Repo: "acme/app"})
	for _, l := range lines {
		if strings.Contains(zero, l) {
			t.Errorf("zero %q shown:\n%s", l, zero)
		}
	}
	if !strings.Contains(zero, "Main: tests passing") {
		t.Errorf("main's line is missing:\n%s", zero)
	}
	d := digest.Digest{Repo: "acme/app", StuckCount: 2, NeedsYouCount: 3, TasksReady: 4, QuestionsWaiting: 5}
	d.Merged.Count, d.Agents.Count = 1, 6
	some := show(d)
	for _, l := range []string{"Merged: 1", "Stuck now: 2", "Needs you: 3", "Tasks ready: 4", "Agents seen: 6", "Questions waiting: 5"} {
		if !strings.Contains(some, l) {
			t.Errorf("%q missing:\n%s", l, some)
		}
	}
}

// #894: the merge rules check on a head whose tests stopped in a setup
// step (as the dispatcher read it) says they didn't run, naming the step,
// not "Tests failed"; a head it read nothing for still says they failed.
func TestCheckSaysTestsDidNotRun(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	app.noteCI("acme/app", 42, "abc123", cleanupMark{kind: setupFailed, app: "Set up Go"})
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksFailing, hasFacts: true,
		Decision: mergerule.Decision{Name: "Everything else", Outcome: mergerule.Outcome{Kind: mergerule.Never}}}
	ans.WaitsForCI = true
	d := app.checkDraftOf(ans, false)
	if run := app.renderCheck(d, "acme/app", 42); run.Output.Title != "Blocked: tests didn't run" || run.Conclusion != "failure" || !strings.Contains(d.Message.Why, "`Set up Go`") {
		t.Errorf("setup failed: %q %q %q", run.Output.Title, run.Conclusion, d.Message.Why)
	}
	ans.Head = "def456"
	if d := app.checkDraftOf(ans, false); d.Message.Title() != "Blocked: tests failed" {
		t.Errorf("another head: %q", d.Message.Title())
	}
}
