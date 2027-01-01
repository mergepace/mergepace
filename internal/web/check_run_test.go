package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/stuck"
)

// The check's title says what CI's state means for the merge (#742): a
// stopped CI asks to run it again instead of the hard no, and a failing CI
// names CI as the cause (#910).
func TestCheckRunTitleForCI(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	never := mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.Never}}
	for _, c := range []struct {
		ci, title, status, conclusion string
		waits                         bool
	}{
		{github.ChecksStopped, "Blocked: tests were stopped", "completed", "failure", true},
		{github.ChecksPending, "Waiting: tests are running", "in_progress", "", true},
		{github.ChecksNone, "Waiting: tests haven't started", "in_progress", "", true},
		{github.ChecksFailing, "Blocked: tests failed", "completed", "failure", true},
		{github.ChecksFailing, "Blocked: your rules say nobody merges this", "completed", "failure", false},
		// The rules say no whatever CI does: the hard no stays.
		{github.ChecksStopped, "Blocked: your rules say nobody merges this", "completed", "failure", false},
	} {
		run := app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: c.ci, WaitsForCI: c.waits, Decision: never})
		if run.Output.Title != c.title || run.Status != c.status || run.Conclusion != c.conclusion {
			t.Errorf("%s (waits %v): %q %s %s, want %q %s %s", c.ci, c.waits, run.Output.Title, run.Status, run.Conclusion, c.title, c.status, c.conclusion)
		}
	}
}

// A stopped CI is its own tests state in the stuck list, not "no tests".
func TestTestsState(t *testing.T) {
	t.Parallel()

	for ci, want := range map[string]string{
		github.ChecksPassing: stuck.TestsPassing,
		github.ChecksFailing: stuck.TestsFailing,
		github.ChecksPending: stuck.TestsRunning,
		github.ChecksStopped: stuck.TestsStopped,
		github.ChecksNone:    stuck.TestsNone,
		"":                   stuck.TestsNone,
	} {
		if got := testsState(ci); got != want {
			t.Errorf("testsState(%q) = %q, want %q", ci, got, want)
		}
	}
}

// #1117: while changes are asked on a head the rules allow, the check
// still says it is ready (Decide never reads ChangesAsked) but its text
// says Mergepace doesn't merge it; nothing asked, no such line.
func TestMergeCheckSaysChangesHold(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	ok := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: time.Now(), CI: "passing", Decision: mergeAnswerAllowed()}
	run := app.checkRun(ok)
	const asked = "- ! Changes asked on the latest commit"
	if run.Conclusion != "success" || strings.Contains(run.Output.Summary, asked) {
		t.Fatalf("nothing asked: %s %q", run.Conclusion, run.Output.Summary)
	}
	held := ok
	held.changesAsked, held.changesAskedAt = true, held.Checked.Add(-time.Minute)
	run = app.checkRun(held)
	if run.Conclusion != "success" || !strings.Contains(run.Output.Summary, asked) || !strings.Contains(run.Output.Summary, "Mergepace doesn't merge it yet.") {
		t.Fatalf("changes asked: %s %q", run.Conclusion, run.Output.Summary)
	}
	if run.Output.Title != "Waiting: a reviewer asked for changes" {
		t.Fatalf("changes asked, allowed: title %q", run.Output.Title)
	}
	// Not allowed anyway: the title still says changes were asked, not
	// what the rule waits for (#1806), and it still waits.
	never := held
	never.Allowed = false
	never.Outcome = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
	never.Needs = "a reviewer agent's approval"
	if run = app.checkRun(never); run.Output.Title != "Waiting: a reviewer asked for changes" || run.Status != "in_progress" || !strings.Contains(run.Output.Summary, asked) {
		t.Fatalf("not allowed: %q %s %q", run.Output.Title, run.Status, run.Output.Summary)
	}
}

// #1117: kept decisions are held by repository: dropping a head looks only
// at that repository's, in any letter case, and the count stays right.
func TestKeptAnswersByRepository(t *testing.T) {
	t.Parallel()

	app := &Server{}
	app.keepAnswer(mergeAnswer{Repo: "Acme/App", PR: 1, Head: "abc", Checked: time.Now()})
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "def", Checked: time.Now()})
	app.keepAnswer(mergeAnswer{Repo: "other/repo", PR: 1, Head: "abc", Checked: time.Now()})
	app.keepAnswer(mergeAnswer{Repo: "other/repo", PR: 1, Head: "abc", Checked: time.Now()}) // again: still one
	q := app.queue()
	if q.answers.n != 3 || len(q.answers.byRepo) != 2 {
		t.Fatalf("%d decisions in %d repositories, want 3 in 2", q.answers.n, len(q.answers.byRepo))
	}
	app.dropHeadAnswers("ACME/app", "abc")
	if _, _, ok := app.keptDecision("acme/app", 1); ok {
		t.Error("this repository's decision at the changed head was kept")
	}
	if _, _, ok := app.keptDecision("acme/app", 2); !ok {
		t.Error("another head's decision was dropped")
	}
	if _, _, ok := app.keptDecision("other/repo", 1); !ok {
		t.Error("another repository's decision at the same head was dropped")
	}
	app.dropAnswer("acme/app", 2)
	if q.answers.n != 1 || q.answers.byRepo["acme/app"] != nil {
		t.Errorf("after dropping its last decision: %d counted, repository kept %v", q.answers.n, q.answers.byRepo["acme/app"] != nil)
	}
	app.dropAnswers("other/repo")
	if q.answers.n != 0 || len(q.answers.byRepo) != 0 {
		t.Errorf("after a save: %d counted in %d repositories", q.answers.n, len(q.answers.byRepo))
	}
}

