package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// namedChecksHost answers the head's check runs as given (name, app ID,
// conclusion) and no commit status.
func namedChecksHost(t *testing.T, runs [][3]string) *Client {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			var out []string
			for _, run := range runs {
				out = append(out, fmt.Sprintf(`{"name":%q,"status":"completed","conclusion":%q,"completed_at":"2026-12-13T21:00:00Z","app":{"id":%s,"slug":"github-actions"}}`, run[0], run[2], run[1]))
			}
			fmt.Fprintf(w, `{"total_count":%d,"check_runs":[%s]}`, len(out), strings.Join(out, ","))
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"state":"pending","total_count":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

// #6574: a duplicate run of the same workflow, cancelled by its concurrency
// group while its twin passed on the same commit, doesn't make CI stopped.
func TestCommitCIPassedTwinOutweighsCancelled(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs [][3]string
		want string
	}{
		{"cancelled then passed", [][3]string{{"test (all)", "15368", "cancelled"}, {"test (all)", "15368", "success"}}, ChecksPassing},
		{"passed then cancelled", [][3]string{{"test (all)", "15368", "success"}, {"test (all)", "15368", "cancelled"}}, ChecksPassing},
		{"only cancelled", [][3]string{{"test (all)", "15368", "cancelled"}}, ChecksStopped},
		{"another name passed", [][3]string{{"lint", "15368", "success"}, {"test (all)", "15368", "cancelled"}}, ChecksStopped},
		{"same name, another app passed", [][3]string{{"test (all)", "15368", "cancelled"}, {"test (all)", "999", "success"}}, ChecksStopped},
		{"stale twin", [][3]string{{"test (all)", "15368", "stale"}, {"test (all)", "15368", "success"}}, ChecksPassing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := namedChecksHost(t, tc.runs)
			got, err := c.CommitChecks(context.Background(), "o", "r", "abc", "", 0)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// #7: a pull request whose only CI run was cancelled is stopped when the
// base branch requires that check, not pending: pending shows nothing on the
// board, so it sat for days. A required check that is not on the head at
// all, or has a cancelled run from another app than the one it is pinned
// to, stays pending (fail closed).
func TestCommitCIForRequiredCheckCancelled(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	cancelled := cancelledCI(now.Add(-15 * time.Minute).Format(time.RFC3339))
	for _, tc := range []struct {
		name string
		h    ciForHost
		want string
	}{
		{"required by name", ciForHost{runs: cancelled, rules: requires("ci")}, ChecksStopped},
		{"required, pinned to its app", ciForHost{runs: cancelled, rules: pinned("ci", 2)}, ChecksStopped},
		{"required, pinned to another app", ciForHost{runs: cancelled, rules: pinned("ci", 9)}, ChecksPending},
		{"another required check is missing", ciForHost{runs: cancelled, rules: requires("ci", "lint")}, ChecksPending},
		{"required check was never run", ciForHost{runs: cancelled, rules: requires("lint")}, ChecksPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.h.client(t, now).CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
			if err != nil || got.State != tc.want {
				t.Fatalf("got %+v, %v; want %s", got, err, tc.want)
			}
			if tc.want == ChecksStopped && !got.StoppedSince.Equal(now.Add(-15*time.Minute)) {
				t.Fatalf("StoppedSince = %v, want the cancel's end", got.StoppedSince)
			}
		})
	}
}

// fakeNoRuns is NoRunNotes in memory; fail makes every call fail.
type fakeNoRuns struct {
	mu   sync.Mutex
	apps map[string]map[int64]NoRunApp
	fail bool
}

func (f *fakeNoRuns) NoRunApps(_ context.Context, repo string) ([]NoRunApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("down")
	}
	var out []NoRunApp
	for _, a := range f.apps[repo] {
		out = append(out, a)
	}
	return out, nil
}

func (f *fakeNoRuns) NoteNoRunApps(_ context.Context, repo string, apps []NoRunApp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("down")
	}
	if f.apps == nil {
		f.apps = map[string]map[int64]NoRunApp{}
	}
	if f.apps[repo] == nil {
		f.apps[repo] = map[int64]NoRunApp{}
	}
	for _, a := range apps {
		f.apps[repo][a.ID] = a
	}
	return nil
}

