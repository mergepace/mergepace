package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

func TestReplayEndToEnd(t *testing.T) {
	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()

	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.PostForm(srv.URL+"/replay", url.Values{"repo": {"https://github.com/acme/app"}, "days": {"3"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/replay/") {
		t.Fatalf("got %d to %q", resp.StatusCode, loc)
	}

	// Done once nothing refreshes and nothing is loading: the changed
	// files come after the rest of the report (#1430).
	body := replayReport(t, c, srv.URL+loc+"/status")
	for _, want := range []string{"pull requests merged", "api/openapi.yaml", "main over time",
		"(3 h 6 min)", "half finished within 6 min", `<time datetime="`, " UTC</time>", "CI runs were cancelled before they finished"} {
		if !strings.Contains(body, want) {
			t.Errorf("report missing %q", want)
		}
	}
	// The "You can change" card shows the ci suggestion with its
	// one action (one of the fake's three runs was cancelled).
	// Its "See how" needs docs outside the guide (MERGEPACE_DOCS_URL,
	// unset here: #1881), so it says it isn't available instead.
	for _, want := range []string{"You can change", "Wait briefly after a push before starting heavy CI", "Not available on this server yet"} {
		if !strings.Contains(body, want) {
			t.Errorf("report missing %q", want)
		}
	}
	if strings.Contains(body, "See how") || strings.Contains(body, privateRepo) {
		t.Error("report links to docs this server doesn't have")
	}
	// Nothing here is something Mergepace can do yet: reverting the commit
	// that breaks main is never suggested.
	if strings.Contains(body, "Revert the commit") {
		t.Error("report suggests a revert")
	}
	// The red stretch's SVG title is plain text, so it carries no time
	// (a time there would be UTC, not the viewer's zone: #2770).
	if m := regexp.MustCompile(`<title>ci was failing here</title>`).FindStringSubmatch(body); m == nil {
		t.Error("red stretch title: not \"ci was failing here\"")
	}
	if regexp.MustCompile(`\d\.\d+ (h|min)\b`).MatchString(body) || strings.Contains(body, "runner-minutes") {
		t.Errorf("report still shows decimal hours or runner-minutes")
	}
	code, js := get(t, c, srv.URL+loc+"/json")
	if code != 200 || !strings.Contains(js, `"repo": "acme/app"`) {
		t.Errorf("json: %d %s", code, js)
	}
}

func TestMissingRepoShowsFriendlyError(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, _ := c.PostForm(srv.URL+"/replay", url.Values{"repo": {"acme/nope"}})
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	// Done once nothing refreshes and nothing is loading: the changed
	// files come after the rest of the report (#1430).
	body := replayReport(t, c, srv.URL+loc+"/status")
	if !strings.Contains(body, "Repository not found") {
		t.Fatalf("expected a not-found message, got: %s", body)
	}
}

func TestDurations(t *testing.T) {
	t.Parallel()

	for h, want := range map[float64]string{
		0:            "0 min",
		-1:           "0 min",
		0.004:        "under 1 min",
		1.0 / 6:      "10 min",
		0.2:          "12 min",
		59.4 / 60:    "59 min",
		59.6 / 60:    "1 h",
		1:            "1 h",
		1 + 1.0/3:    "1 h 20 min",
		2:            "2 h",
		26.5:         "26 h 30 min",
		1.0/3 + 1e-9: "20 min",
	} {
		if got := replay.FormatHours(h); got != want {
			t.Errorf("FormatHours(%v) = %q, want %q", h, got, want)
		}
	}
	if got := replay.FormatMinutes(7.3); got != "7 min" {
		t.Errorf("FormatMinutes(7.3) = %q", got)
	}
	if got := replay.FormatMinutes(130); got != "2 h 10 min" {
		t.Errorf("FormatMinutes(130) = %q", got)
	}
}

// A report's agent lists are those of the repository with its current ID
// (#1124): a replaced repository has the server's, and while the ID can't
// be read there is no report, and the message says to try again.
func TestReportRepoID(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.AgentBranchPrefixes = []string{"bot/"} })
	ctx := context.Background()
	if c, err := app.repoConfigChecked(ctx, "acme/app"); err != nil || !slices.Contains(c.Agents.BranchPrefixes, "bot/") {
		t.Fatalf("own: %v %v", c.Agents.BranchPrefixes, err)
	}
	h.set("acme/app", "43")
	if c, _ := app.repoConfigChecked(ctx, "acme/app"); slices.Contains(c.Agents.BranchPrefixes, "bot/") {
		t.Fatalf("replaced: the old repository's lists %v", c.Agents.BranchPrefixes)
	}
	h.set("acme/app", "")
	if _, err := app.repoConfigChecked(ctx, "acme/app"); !settingsStop(err) {
		t.Fatalf("ID unknown: %v; want a stop", err)
	}
	j := &job{Repo: "acme/app", Days: 7}
	app.run(j)
	if !j.Done || !strings.Contains(j.Err, "try again") || j.Report != nil {
		t.Fatalf("ID unknown: report %+v", j)
	}
}