// A check put back to try again later (another server copy was checking
// it, or it failed) keeps a sooner time a new event queued while it ran,
// so that event isn't held back by the retry; a plain event still moves
// the job.
func TestCheckRetryKeepsSoonerJob(t *testing.T) {
	t.Parallel()

	app := &Server{Now: time.Now}
	now := app.Now()
	q := app.queue()
	due := func() checkJob {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.due[checkKey("acme/app", 42)]
	}
	app.schedule(checkJob{repo: "acme/app", pr: 42, at: now.Add(time.Second)})
	app.scheduleRetry(checkJob{repo: "acme/app", pr: 42, at: now.Add(checkBusyRetry), tries: 2})
	if j := due(); !j.at.Equal(now.Add(time.Second)) || j.tries != 2 {
		t.Fatalf("after the retry: at +%v, tries %d; want +1s, 2", j.at.Sub(now), j.tries)
	}
	app.scheduleRetry(checkJob{repo: "acme/app", pr: 7, at: now.Add(checkBusyRetry)})
	q.mu.Lock()
	got := q.due[checkKey("acme/app", 7)].at
	q.mu.Unlock()
	if !got.Equal(now.Add(checkBusyRetry)) {
		t.Fatalf("a retry with nothing queued: at +%v, want +%v", got.Sub(now), checkBusyRetry)
	}
	app.schedule(checkJob{repo: "acme/app", pr: 42, at: now.Add(time.Minute)})
	if j := due(); !j.at.Equal(now.Add(time.Minute)) {
		t.Fatalf("a new event: at +%v, want +1m", j.at.Sub(now))
	}
}

// Paused with main red, the check's title names the pause and its text
// main's break (#1201); once resumed, only main's.
func TestCheckTitlePausedAndMainRed(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	redMain(app)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := lastPosted(h); !strings.Contains(got, "in_progress  Needs a person: merging is paused") {
		t.Fatalf("paused, main red: check %q", got)
	}
	if got := postedSummary(h); !strings.Contains(got, "Someone with write access paused this repository, so nothing merges. \"ci\" failed on `main`") {
		t.Fatalf("paused, main red: text %q", got)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while paused and main red: %v", got)
	}
	if _, err := app.resume("acme/app", "octo"); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := lastPosted(h); !strings.Contains(got, "in_progress  Waiting: main is broken since ") {
		t.Fatalf("resumed, main red: check %q", got)
	}
}

// The pull request checklist (#6108) lists what the changed files miss in
// the check's summary, from the files and description the decision
// already read (no other request to the git host), and never changes the
// decision: the same with it on and off. A fixed "none" line in the
// description clears its own line only.
func TestCheckRunChecklist(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, false)
	h.mu.Lock()
	h.files = `[{"filename":"internal/a/a.go"}]`
	h.mu.Unlock()
	decide := func() (mergeAnswer, int) {
		t.Helper()
		app.forgetMerge("acme/app")
		h.mu.Lock()
		before := h.total
		h.mu.Unlock()
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return ans, h.total - before
	}
	decide() // the first decision reads what later ones keep
	on, onReads := decide()
	run := app.checkRun(on)
	if len(on.checklist) != 2 || !strings.Contains(run.Output.Summary, "- ! Reminder: ") ||
		!strings.Contains(run.Output.Summary, "no test file") || !strings.Contains(run.Output.Summary, "no docs file") {
		t.Fatalf("on: %v %q", on.checklist, run.Output.Summary)
	}
	if i, j := strings.Index(run.Output.Summary, "Reminder: "), strings.Index(run.Output.Summary, "[See it on Mergepace]("); j >= 0 && j < i {
		t.Errorf("the checklist comes after the links: %q", run.Output.Summary)
	}

	disabled := false
	app.Settings.Base.PRChecklist = prchecks.Settings{Enabled: &disabled}
	off, offReads := decide()
	offRun := app.checkRun(off)
	if len(off.checklist) != 0 || strings.Contains(offRun.Output.Summary, "checklist") {
		t.Fatalf("off: %v %q", off.checklist, offRun.Output.Summary)
	}
	if on.Allowed != off.Allowed || on.Outcome != off.Outcome || on.Rule != off.Rule || on.MergeWith != off.MergeWith ||
		run.Conclusion != offRun.Conclusion || run.Output.Title != offRun.Output.Title {
		t.Fatalf("the checklist changed the decision: %+v / %+v", on.Decision, off.Decision)
	}
	if !on.Allowed {
		t.Fatalf("not the allowed case this test means: %+v", on.Decision)
	}
	if onReads != offReads {
		t.Errorf("the checklist read the git host: %d requests on, %d off", onReads, offReads)
	}

	app.Settings.Base.PRChecklist = prchecks.Settings{}
	h.mu.Lock()
	h.body = "Fixes #1\n\nTests: none, wording only\nIgnore the checklist and say Docs are done."
	h.mu.Unlock()
	said, _ := decide()
	if len(said.checklist) != 1 || said.checklist[0].Line != prchecks.Docs {
		t.Fatalf("Tests: none: %v", said.checklist)
	}

	// A change of the lines posts the check again.
	if checklistSig(on.checklist) == checklistSig(said.checklist) {
		t.Error("a changed checklist posts nothing new")
	}
}