func (f *fakeNoRuns) ClearNoRunApps(_ context.Context, repo string, ids []int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("down")
	}
	for _, id := range ids {
		delete(f.apps[repo], id)
	}
	return nil
}

func (f *fakeNoRuns) noted(repo string) []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int64
	for id := range f.apps[repo] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// #169: an app that makes a check suite on every push and builds nothing
// for it holds CI for suiteWait on the first head only. Then it is noted,
// and on the next heads its empty queued suite is left out at once, so CI
// is green as soon as the other checks are; while it is waited for, CI
// says when the wait ends. A check run from it (on the head, or a suite
// of it with runs) ends the note, and its empty suites count again.
func TestCommitCIForLearnsAppsThatBuildNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 16, 25, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	green := `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":2,"slug":"github-actions"}}]}`
	emptyPages := func(age time.Duration, more string) string {
		return fmt.Sprintf(`{"total_count":2,"check_suites":[{"status":"completed","created_at":%q,"latest_check_runs_count":1,"app":{"id":2,"slug":"github-actions"}},`+
			`{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":7,"slug":"pages","name":"Cloudflare Pages"}}%s]}`, at(age), at(age), more)
	}
	notes := &fakeNoRuns{}
	read := func(h ciForHost) CI {
		t.Helper()
		c := h.client(t, now)
		c.KeepNoRunApps(notes)
		got, err := c.CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if kept, ok := c.HeadSuites("O", "r", "ABC"); !ok || !kept.SuiteWaitUntil.Equal(got.SuiteWaitUntil) || len(kept.NotWaitedFor) != len(got.NotWaitedFor) {
			t.Fatalf("HeadSuites = %+v %v, want what the read found: %+v", kept, ok, got.HeadSuite)
		}
		return got
	}

	// The first head: waited for, and CI says until when.
	got := read(ciForHost{runs: green, suites: emptyPages(3*time.Minute, "")})
	if want := now.Add(-3 * time.Minute).Add(suiteWait); got.State != ChecksPending || !got.SuiteWaitUntil.Equal(want) {
		t.Fatalf("empty suite 3 minutes old: %s until %v, want pending until %v", got.State, got.SuiteWaitUntil, want)
	}
	if n := notes.noted("o/r"); len(n) != 0 {
		t.Fatalf("noted %v before the wait ended", n)
	}
	// Past the wait: green, and the app is noted.
	got = read(ciForHost{runs: green, suites: emptyPages(suiteWait, "")})
	if got.State != ChecksPassing || !got.SuiteWaitUntil.IsZero() || len(got.NotWaitedFor) != 0 {
		t.Fatalf("past the wait: %+v, want passing", got)
	}
	if n := notes.noted("o/r"); !slices.Equal(n, []int64{7}) {
		t.Fatalf("noted %v, want [7]", n)
	}
	// A new head: green at once, and the app is named as not waited for.
	got = read(ciForHost{runs: green, suites: emptyPages(time.Minute, "")})
	if got.State != ChecksPassing || !got.SuiteWaitUntil.IsZero() || len(got.NotWaitedFor) != 1 || got.NotWaitedFor[0].Label() != "Cloudflare Pages" {
		t.Fatalf("a later head: %+v, want passing with Cloudflare Pages not waited for", got)
	}
	// Another suite still running: pending, and no end is known.
	got = read(ciForHost{runs: green, suites: emptyPages(time.Minute, `,{"status":"in_progress","created_at":"`+at(time.Minute)+`","latest_check_runs_count":2,"app":{"id":9}}`)})
	if got.State != ChecksPending || !got.SuiteWaitUntil.IsZero() {
		t.Fatalf("another suite running: %s until %v, want pending with no end", got.State, got.SuiteWaitUntil)
	}
	// A check the branch requires from the noted app is still waited for.
	got = read(ciForHost{runs: green, rules: pinned("preview", 7), suites: emptyPages(time.Minute, "")})
	if got.State != ChecksPending {
		t.Fatalf("a required check of the noted app: %s, want pending", got.State)
	}
	// Its check run on a head ends the note: that head's empty suite of it
	// counts again.
	ran := `{"total_count":2,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":2,"slug":"github-actions"}},` +
		`{"name":"preview","status":"completed","conclusion":"success","app":{"id":7,"slug":"pages"}}]}`
	got = read(ciForHost{runs: ran, suites: emptyPages(time.Minute, "")})
	if got.State != ChecksPending || len(got.NotWaitedFor) != 0 {
		t.Fatalf("the app ran a check: %+v, want pending on its empty suite", got)
	}
	if n := notes.noted("o/r"); len(n) != 0 {
		t.Fatalf("noted %v after the app ran a check, want none", n)
	}
	// A suite of it with runs ends the note too.
	if err := notes.NoteNoRunApps(context.Background(), "o/r", []NoRunApp{{ID: 7}}); err != nil {
		t.Fatal(err)
	}
	read(ciForHost{runs: green, suites: emptyPages(time.Minute, `,{"status":"completed","created_at":"`+at(time.Minute)+`","latest_check_runs_count":1,"app":{"id":7}}`)})
	if n := notes.noted("o/r"); len(n) != 0 {
		t.Fatalf("noted %v after a suite of the app had runs, want none", n)
	}
}

