package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// hookFeed is a github.RunFeed in memory that records what it keeps.
type hookFeed struct {
	mu             sync.Mutex
	runs           []github.Run
	jobs           []github.CIJob
	repos          []string
	runsAt, jobsAt time.Time
}

func (f *hookFeed) SaveRuns(_ context.Context, repo string, runs []github.Run, event bool, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range runs {
		f.runs = append([]github.Run{r}, f.runs...)
	}
	if event {
		f.repos, f.runsAt = append(f.repos, repo), at
	}
	return nil
}

func (f *hookFeed) SaveJobs(_ context.Context, repo string, jobs []github.CIJob, event bool, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, jobs...)
	if event {
		f.repos, f.jobsAt = append(f.repos, repo), at
	}
	return nil
}

func (f *hookFeed) Runs(context.Context, string) ([]github.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]github.Run(nil), f.runs...), nil
}

func (f *hookFeed) Jobs(_ context.Context, _ string, ids []int64) ([]github.CIJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []github.CIJob
	for _, j := range f.jobs {
		for _, id := range ids {
			if j.RunID == id {
				out = append(out, j)
			}
		}
	}
	return out, nil
}

func (f *hookFeed) LastEvents(context.Context, string) (time.Time, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runsAt, f.jobsAt, nil
}

// #3500: a workflow_run delivery keeps its run and a workflow_job delivery
// its job, noting that events arrive; from then on the runner wait is
// read from them, with no call to GitHub. A delivery whose payload doesn't
// carry its run or job keeps nothing.
func TestWebhookKeepsRunsAndJobs(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"workflow_runs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), Now: func() time.Time { return time.Unix(0, now.Load()) }}
	feed := &hookFeed{}
	client.KeepRuns(feed)
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	ctx := context.Background()

	// The first read fills the feed from GitHub (nothing ran yet).
	if got, err := client.RunnerWaits(ctx, "acme", "app", time.Now().Add(-30*time.Minute)); err != nil || len(got) != 0 {
		t.Fatalf("first read = %v, %v", got, err)
	}
	read := calls.Load()
	now.Add(int64(9 * time.Minute))

	created := time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Second)
	deliverOK(t, srv.URL, "workflow_run", `{"action":"requested","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":7,"name":"ci","head_branch":"main","head_sha":"abc1234","event":"push","status":"queued","run_attempt":1,"created_at":"`+stamp(created)+`","updated_at":"`+stamp(created)+`"}}`)
	deliverOK(t, srv.URL, "workflow_job", `{"action":"queued","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_job":{"id":70,"run_id":7,"run_attempt":1,"status":"queued","created_at":"`+stamp(created)+`","started_at":"`+stamp(created)+`"}}`)
	// Without its run or job: nothing kept.
	deliverOK(t, srv.URL, "workflow_job", `{"action":"queued","repository":{"full_name":"acme/app","default_branch":"main"}}`)
	deliverOK(t, srv.URL, "workflow_job", `{"action":"queued","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_job":{"id":71,"status":"queued"}}`)

	feed.mu.Lock()
	runs, jobs, repos := len(feed.runs), len(feed.jobs), feed.repos
	feed.mu.Unlock()
	if runs != 1 || jobs != 1 || len(repos) != 2 || repos[0] != "acme/app" {
		t.Fatalf("kept %d runs, %d jobs for %v; want the run and the job, for acme/app", runs, jobs, repos)
	}
	// Past the backstop's reuse: only the events can answer.
	now.Add(int64(2 * time.Minute))
	got, err := client.RunnerWaits(ctx, "acme", "app", time.Now().Add(-30*time.Minute))
	if err != nil || len(got) != 1 || !got[0].Created.Equal(created) || !got[0].Started.IsZero() {
		t.Fatalf("runner wait from events = %+v, %v; want the queued job", got, err)
	}
	if calls.Load() != read {
		t.Fatalf("GitHub read %d more times, want none", calls.Load()-read)
	}
}