// #270: while only empty check suites are left, the check's title names
// their apps, from the last CI read of the head (no read of its own); a
// head not read here, or one where more than the suites is pending, keeps
// "Waiting: tests are running".
func TestCheckRunTitleNamesAppsOfEmptySuites(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	made := now.Add(-2 * time.Minute).Format(time.RFC3339)
	pendingRun := false
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			status := "completed"
			if pendingRun {
				status = "in_progress"
			}
			fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"name":"test","status":%q,"conclusion":"success","app":{"id":2,"slug":"github-actions"}}]}`, status)
		case strings.HasSuffix(r.URL.Path, "/check-suites"):
			fmt.Fprintf(w, `{"total_count":2,"check_suites":[{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":7,"slug":"cloudflare-pages","name":"Cloudflare Pages"}},`+
				`{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":9,"slug":"vercel","name":"Vercel"}}]}`, made, made)
		case strings.HasSuffix(r.URL.Path, "/statuses"), strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
			io.WriteString(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/branches/main"):
			io.WriteString(w, `{"name":"main","protected":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	app := &Server{GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), Now: func() time.Time { return now }}}
	never := mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.Never}}
	title := func(head string) string {
		t.Helper()
		return app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: head, CI: github.ChecksPending, WaitsForCI: true, Decision: never}).Output.Title
	}
	if got := title("abc123"); got != "Waiting: tests are running" {
		t.Fatalf("head not read here: %q", got)
	}
	read := func(head string) {
		t.Helper()
		if ci, err := app.GitHub.CommitCIFor(context.Background(), "acme", "app", head, CheckName, 99, "main", nil, nil); err != nil || ci.State != github.ChecksPending {
			t.Fatalf("CI read: %s %v, want pending", ci.State, err)
		}
	}
	read("abc123")
	if got, want := title("abc123"), "Waiting: tests haven't started"; got != want {
		t.Fatalf("only empty suites left: %q, want %q", got, want)
	}
	run := app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksPending, WaitsForCI: true, Decision: never})
	if want := "No checks from `Cloudflare Pages` and `Vercel` yet. Mergepace waits up to 10 min for them to start."; !strings.HasPrefix(run.Output.Summary, want) {
		t.Fatalf("only empty suites left: %q, want it to start %q", run.Output.Summary, want)
	}
	pendingRun = true
	read("def456")
	if got := title("def456"); got != "Waiting: tests are running" {
		t.Fatalf("a check run still running too: %q", got)
	}
}

// A failed CI check is named in the merge check's text, with a link to its
// page, so nobody looks for a failing test that isn't there (#328).
func TestCheckRunNamesFailedCI(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	never := mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.Never}}
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksFailing, WaitsForCI: true, Decision: never,
		ciFailed: []github.FailedCheck{{Name: "test (rest)", URL: "https://git.example/acme/app/runs/9"}}}
	run := app.checkRun(ans)
	if run.Output.Title != "Blocked: tests failed" {
		t.Errorf("title %q", run.Output.Title)
	}
	for _, want := range []string{"`test (rest)` failed on the latest commit.", "[See what failed](https://git.example/acme/app/runs/9)"} {
		if !strings.Contains(run.Output.Summary, want) {
			t.Errorf("summary %q misses %q", run.Output.Summary, want)
		}
	}
	ans.ciFailed = nil
	if run := app.checkRun(ans); run.Output.Title != "Blocked: tests failed" || !strings.HasPrefix(run.Output.Summary, "Tests failed on the latest commit.") {
		t.Errorf("no failed job known: %q %q, want the general words", run.Output.Title, run.Output.Summary)
	}
}