// A replay that is done but still reading its changed files keeps
// refreshing its status card until they are in (#1430); then it stops.
func TestReplayStatusRefreshesWhileFilesLoad(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	srv := serveApp(t, app)
	set := func(pending bool) {
		app.mu.Lock()
		app.jobs["j"] = &job{ID: "j", Repo: "acme/app", Days: 7, Started: app.Now(), Done: true, Progress: "Done", Report: &replay.Report{DefaultBranch: "main", FilesPending: pending}}
		app.mu.Unlock()
	}
	set(true)
	code, body := get(t, srv.Client(), srv.URL+"/replay/j/status")
	if code != http.StatusOK || !strings.Contains(body, `hx-get="/replay/j/status"`) || !strings.Contains(body, "Loading") {
		t.Fatalf("files pending: %d, want a refreshing card with Loading:\n%s", code, body)
	}
	set(false)
	if _, body = get(t, srv.Client(), srv.URL+"/replay/j/status"); strings.Contains(body, "hx-trigger") || strings.Contains(body, "Loading") {
		t.Fatalf("files in: still refreshing or loading:\n%s", body)
	}
}

// The hourly refresh of stored reports leaves one replay slot free for
// people (#2056): of two stale reports it starts one, a person's replay
// still gets the other slot, and with a cap of 1 it starts none.
func TestRefreshLeavesASlot(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * refreshAge)
	stale := func() map[string]*job {
		return map[string]*job{
			"a": {ID: "a", Repo: "acme/app", Days: 7, Started: old, Done: true},
			"b": {ID: "b", Repo: "acme/other", Days: 7, Started: old, Done: true},
		}
	}
	var started []*job
	s := &Server{jobs: stale(), Now: func() time.Time { return now }}
	s.runReport = func(j *job) { started = append(started, j) } // under s.mu
	markWanted(s, now, "acme/app", 7, "acme/other", 7)
	if n := s.RefreshReplays(0, 5); n != 1 || len(started) != 1 {
		t.Fatalf("refresh started %d reads, want 1", n)
	}
	if !s.addJob(&job{ID: "mine", Repo: "acme/app", Days: 30, Started: now}) {
		t.Fatal("a person's replay was refused while one refresh is read")
	}

	started = nil
	one := &Server{jobs: stale(), Now: func() time.Time { return now }, MaxRunning: 1}
	one.runReport = func(j *job) { started = append(started, j) }
	markWanted(one, now, "acme/app", 7, "acme/other", 7)
	if n := one.RefreshReplays(0, 5); n != 0 || len(started) != 0 {
		t.Fatalf("with a cap of 1 the refresh started %d reads", n)
	}
	if !one.addJob(&job{ID: "mine", Repo: "acme/app", Days: 30, Started: now}) {
		t.Fatal("a person's replay was refused with a cap of 1")
	}
}

// A refresh after a webhook event leaves a replay slot free for people
// too (#2056, #2016): of the repository's two stale reports it starts
// one, a person's replay still gets the other slot, and with a cap of 1
// it starts none.
func TestRefreshAfterMergeLeavesASlot(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * refreshAge)
	stale := func() map[string]*job {
		return map[string]*job{
			"a": {ID: "a", Repo: "acme/app", Days: 7, Started: old, Done: true},
			"b": {ID: "b", Repo: "acme/app", Days: 30, Started: old, Done: true},
		}
	}
	var started []*job
	s := &Server{jobs: stale(), Now: func() time.Time { return now }}
	s.runReport = func(j *job) { started = append(started, j) } // under s.mu
	markViewed(s, now, "acme/app", 7, 30)
	s.refreshAfterMerge("acme/app")
	if len(started) != 1 {
		t.Fatalf("refresh after an event started %d reads, want 1", len(started))
	}
	if !s.addJob(&job{ID: "mine", Repo: "acme/app", Days: 90, Started: now}) {
		t.Fatal("a person's replay was refused while one refresh is read")
	}

	started = nil
	one := &Server{jobs: stale(), Now: func() time.Time { return now }, MaxRunning: 1}
	one.runReport = func(j *job) { started = append(started, j) }
	markViewed(one, now, "acme/app", 7, 30)
	one.refreshAfterMerge("acme/app")
	if len(started) != 0 {
		t.Fatalf("with a cap of 1 the refresh after an event started %d reads", len(started))
	}
	if !one.addJob(&job{ID: "mine", Repo: "acme/app", Days: 90, Started: now}) {
		t.Fatal("a person's replay was refused with a cap of 1")
	}
}

// run keeps when a read ended (job.Ended), failed or not, so a retry can
// count from then (#2056).
func TestRunKeepsWhenItEnded(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Minute)
	app.Now = func() time.Time { return end }
	for _, repo := range []string{"acme/app", "acme/nope"} {
		j := &job{ID: repo, Repo: repo, Days: 7, Started: start}
		app.run(j)
		app.mu.Lock()
		done, ended, failed := j.Done, j.Ended, j.Err
		app.mu.Unlock()
		if !done || !ended.Equal(end) {
			t.Errorf("%s (err %q): done %v, ended %v, want %v", repo, failed, done, ended, end)
		}
		if (repo == "acme/nope") != (failed != "") {
			t.Errorf("%s: err %q", repo, failed)
		}
	}
}

