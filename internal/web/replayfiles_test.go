package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
)

// slowFilesGitHub is fakeGitHub whose changed-files reads wait for release.
func slowFilesGitHub(t *testing.T, release <-chan struct{}) *httptest.Server {
	t.Helper()
	inner := fakeGitHub(t)
	t.Cleanup(inner.Close)
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		resp, err := githubtest.HTTP(inner).Get(inner.URL + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
}

func newReplayApp(t *testing.T, gh *httptest.Server) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.HotFiles = []string{"api/openapi.yaml"}
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func jobState(app *Server, id string) (done bool, rep *replay.Report) {
	app.mu.Lock()
	defer app.mu.Unlock()
	j := app.jobs[id]
	return j.Done, j.Report
}

func TestNumbersShowBeforeChangedFiles(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	gh := slowFilesGitHub(t, release)
	defer gh.Close()
	app := newReplayApp(t, gh)
	j := &job{ID: "j1", Repo: "acme/app", Days: 7, Started: app.Now()}
	app.addJob(j)
	go app.run(j)

	waitUntil(t, "the numbers (they don't wait for changed files)", func() bool {
		done, rep := jobState(app, "j1")
		return done && rep != nil
	})
	if _, rep := jobState(app, "j1"); !rep.FilesPending || rep.PullsMerged != 1 {
		t.Fatalf("first report: pending=%v merged=%d", rep.FilesPending, rep.PullsMerged)
	}
	if rs := app.UnsavedReplays(); len(rs) != 0 {
		t.Fatalf("a report without its files was saved: %d", len(rs))
	}
	srv := serveApp(t, app)
	// The page's rows load themselves again, and so do the panels that hold
	// the numbers and the files.
	const again = `hx-trigger="every 2s"`
	read := func() string {
		t.Helper()
		_, rows := get(t, srv.Client(), srv.URL+"/r/acme/app/report/part?days=7&full=1")
		numbers, files := getPanel(t, srv.Client(), srv.URL, "rp1?days=7"), getPanel(t, srv.Client(), srv.URL, "rp2?days=7")
		_, rep := jobState(app, "j1")
		for name, part := range map[string]string{"rows": rows, "numbers": numbers, "files": files} {
			if strings.Contains(part, again) != rep.FilesPending {
				t.Errorf("%s: loads itself again %v while files are pending %v", name, !rep.FilesPending, rep.FilesPending)
			}
		}
		return rows + numbers + files
	}
	body := read()
	if !strings.Contains(body, `id="numbers-title">Numbers<`) || !strings.Contains(body, "Reading the changed files") || strings.Contains(body, "api/openapi.yaml") {
		t.Errorf("while files load:\n%s", body)
	}

	close(release)
	waitUntil(t, "the changed files to arrive", func() bool {
		_, rep := jobState(app, "j1")
		return !rep.FilesPending
	})
	body = read()
	if !strings.Contains(body, "api/openapi.yaml") || strings.Contains(body, "Reading the changed files") {
		t.Errorf("after files loaded:\n%s", body)
	}
	if rs := app.UnsavedReplays(); len(rs) != 1 {
		t.Errorf("finished report not saved: %d", len(rs))
	}
}

func TestVisitShowsStoredReportAndTimerRefreshes(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	close(release)
	gh := slowFilesGitHub(t, release)
	defer gh.Close()
	app := newReplayApp(t, gh)
	old := app.Now().Add(-24 * time.Hour)
	app.mu.Lock()
	app.jobs["old"] = &job{ID: "old", Repo: "acme/app", Days: 7, Started: old, Done: true, Progress: "Done", Report: &replay.Report{DefaultBranch: "main"}}
	app.mu.Unlock()

	// A visit shows it however old it is, and reads again behind it.
	c, ok, _ := app.latestOrStart("acme/app", 7, true)
	if !ok || c.ID != "old" {
		t.Fatalf("visit got %q, want the stored report", c.ID)
	}
	// The new read is the latest now; the timer has nothing to do.
	if n := app.RefreshReplays(0, 5); n != 0 {
		t.Fatalf("timer started %d reads, want 0", n)
	}
}

func TestVisitKeepsStoredReportDuringAndAfterFailedRefresh(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	now := app.Now()
	app.mu.Lock()
	app.jobs["good"] = &job{ID: "good", Repo: "acme/app", Days: 7, Started: now.Add(-2 * time.Hour), Done: true, Progress: "Done", Report: &replay.Report{DefaultBranch: "main"}}
	app.jobs["run"] = &job{ID: "run", Repo: "acme/app", Days: 7, Started: now.Add(-time.Minute), Progress: "Reading"}
	app.mu.Unlock()
	if c, _, busy := app.latestOrStart("acme/app", 7, true); c.ID != "good" || busy {
		t.Fatalf("during a refresh the visit got %q, want the stored report", c.ID)
	}
	app.mu.Lock()
	app.jobs["run"].Done, app.jobs["run"].Err = true, "Couldn't read this repository."
	app.mu.Unlock()
	if c, _, _ := app.latestOrStart("acme/app", 7, false); c.ID != "good" {
		t.Fatalf("after a failed refresh the visit got %q, want the stored report", c.ID)
	}
}

func TestRefreshSkipsReportWhileFilesPending(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	app.mu.Lock()
	app.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Started: app.Now().Add(-time.Hour), Done: true, Report: &replay.Report{FilesPending: true}}
	app.mu.Unlock()
	if n := app.RefreshReplays(time.Minute, 5); n != 0 {
		t.Fatalf("started %d reads while files were still being read, want 0", n)
	}
}

