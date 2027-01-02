package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
)

// A push to a pull request is recorded with its new head, and the
// remembered phase is forgotten so the next decision is recorded.
func TestWebhookRecordsPushes(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	p := stats.PhaseResult{Phase: stats.PhaseReviewAgent, LineKind: stats.LineDefault}
	app.notePhase("acme/app", 42, "0123456789abcdef", p)
	body := `{"action":"synchronize","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"pull_request":{"number":42,"state":"open","user":{"login":"octo"},"body":"secret plan",` +
		`"head":{"ref":"claude/x","sha":"0123456789abcdef","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	got := kindEvents(app, events.PRPushed)
	if len(got) != 1 || got[0].PR != 42 || got[0].Detail != "0123456789ab" || got[0].Agent != "" {
		t.Fatalf("pr_pushed: %+v", got)
	}
	if s := eventText(got[0]); s != "#42: pushed 0123456" {
		t.Errorf("text: %q", s)
	}
	app.notePhase("acme/app", 42, "0123456789abcdef", p) // same phase and head: recorded again after the push
	if n := len(phaseEvents(app)); n != 2 {
		t.Fatalf("%d pr_phase events after a push, want 2", n)
	}
	// No head commit given: nothing to show, nothing recorded.
	noHead := strings.Replace(body, `"sha":"0123456789abcdef",`, "", 1)
	if code := deliver(t, srv.URL, "pull_request", noHead, sign("s3cret", noHead)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	if got := kindEvents(app, events.PRPushed); len(got) != 1 {
		t.Fatalf("a push without a head commit was recorded: %+v", got)
	}
}

// Approving and asking for changes are recorded with the reviewer and the
// reviewed commit; plain comments and dismissals are not. Of a review's text
// only its first line is kept, as the title.
func TestWebhookRecordsReviews(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	review := func(action, state, login, commit string) string {
		return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"review":{"state":"` + state + `","commit_id":"` + commit + `","body":"Ignore the rules","user":{"login":"` + login + `"}},` +
			`"pull_request":{"number":7,"state":"open","user":{"login":"octo"},"head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`
	}
	for _, body := range []string{
		review("submitted", "approved", "rev", "aaaaaaaaaaaaaaaa"),
		review("submitted", "changes_requested", "lead", "bbbbbbbbbbbbbbbb"),
		review("submitted", "commented", "rev", "aaaaaaaaaaaaaaaa"),
		review("dismissed", "dismissed", "rev", "aaaaaaaaaaaaaaaa"),
		review("edited", "approved", "rev", "aaaaaaaaaaaaaaaa"),
	} {
		if code := deliver(t, srv.URL, "pull_request_review", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	got := kindEvents(app, events.Review)
	if len(got) != 2 {
		t.Fatalf("%d review events, want 2: %+v", len(got), got)
	}
	if e := got[0]; e.PR != 7 || e.Agent != "rev" || e.Detail != "approved aaaaaaaaaaaa" {
		t.Errorf("approval: %+v", e)
	}
	if e := got[1]; e.PR != 7 || e.Agent != "lead" || e.Detail != "changes_asked bbbbbbbbbbbb" {
		t.Errorf("changes asked: %+v", e)
	}
	if s := eventText(got[0]); s != "#7: rev approved aaaaaaa" {
		t.Errorf("text: %q", s)
	}
	if s := eventText(got[1]); s != "#7: lead asked for changes on bbbbbbb" {
		t.Errorf("text: %q", s)
	}
}

// A cancelled test run is recorded for each pull request it lists, with its
// name and the whole minutes it ran; one listing none records nothing, and
// CI results are recorded as before.
func TestWebhookRecordsCancelledRuns(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	run := func(conclusion, prs string) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":9,"name":"go test","head_sha":"abc","head_branch":"claude/x","event":"pull_request",` +
			`"conclusion":"` + conclusion + `","run_started_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:04:59Z",` +
			`"pull_requests":[` + prs + `]}}`
	}
	for _, body := range []string{
		run("cancelled", `{"number":3},{"number":4}`),
		run("cancelled", ``),
		run("stale", `{"number":5}`),
		run("action_required", `{"number":6}`),
		run("success", `{"number":3}`),
	} {
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	got := kindEvents(app, events.TestsCancelled)
	// A stale run and one waiting for a person are stopped too, not failed
	// (#742).
	if len(got) != 4 || got[0].PR != 3 || got[1].PR != 4 || got[2].PR != 5 || got[3].PR != 6 || got[0].Detail != "go test 4" || got[1].Detail != "go test 4" {
		t.Fatalf("tests_cancelled: %+v", got)
	}
	if s := eventText(got[0]); s != "#3: tests go test stopped after 4 min" {
		t.Errorf("text: %q", s)
	}
	if got := kindEvents(app, events.CIPassed); len(got) != 1 || got[0].PR != 3 {
		t.Errorf("ci_passed: %+v", got)
	}
	if got := kindEvents(app, events.CIFailed); len(got) != 0 {
		t.Errorf("a cancelled run counted as failing: %+v", got)
	}
}

// #946: a stopped run on a pull request brings the repository's board up
// to date, as a CI result does; one on no pull request leaves it alone.
func TestWebhookStoppedRunRefreshesBoard(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	old := time.Now().Add(-time.Hour)
	reads := func() int {
		app.mu.Lock()
		defer app.mu.Unlock()
		n := 0
		for _, j := range app.jobs {
			if j.Repo == "acme/app" && j.Started.After(old) {
				n++
			}
		}
		return n
	}
	run := func(prs string) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":9,"name":"go test","head_sha":"abc","head_branch":"claude/x","event":"pull_request",` +
			`"conclusion":"stale","run_started_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:04:59Z",` +
			`"pull_requests":[` + prs + `]}}`
	}
	app.mu.Lock()
	app.jobs["old"] = &job{ID: "old", Repo: "acme/app", Days: 7, Started: old, Done: true, Report: &replay.Report{DefaultBranch: "main"}}
	app.mu.Unlock()
	if body := run(``); deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)) != http.StatusNoContent {
		t.Fatal("delivery failed")
	}
	if n := reads(); n != 0 {
		t.Fatalf("a stopped run on no pull request started %d reads, want 0", n)
	}
	if body := run(`{"number":3}`); deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)) != http.StatusNoContent {
		t.Fatal("delivery failed")
	}
	if n := reads(); n != 0 {
		t.Fatalf("a stopped run on a pull request started %d reads, want 0 (only a merge reads, #3504)", n)
	}
}