// lostReplayJobs is a shared Report read row another copy took over: every
// write answers that it isn't this copy's any more.
type lostReplayJobs struct{}

func (lostReplayJobs) ClaimReplayJob(context.Context, store.ReplayJob, time.Time, time.Time) (bool, error) {
	return true, nil
}

func (lostReplayJobs) UpdateReplayJob(context.Context, store.ReplayJob) (int64, bool, error) {
	return 0, false, nil
}

func (lostReplayJobs) ReplayJob(context.Context, string, int, string, int64) (store.ReplayJob, bool, error) {
	return store.ReplayJob{}, false, nil
}

// A read whose shared row another copy took over is not saved to the
// history here: that copy's read is the one saved, so the history holds
// one read of the period (#3322). A read this copy keeps is saved.
func TestReplayLostToAnotherCopyNotSaved(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	s := &Server{Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }, jobs: map[string]*job{}, ReplayJobs: lostReplayJobs{}}
	lost := &job{ID: "lost", Repo: "acme/app", Days: 14, Started: now, Progress: "Starting"}
	kept := &job{ID: "kept", Repo: "acme/app", Days: 7, Started: now, Progress: "Starting"}
	s.jobs[lost.ID], s.jobs[kept.ID] = lost, kept
	if !s.claimShared(lost) {
		t.Fatal("couldn't claim the read")
	}
	// The numbers and files are in; the write finds another copy took it.
	s.mu.Lock()
	lost.Report = &replay.Report{Repo: "acme/app", PullsMerged: 3}
	lost.Done, lost.Ended, lost.Progress = true, now, "Done"
	kept.Report = &replay.Report{Repo: "acme/app", PullsMerged: 2}
	kept.Done, kept.Ended, kept.Progress = true, now, "Done"
	s.mu.Unlock()
	s.share(lost, true)
	s.mu.Lock()
	shared := lost.shared
	s.mu.Unlock()
	if shared {
		t.Fatal("this copy still writes a read another copy took over")
	}
	var ids []string
	for _, r := range s.UnsavedReplays() {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"kept"}) {
		t.Errorf("replays to save: %v, want only kept", ids)
	}
}

// A stopped shared read says what really happens next: it starts again by
// itself, not "in a few minutes" (#3322).
func TestReadStoppedMessage(t *testing.T) {
	t.Parallel()
	if strings.Contains(msgReadStopped, "few minutes") || !strings.Contains(msgReadStopped, "starts again by itself") {
		t.Errorf("msgReadStopped = %q", msgReadStopped)
	}
}

// A refresh after a webhook event reads a report again only once it is
// webhookRefreshAge (30 min) old, and starts one read per event even when
// several periods are stale: on a busy repository the 5-minute gap made
// the Report the top GitHub caller (#3121).
func TestRefreshAfterMergeWaitsAnHourAndReadsOne(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 13, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Minute)
	var started []*job
	s := &Server{jobs: map[string]*job{
		"a": {ID: "a", Repo: "acme/app", Days: 7, Started: recent, Done: true},
	}, Now: func() time.Time { return now }}
	s.runReport = func(j *job) { started = append(started, j) }
	markViewed(s, now, "acme/app", 7)
	s.refreshAfterMerge("acme/app")
	if len(started) != 0 {
		t.Fatalf("a report read 10 minutes ago was read again after an event (%d reads)", len(started))
	}

	old := now.Add(-2 * time.Hour)
	s = &Server{jobs: map[string]*job{
		"a": {ID: "a", Repo: "acme/app", Days: 3, Started: old, Done: true},
		"b": {ID: "b", Repo: "acme/app", Days: 7, Started: old, Done: true},
		"c": {ID: "c", Repo: "acme/app", Days: 14, Started: old, Done: true},
	}, Now: func() time.Time { return now }, MaxRunning: 5}
	started = nil
	s.runReport = func(j *job) { started = append(started, j) }
	markViewed(s, now, "acme/app", 3, 7)
	s.refreshAfterMerge("acme/app")
	if len(started) != 1 {
		t.Fatalf("one event started %d reads of three stale reports, want 1", len(started))
	}
}

// A Report read keeps the repository's pull requests, so the next read, of
// any period, asks the code host only for what changed (#3399).
func TestReplayKeepsPullRequestsForTheNextRead(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := serveApp(t, app)
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.PostForm(srv.URL+"/replay", url.Values{"repo": {"https://github.com/acme/app"}, "days": {"7"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	replayReport(t, c, srv.URL+loc+"/status")
	app.replays.For("acme/app") // would make a new, empty list if none was kept
	if got := app.replays.Len(); got != 1 {
		t.Errorf("kept lists: got %d, want 1 (one repository)", got)
	}
}