func TestVisitShowsFullReportWhileNewFilesLoad(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	now := app.Now()
	app.mu.Lock()
	app.jobs["full"] = &job{ID: "full", Repo: "acme/app", Days: 7, Started: now.Add(-2 * time.Hour), Done: true, Progress: "Done", Report: &replay.Report{DefaultBranch: "main"}}
	app.jobs["new"] = &job{ID: "new", Repo: "acme/app", Days: 7, Started: now.Add(-time.Minute), Done: true, Progress: "Done", Report: &replay.Report{FilesPending: true}}
	app.mu.Unlock()
	if c, _, _ := app.latestOrStart("acme/app", 7, false); c.ID != "full" {
		t.Fatalf("got %q, want the previous full report", c.ID)
	}
	// With no full report, the pending one is shown.
	app.mu.Lock()
	delete(app.jobs, "full")
	app.mu.Unlock()
	if c, _, _ := app.latestOrStart("acme/app", 7, false); c.ID != "new" {
		t.Fatalf("got %q, want the pending report when it is the only one", c.ID)
	}
}

// A report whose changed files couldn't be read is not read again within
// the hour (#3452): those reads fail when GitHub's budget is low, and
// retrying every few minutes kept it low. After an hour it is read again.
func TestRefreshWaitsAnHourAfterFailedFiles(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	app.mu.Lock()
	app.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Started: app.Now().Add(-10 * time.Minute), Done: true, Report: &replay.Report{FilesFailed: true}}
	app.mu.Unlock()
	markWanted(app, app.Now(), "acme/app", 7)
	if n := app.RefreshReplays(0, 5); n != 0 {
		t.Fatalf("started %d reads 10 minutes after the files failed, want 0", n)
	}
	app.mu.Lock()
	app.jobs["a"].Started = app.Now().Add(-61 * time.Minute)
	app.mu.Unlock()
	if n := app.RefreshReplays(0, 5); n != 1 {
		t.Fatalf("started %d reads an hour after the files failed, want 1", n)
	}
}

func TestRefreshLeavesRecentFailedFilesReport(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	app.mu.Lock()
	app.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Started: app.Now().Add(-time.Minute), Done: true, Report: &replay.Report{FilesFailed: true}}
	app.mu.Unlock()
	if n := app.RefreshReplays(0, 5); n != 0 {
		t.Fatalf("started %d reads, want 0 within the hour", n)
	}
}

func TestReplayErrorTextSaysWhatGitHubRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, status, body, want string
	}{
		{"404", "404", `{"message":"Not Found"}`, "Repository not found, or Mergepace has no access to it."},
		{"not accessible by integration", "403", `{"message":"Resource not accessible by integration"}`, "Repository not found, or Mergepace has no access to it."},
		{"single sign-on", "403", `{"message":"Resource protected by organization SAML enforcement."}`,
			"GitHub refused to read this repository: Resource protected by organization SAML enforcement. Ask an organization owner to allow Mergepace."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code := 404
			if tc.status == "403" {
				code = 403
			}
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, tc.body, code)
			}))
			defer gh.Close()
			app := newReplayApp(t, gh)
			j := &job{ID: "j1", Repo: "acme/app", Days: 7, Started: app.Now()}
			app.addJob(j)
			app.run(j)
			app.mu.Lock()
			defer app.mu.Unlock()
			if !j.Done || j.Err != tc.want {
				t.Errorf("done=%v err=%q, want %q", j.Done, j.Err, tc.want)
			}
		})
	}
}