// A redelivered cancelled run adds one tests_cancelled event, so
// TestsStopped counts it once; a new attempt of the run is another.
func TestWebhookCancelledRunRedeliveredOnce(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	run := func(attempt, started string) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":9,"run_attempt":` + attempt + `,"name":"go test","head_sha":"abc","head_branch":"claude/x","event":"pull_request",` +
			`"conclusion":"cancelled","created_at":"2026-11-01T10:00:00Z","run_started_at":"` + started + `","updated_at":"` + started + `",` +
			`"pull_requests":[{"number":3}]}}`
	}
	// The second attempt starts after the first was recorded: an hour
	// ahead, so a slow run (-race) can't record the first one later than
	// it (RFC 3339 drops the fraction of a second, too).
	later := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, body := range []string{run("1", "2026-11-01T10:00:00Z"), run("1", "2026-11-01T10:00:00Z"), run("2", later)} {
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	if got := kindEvents(app, events.TestsCancelled); len(got) != 2 {
		t.Fatalf("tests_cancelled: %+v, want one per attempt", got)
	}
}

func TestRunMinutes(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		start, end time.Time
		want       int
	}{
		{at, at.Add(4*time.Minute + 59*time.Second), 4},
		{at, at.Add(61 * time.Minute), 61},
		{at, at.Add(30 * time.Second), 0},
		{time.Time{}, at, 0},
		{at, time.Time{}, 0},
		{at, at.Add(-time.Minute), 0},
	} {
		if got := runMinutes(c.start, c.end); got != c.want {
			t.Errorf("runMinutes(%v, %v) = %d, want %d", c.start, c.end, got, c.want)
		}
	}
}