// Notes that can't be read count as none: the empty suite is waited for
// (fail closed).
func TestCommitCIForWaitsWhenNotesCantBeRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 16, 25, 0, 0, time.UTC)
	green := `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":2}}]}`
	suite := fmt.Sprintf(`{"total_count":1,"check_suites":[{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":7}}]}`, now.Add(-time.Minute).Format(time.RFC3339))
	notes := &fakeNoRuns{apps: map[string]map[int64]NoRunApp{"o/r": {7: {ID: 7}}}, fail: true}
	c := ciForHost{runs: green, suites: suite}.client(t, now)
	c.KeepNoRunApps(notes)
	got, err := c.CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ChecksPending || len(got.NotWaitedFor) != 0 {
		t.Fatalf("notes unreadable: %+v, want pending", got)
	}
}

// #270: while the empty queued suites are all CI waits for, the read names
// their apps (HeadSuite.WaitingFor, kept for the head too); anything else
// that keeps CI from being decided (a check run or status still pending,
// a failure, a missing required check, another suite running) leaves them
// unnamed. The wait itself and its end are the same either way.
func TestCommitCIForNamesAppsOnlyEmptySuitesWaitFor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	run := func(status, conclusion string) string {
		return fmt.Sprintf(`{"total_count":1,"check_runs":[{"name":"test","status":%q,"conclusion":%q,"app":{"id":2,"slug":"github-actions"}}]}`, status, conclusion)
	}
	green := run("completed", "success")
	empty := func(age time.Duration, more string) string {
		return fmt.Sprintf(`{"total_count":3,"check_suites":[{"status":"completed","created_at":%q,"latest_check_runs_count":1,"app":{"id":2,"slug":"github-actions"}},`+
			`{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":9,"slug":"vercel","name":"Vercel"}},`+
			`{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":7,"slug":"pages","name":"Cloudflare Pages"}}%s]}`, at(age), at(age), at(age), more)
	}
	until := now.Add(-3 * time.Minute).Add(suiteWait)
	cases := []struct {
		name    string
		host    ciForHost
		state   string
		until   time.Time
		waiting []string
	}{
		{"only empty suites left", ciForHost{runs: green, suites: empty(3*time.Minute, "")}, ChecksPending, until, []string{"Cloudflare Pages", "Vercel"}},
		{"a check run still running", ciForHost{runs: run("in_progress", ""), suites: empty(3*time.Minute, "")}, ChecksPending, until, nil},
		{"a status still pending", ciForHost{runs: green, statuses: `[{"state":"pending","context":"deploy","created_at":"2026-12-23T00:50:00Z","creator":{"login":"ci-bot","id":5}}]`, suites: empty(3*time.Minute, "")}, ChecksPending, until, nil},
		{"a check run failed", ciForHost{runs: run("completed", "failure"), suites: empty(3*time.Minute, "")}, ChecksFailing, until, nil},
		{"a check run stopped", ciForHost{runs: run("completed", "cancelled"), suites: empty(3*time.Minute, "")}, ChecksPending, until, nil},
		{"a required check missing", ciForHost{runs: green, suites: empty(3*time.Minute, ""), rules: requires("lint")}, ChecksPending, until, nil},
		{"another suite running", ciForHost{runs: green, suites: empty(3*time.Minute, `,{"status":"in_progress","created_at":"2026-12-23T00:55:00Z","latest_check_runs_count":2,"app":{"id":4,"slug":"buildkite"}}`)}, ChecksPending, time.Time{}, nil},
		{"past the wait", ciForHost{runs: green, suites: empty(suiteWait, "")}, ChecksPassing, time.Time{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.host.client(t, now)
			got, err := c.CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, a := range got.WaitingFor {
				names = append(names, a.Label())
			}
			if got.State != tc.state || !got.SuiteWaitUntil.Equal(tc.until) || !slices.Equal(names, tc.waiting) {
				t.Fatalf("CI = %s until %v waiting for %q, want %s until %v waiting for %q", got.State, got.SuiteWaitUntil, names, tc.state, tc.until, tc.waiting)
			}
			kept, ok := c.HeadSuites("o", "r", "abc")
			if !ok || len(kept.WaitingFor) != len(got.WaitingFor) || !kept.SuiteWaitUntil.Equal(got.SuiteWaitUntil) {
				t.Fatalf("HeadSuites = %+v %v, want what the read found: %+v", kept, ok, got.HeadSuite)
			}
		})
	}
}

