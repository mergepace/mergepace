package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

func TestRepoFromAPIURL(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"https://api.github.com/repos/acme/app":                 "acme/app",
		"https://api.github.com/repos/acme/app/pulls/3":         "acme/app",
		"https://ghe.example/api/v3/repos/Acme/App":             "Acme/App",
		"https://api.github.com/repos/acme":                     "",
		"":                                                      "",
		"https://api.github.com/users/acme":                     "",
		"https://x.example/repos/api/v3/repos/acme/app/pulls/2": "acme/app",
		"https://api.github.com/repos/repos/app":                "repos/app",
		"https://api.github.com/repos/repos/app/pulls/3":        "repos/app",
		"https://api.github.com/repos/acme/repos":               "acme/repos",
		"https://api.github.com/repos/acme/repos/pulls/3":       "acme/repos",
	} {
		if got := repoFromAPIURL(in); got != want {
			t.Errorf("repoFromAPIURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// A cancelled run that lists only another repository's pull request records
// no tests_cancelled event; the one for this repository's pull request
// still does.
func TestWebhookCancelledRunSkipsForeignPR(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	pr := func(repo string, n int) string {
		u := "https://api.github.com/repos/" + repo
		return fmt.Sprintf(`{"url":"%s/pulls/%d","number":%d,"base":{"repo":{"url":"%s"}}}`, u, n, n, u)
	}
	for _, prs := range []string{pr("other/app", 5), pr("acme/app", 3) + "," + pr("other/app", 6)} {
		body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":9,"name":"go test","conclusion":"cancelled","event":"pull_request",` +
			`"run_started_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:04:59Z","pull_requests":[` + prs + `]}}`
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	got := kindEvents(app, events.TestsCancelled)
	if len(got) != 1 || got[0].PR != 3 {
		t.Fatalf("tests_cancelled: %+v, want one on PR 3", got)
	}
}

// A push to the default branch whose run lists only another repository's
// pull request is recorded as a default-branch run (PR 0).
func TestWebhookDefaultBranchRunWithOnlyForeignPR(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"workflow_run":{"id":11,"run_attempt":1,"name":"go test","conclusion":"success","event":"push","head_branch":"main",` +
		`"head_repository":{"full_name":"acme/app"},` +
		`"run_started_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:03:00Z","pull_requests":[` +
		`{"url":"https://api.github.com/repos/other/app/pulls/5","number":5,"base":{"repo":{"url":"https://api.github.com/repos/other/app"}}}]}}`
	if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	got := statsEvents(app, events.TestRun)
	if len(got) != 1 || got[0].PR != 0 {
		t.Fatalf("test_run events %+v, want one on PR 0", got)
	}
}

// queueChecks queues checks only for this repository's pull requests.
func TestQueueChecksSkipsForeignPRs(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, false)
	pr := func(repo string, n int) string {
		return fmt.Sprintf(`{"url":"https://api.github.com/repos/%s/pulls/%d","number":%d}`, repo, n, n)
	}
	var run checkEvent
	if err := json.Unmarshal([]byte(`{"pull_requests":[`+pr("acme/app", 3)+","+pr("other/app", 6)+`]}`), &run); err != nil {
		t.Fatal(err)
	}
	app.queueChecks("check_run", "completed", "acme/app", 0, nil, &run, nil, nil, "")
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.due[checkKey("acme/app", 3)]; !ok {
		t.Error("no check queued for this repository's pull request")
	}
	if _, ok := q.due[checkKey("acme/app", 6)]; ok {
		t.Error("a check was queued for another repository's pull request")
	}
}

// A run that lists only another repository's pull request (a fork's run
// can list only the fork's own) is handled as listing none: this
// repository's pull requests are found by the commit. With no commit,
// nothing is looked up or queued. (#741)
func TestQueueChecksOnlyForeignPRsLooksUpTheCommit(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, false)
	var lookups, requests atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/repos/acme/app/commits/f00d/pulls" {
			lookups.Add(1)
			io.WriteString(w, `[{"number":7,"state":"open","head":{"sha":"f00d"}}]`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	due := func(pr int) bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, ok := q.due[checkKey("acme/app", pr)]
		return ok
	}
	foreign := `{"url":"https://api.github.com/repos/other/app/pulls/6","number":6}`
	var run checkEvent
	if err := json.Unmarshal([]byte(`{"head_sha":"f00d","pull_requests":[`+foreign+`]}`), &run); err != nil {
		t.Fatal(err)
	}
	app.queueChecks("check_run", "completed", "acme/app", 0, nil, &run, nil, nil, "")
	settleBackground(t, app)
	if !due(7) {
		t.Fatal("this repository's pull request for the commit wasn't queued")
	}
	if due(6) {
		t.Error("another repository's pull request number was queued")
	}
	// No commit in the event: nothing to look up.
	var empty checkEvent
	if err := json.Unmarshal([]byte(`{"pull_requests":[`+foreign+`]}`), &empty); err != nil {
		t.Fatal(err)
	}
	app.queueChecks("check_suite", "completed", "acme/app", 0, nil, nil, &empty, nil, "")
	settleBackground(t, app)
	if n := lookups.Load(); n != 1 {
		t.Errorf("%d commit lookups, want 1 (none for an event without a commit)", n)
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("%d requests to the git host, want 1 (any other, such as an empty-commit check, is a regression)", n)
	}
	if due(6) {
		t.Error("another repository's pull request number was queued")
	}
}

// fakeEventOnce is the database's record of events recorded once, shared
// by two server copies.
type fakeEventOnce struct {
	*fakeLaunchers
	mu   sync.Mutex
	keys map[string]bool
	err  error
}

func (f *fakeEventOnce) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	k := strings.ToLower(repo) + "|" + key
	if f.keys[k] {
		return false, nil
	}
	f.keys[k] = true
	return true, nil
}

// #873, #970: after a restart, a redelivery of a recorded test run is
// dropped and a re-run (a new attempt) with the same detail is recorded.
// test_run is stats-only, so no restored event can match it: what tells the
// two apart is the attempt's key on the database (firstEventOnce).
func TestWebhookTestRunReRunAfterRestart(t *testing.T) {
	t.Parallel()

	shared := &fakeEventOnce{keys: map[string]bool{}}
	app, srv := boardServer(t)
	shared.fakeLaunchers = &fakeLaunchers{}
	app.EventOnce = shared
	run := func(attempt string, started time.Time) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":9,"run_attempt":` + attempt + `,"name":"go test","conclusion":"failure",` +
			`"created_at":"2026-11-01T10:00:00Z","run_started_at":"` + started.Format(time.RFC3339) + `",` +
			`"updated_at":"` + started.Add(3*time.Minute).Format(time.RFC3339) + `","pull_requests":[` +
			`{"url":"https://api.github.com/repos/acme/app/pulls/3","number":3,"base":{"repo":{"url":"https://api.github.com/repos/acme/app"}}}]}}`
	}
	first := run("1", time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC))
	if code := deliver(t, srv.URL, "workflow_run", first, sign("s3cret", first)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	saved, _ := app.Events.Pending()
	if n := len(statsEvents(app, events.TestRun)); n != 1 {
		t.Fatalf("%d test_run events, want 1", n)
	}
	// A restart: the kept events come back, the in-memory keys don't, the
	// database's do.
	app.Events = &events.Log{}
	app.Events.Restore(saved)
	app.Events.RestoreLonger(saved)
	if code := deliver(t, srv.URL, "workflow_run", first, sign("s3cret", first)); code != http.StatusNoContent {
		t.Fatalf("redelivery: %d", code)
	}
	if got := statsEvents(app, events.TestRun); len(got) != 0 {
		t.Fatalf("a redelivery after the restart was recorded again: %+v", got)
	}
	second := run("2", time.Now().UTC().Add(time.Second))
	if code := deliver(t, srv.URL, "workflow_run", second, sign("s3cret", second)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	got := statsEvents(app, events.TestRun)
	if len(got) != 1 || got[0].Detail != "go test failure 3" {
		t.Fatalf("test_run events after the restart %+v, want the re-run's", got)
	}
}

// A test run redelivered to a second server copy (or after a restart) is
// recorded once: the de-duplication is keyed on the database. When the
// database can't answer, the in-memory check still records it once per
// copy. (#741)
func TestWebhookTestRunOnceAcrossCopies(t *testing.T) {
	t.Parallel()

	shared := &fakeEventOnce{keys: map[string]bool{}}
	body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"workflow_run":{"id":88,"run_attempt":1,"name":"go test","conclusion":"success",` +
		`"run_started_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:03:00Z","pull_requests":[` +
		`{"url":"https://api.github.com/repos/acme/app/pulls/3","number":3,"base":{"repo":{"url":"https://api.github.com/repos/acme/app"}}}]}}`
	copies := 0
	for i := range 2 {
		app, srv := boardServer(t)
		shared.fakeLaunchers = &fakeLaunchers{}
		app.EventOnce = shared
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery to copy %d: %d", i, code)
		}
		copies += len(statsEvents(app, events.TestRun))
	}
	if copies != 1 {
		t.Fatalf("%d test_run events over two copies, want 1", copies)
	}
	// The database fails, or isn't connected: each copy still records it,
	// once.
	for _, err := range []error{errors.New("database down"), ErrNoDatabase} {
		shared.err = err
		app, srv := boardServer(t)
		app.EventOnce = shared
		for range 2 {
			deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body))
		}
		if n := len(statsEvents(app, events.TestRun)); n != 1 {
			t.Fatalf("%d test_run events with %v, want 1", n, err)
		}
	}
}

// A CI job starting on a head whose kept decision has CI pending queues no
// check and keeps the decision; on any other kept decision, or none, one
// that saw CI waiting for a runner, and for every other action, the check
// is queued at once. (#3251, #3622)
func TestQueueChecksJobStartOnPendingHead(t *testing.T) {
	t.Parallel()

	const head = "f00dcafe"
	pending := mergeAnswer{Repo: "acme/app", PR: 3, Head: head, CI: github.ChecksPending}
	queuedCI := pending
	queuedCI.ciQueued = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		event  string
		action string
		kept   *mergeAnswer
		queued bool
	}{
		{"check run created, pending", "check_run", "created", &pending, false},
		{"suite requested, pending", "check_suite", "requested", &pending, false},
		{"workflow requested, pending", "workflow_run", "requested", &pending, false},
		{"workflow in progress, pending", "workflow_run", "in_progress", &pending, false},
		{"created, passing", "check_run", "created", &mergeAnswer{Repo: "acme/app", PR: 3, Head: head, CI: github.ChecksPassing}, true},
		{"created, failing", "check_run", "created", &mergeAnswer{Repo: "acme/app", PR: 3, Head: head, CI: github.ChecksFailing}, true},
		{"created, another head", "check_run", "created", &mergeAnswer{Repo: "acme/app", PR: 3, Head: "beef", CI: github.ChecksPending}, true},
		{"created, no kept decision", "check_run", "created", nil, true},
		// A runner was missing when it was decided: a job starting is news
		// for Stuck now's ci_not_started (#3622).
		{"created, pending, CI queued", "check_run", "created", &queuedCI, true},
		{"workflow in progress, pending, CI queued", "workflow_run", "in_progress", &queuedCI, true},
		{"completed, pending", "check_run", "completed", &pending, true},
		{"rerequested, pending", "check_run", "rerequested", &pending, true},
		{"suite rerequested, pending", "check_suite", "rerequested", &pending, true},
		{"requested action, pending", "check_run", "requested_action", &pending, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, _ := approvedSite(t, false)
			now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
			app.Now = func() time.Time { return now }
			if c.kept != nil {
				k := *c.kept
				k.Checked = now.Add(-time.Minute)
				app.keepAnswer(k)
			}
			var ev checkEvent
			body := `{"head_sha":"` + head + `","pull_requests":[{"url":"https://api.github.com/repos/acme/app/pulls/3","number":3}]}`
			if err := json.Unmarshal([]byte(body), &ev); err != nil {
				t.Fatal(err)
			}
			var run, suite, workflow *checkEvent
			switch c.event {
			case "check_run":
				run = &ev
			case "check_suite":
				suite = &ev
			default:
				workflow = &ev
			}
			app.queueChecks(c.event, c.action, "acme/app", 0, nil, run, suite, workflow, "")
			q := app.queue()
			q.mu.Lock()
			_, due := q.due[checkKey("acme/app", 3)]
			q.mu.Unlock()
			if due != c.queued {
				t.Errorf("check queued %v, want %v", due, c.queued)
			}
			_, _, kept := app.keptDecision("acme/app", 3)
			if want := c.kept != nil && !c.queued; kept != want {
				t.Errorf("kept decision still there %v, want %v", kept, want)
			}
		})
	}
}

// #3885: a redelivered workflow_run or workflow_job older than EventsFresh
// is kept but doesn't make the kept runs look fresh (nor does one with no
// time); a fresh one does. A push to the default branch whose run never
// arrives makes main's runs be read from GitHub once EventsFresh passed.
func TestWebhookStaleCIAndMissedRun(t *testing.T) {
	t.Parallel()
	var runReads atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/actions/runs" {
			runReads.Add(1)
			io.WriteString(w, `{"workflow_runs":[{"id":1,"name":"ci","head_branch":"main","head_sha":"aaa1111","event":"push","status":"completed","conclusion":"success","run_attempt":1}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	t0 := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), Now: clock}
	feed := &hookFeed{}
	client.KeepRuns(feed)
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Now = clock
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	ctx := context.Background()
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	runAt := func(id int, branch, sha string, at time.Time) string {
		return fmt.Sprintf(`{"action":"completed",%s,"workflow_run":{"id":%d,"name":"ci","head_branch":%q,"head_sha":%q,"event":"push","status":"completed","conclusion":"success","run_attempt":1,"created_at":"%s","updated_at":"%s"}}`,
			repo, id, branch, sha, stamp(at.Add(-time.Minute)), stamp(at))
	}
	noted := func() (int, int, int) {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.runs), len(feed.jobs), len(feed.repos)
	}

	// Redelivered: kept, but no event time noted.
	old := t0.Add(-github.EventsFresh)
	deliverOK(t, srv.URL, "workflow_run", runAt(5, "other", "eee5555", old))
	deliverOK(t, srv.URL, "workflow_job", `{"action":"completed",`+repo+`,"workflow_job":{"id":50,"run_id":5,"run_attempt":1,"status":"completed","conclusion":"success","created_at":"`+stamp(old.Add(-time.Hour))+`","started_at":"`+stamp(old.Add(-time.Minute))+`","completed_at":"`+stamp(old)+`"}}`)
	deliverOK(t, srv.URL, "workflow_job", `{"action":"queued",`+repo+`,"workflow_job":{"id":51,"run_id":5,"run_attempt":1,"status":"queued"}}`)
	if runs, jobs, events := noted(); runs != 1 || jobs != 2 || events != 0 {
		t.Fatalf("stale deliveries: kept %d runs, %d jobs, %d event times; want 1, 2, none", runs, jobs, events)
	}
	// Fresh: noted.
	fresh := t0.Add(-github.EventsFresh + time.Second)
	deliverOK(t, srv.URL, "workflow_run", runAt(6, "other", "fff6666", fresh))
	deliverOK(t, srv.URL, "workflow_job", `{"action":"queued",`+repo+`,"workflow_job":{"id":60,"run_id":6,"run_attempt":1,"status":"queued","created_at":"`+stamp(fresh)+`"}}`)
	if _, _, events := noted(); events != 2 {
		t.Fatalf("fresh deliveries: %d event times, want 2", events)
	}

	// main's runs: the first read fills the kept runs.
	branchRuns := func() []github.Run {
		t.Helper()
		got, err := client.BranchRuns(ctx, "acme", "app", "main", 1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	branchRuns()
	if runReads.Load() != 1 {
		t.Fatalf("first read: %d reads, want 1", runReads.Load())
	}
	// A push to main whose run never arrives; pushes elsewhere and a
	// deleted branch change nothing.
	deliverOK(t, srv.URL, "push", `{"ref":"refs/heads/main","after":"bbb2222",`+repo+`}`)
	deliverOK(t, srv.URL, "push", `{"ref":"refs/heads/other","after":"ccc3333",`+repo+`}`)
	tick := func(d time.Duration, id int) {
		now.Add(int64(d))
		deliverOK(t, srv.URL, "workflow_run", runAt(id, "other", "ddd4444", clock())) // events keep arriving
	}
	tick(github.EventsFresh-time.Minute, 7)
	branchRuns()
	if runReads.Load() != 1 {
		t.Fatalf("before EventsFresh: %d reads, want 1 (the kept runs answer)", runReads.Load())
	}
	tick(time.Minute, 8)
	branchRuns()
	if runReads.Load() != 2 {
		t.Fatalf("push's run missing after EventsFresh: %d reads, want 2", runReads.Load())
	}
	// A push that deletes main notes nothing.
	deliverOK(t, srv.URL, "push", `{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000",`+repo+`}`)
	tick(github.EventsFresh, 9)
	branchRuns()
	if runReads.Load() != 2 {
		t.Fatalf("after the read: %d reads, want 2", runReads.Load())
	}
}