// #328: the failed check run's page (html_url) comes with its name from
// the same read, and a cancelled sibling isn't listed as failed.
func TestCommitCIFailedKeepsNameAndURL(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprint(w, `{"total_count":2,"check_runs":[`+
				`{"name":"test (rest)","status":"completed","conclusion":"failure","html_url":"https://git.example/o/r/runs/9","completed_at":"2026-12-13T21:00:00Z","app":{"id":15368,"slug":"github-actions"}},`+
				`{"name":"test (web 1)","status":"completed","conclusion":"cancelled","html_url":"https://git.example/o/r/runs/10","completed_at":"2026-12-13T21:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"state":"pending","total_count":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ci, err := c.CommitCI(context.Background(), "o", "r", "abc", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if ci.State != ChecksFailing || len(ci.Failed) != 1 || ci.Failed[0].Name != "test (rest)" || ci.Failed[0].URL != "https://git.example/o/r/runs/9" {
		t.Fatalf("state %q failed %+v, want only test (rest) with its page", ci.State, ci.Failed)
	}
}

func TestHeadSuitesEvictsOnlyTheOldestHead(t *testing.T) {
	t.Parallel()
	c := &Client{}
	sha := func(i int) string { return fmt.Sprintf("sha%04d", i) }
	for i := 0; i <= headSuitesKept; i++ {
		c.keepHeadSuite("o", "r", sha(i), HeadSuite{SuiteWaitUntil: time.Unix(int64(i+1), 0)})
	}
	if _, ok := c.HeadSuites("o", "r", sha(0)); ok {
		t.Fatalf("oldest head still kept past the cap")
	}
	for i := 1; i <= headSuitesKept; i++ {
		h, ok := c.HeadSuites("o", "r", sha(i))
		if !ok || !h.SuiteWaitUntil.Equal(time.Unix(int64(i+1), 0)) {
			t.Fatalf("head %d lost its saved suites: %+v %v", i, h, ok)
		}
	}
}

// #418: a required check that never reported on the head is named
// (HeadSuite.Missing, kept for the head too) only when nothing else keeps
// CI from being decided. It counts as missing either way: CI stays pending.
func TestCommitCIForNamesRequiredChecksThatNeverReported(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	run := func(name, status, conclusion string) string {
		return fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%q,"app":{"id":2,"slug":"github-actions"}}`, name, status, conclusion)
	}
	runs := func(all ...string) string {
		return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(all), strings.Join(all, ","))
	}
	green := run("test", "completed", "success")
	suite := func(status string, count int) string {
		return fmt.Sprintf(`{"total_count":1,"check_suites":[{"status":%q,"created_at":%q,"latest_check_runs_count":%d,"app":{"id":4,"slug":"buildkite"}}]}`,
			status, now.Add(-time.Minute).Format(time.RFC3339), count)
	}
	cases := []struct {
		name    string
		host    ciForHost
		state   string
		missing []string
	}{
		{"never reported", ciForHost{runs: runs(green), rules: requires("test", "title", "cla")}, ChecksPending, []string{"cla", "title"}},
		{"reported by another app than the pinned one", ciForHost{runs: runs(green), rules: pinned("test", 9)}, ChecksPending, []string{"test"}},
		{"Mergepace's own check", ciForHost{runs: runs(green), rules: requires("test", "ci-0")}, ChecksPassing, nil},
		{"own check and another", ciForHost{runs: runs(green), rules: requires("ci-0", "cla")}, ChecksPending, []string{"cla"}},
		{"nothing has run yet", ciForHost{rules: requires("cla")}, ChecksPending, nil},
		{"a check still running", ciForHost{runs: runs(green, run("lint", "in_progress", "")), rules: requires("cla")}, ChecksPending, nil},
		{"a check failed", ciForHost{runs: runs(green, run("lint", "completed", "failure")), rules: requires("cla")}, ChecksFailing, nil},
		{"a check stopped", ciForHost{runs: runs(green, run("lint", "completed", "cancelled")), rules: requires("cla")}, ChecksPending, nil},
		{"a suite still running", ciForHost{runs: runs(green), suites: suite("in_progress", 1), rules: requires("cla")}, ChecksPending, nil},
		{"an empty suite still counts", ciForHost{runs: runs(green), suites: suite("queued", 0), rules: requires("cla")}, ChecksPending, nil},
		{"statuses can't be read", ciForHost{runs: runs(green), statuses: "500", rules: requires("cla")}, ChecksFailing, nil},
		{"what is required can't be read", ciForHost{runs: runs(green), rules: "500"}, ChecksPending, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.host.client(t, now)
			got, err := c.CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tc.state || !slices.Equal(got.Missing, tc.missing) {
				t.Fatalf("CI = %s, missing %q; want %s, missing %q", got.State, got.Missing, tc.state, tc.missing)
			}
			if kept, _ := c.HeadSuites("o", "r", "abc"); !slices.Equal(kept.Missing, tc.missing) {
				t.Fatalf("kept for the head: missing %q, want %q", kept.Missing, tc.missing)
			}
		})
	}
}

// A green status dropped for who posted it did report: the check isn't
// named as never reported, though CI still waits for one that counts.
func TestCommitCIForDroppedStatusIsNotMissing(t *testing.T) {
	t.Parallel()
	h := ciForHost{
		runs:     `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":2,"slug":"github-actions"}}]}`,
		statuses: `[{"state":"success","context":"cla","created_at":"2026-12-23T00:50:00Z","creator":{"login":"octo","id":5}}]`,
		rules:    requires("cla"),
	}
	got, err := h.client(t, time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)).CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", []string{"octo"}, nil)
	if err != nil || got.State != ChecksPending || len(got.Missing) != 0 {
		t.Fatalf("CI = %s, missing %q (%v), want pending with none named", got.State, got.Missing, err)
	}
}

func TestStillRequired(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, rules string
		want, fails bool
	}{
		{"one of them still is", requires("test", "title"), true, false},
		{"none is", requires("test"), false, false},
		{"can't be read", "500", false, true},
	} {
		got, err := ciForHost{rules: tc.rules}.client(t, now).StillRequired(context.Background(), "o", "r", "main", []string{"cla", "title"})
		if got != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: %v %v", tc.name, got, err)
		}
	}
}
