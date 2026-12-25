package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/settings"
)

// ranDue is due work in memory that notes each run, one that failed too:
// these tests are about what starts a job, not what it does.
type ranDue struct {
	*memDueWork
	mu  sync.Mutex
	ran []string // "job repo"
}

func (r *ranDue) DoneDueWork(ctx context.Context, job, repo, holder string, ran, next time.Time, failures int) (bool, error) {
	r.mu.Lock()
	r.ran = append(r.ran, job+" "+repo)
	r.mu.Unlock()
	return r.memDueWork.DoneDueWork(ctx, job, repo, holder, ran, next, failures)
}

func (r *ranDue) runs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ran)
}

// answers is an HTTP transport that asks h in the same goroutine, with no
// network, so a test on a fake clock can use it.
type answers struct{ h http.Handler }

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, r)
	return w.Result(), nil
}

// loopServer is a server with CPU all the time (always mode) and due work
// in memory, whose GitHub App lists acme/app.
func loopServer(t *testing.T) (*Server, *ranDue) {
	t.Helper()
	mem := &ranDue{memDueWork: newMemDueWork()}
	due, err := duework.New(mem, duework.Options{Holder: "copy-a", Now: time.Now, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	app := ghapp.New(99, testAppKey(t), "https://github.test")
	app.HTTP = &http.Client{Transport: answers{githubtest.Routes{
		"/app/installations":                 `[{"id":7}]`,
		"/app/installations/7/access_tokens": `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
		"/installation/repositories":         `{"repositories":[{"full_name":"acme/app"}]}`,
	}}}
	return &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now, Background: duework.Always, Due: due, App: app}, mem
}

// inLoop starts keep and the scheduler's loop, as an always-mode server
// does, runs then, and stops both.
func inLoop(t *testing.T, s *Server, keep func(context.Context), then func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var on sync.WaitGroup
	on.Go(func() { keep(ctx) })
	on.Go(func() { s.Due.Loop(ctx, 1, nil) })
	then()
	cancel()
	on.Wait()
}

// Each job that has no loop of its own runs on an always-mode server: only
// the scheduler's loop starts it, and that runs a job only when it is
// marked for it (duework.Job.Loop).
func TestJobsRunInAlwaysMode(t *testing.T) {
	testAppKey(t) // made once, outside the fake clock
	t.Parallel()
	for name, c := range map[string]struct {
		job string
		set func(t *testing.T, s *Server) (keep func(context.Context))
	}{
		"status issue": {statusIssueJobName, func(_ *testing.T, s *Server) func(context.Context) {
			s.RepoFiles = countedFiles{fakeRepoFiles{file: "alerts:\n  issue: true\n", found: true}, new(atomic.Int32)}
			s.StatusIssues = fakeIssueWriter{}
			return s.KeepStatusIssues
		}},
		"daily digest": {digestJobName, func(t *testing.T, s *Server) func(context.Context) {
			sealer, err := secret.NewSealer("digest test key: at least thirty-two characters long")
			if err != nil {
				t.Fatal(err)
			}
			s.Launch.Sealer, s.Connections = sealer, &fakeConnections{}
			s.Connectables = &integration.Registry[integration.Connectable]{}
			integration.RegisterConnectableIn(s.Connectables, &digest.Webhook{})
			return s.KeepDigests
		}},
		"deploy fact": {deployJobName, func(_ *testing.T, s *Server) func(context.Context) {
			deployFactsOn(s)
			return s.KeepDeployFacts
		}},
		"learning trials": {runner.JobName, func(t *testing.T, s *Server) func(context.Context) {
			s.Settings = &settings.Store{Base: config.Default()}
			if n, _ := s.Settings.Restore([]settings.Settings{settings.From("acme/app", config.Default())}); n != 1 {
				t.Fatal("the saved settings weren't taken")
			}
			return KeepLearning(s, noTrials{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, mem := loopServer(t)
				inLoop(t, s, c.set(t, s), func() {
					time.Sleep(time.Minute)
					synctest.Wait()
				})
				if got := mem.runs(); !slices.Contains(got, c.job+" acme/app") {
					t.Fatalf("ran %q in a minute, want %q for acme/app", got, c.job)
				}
			})
		})
	}
}

// deployFactsOn gives s one repository with a deploy to read, and returns
// its files, which count the reads.
func deployFactsOn(s *Server) *headCounts {
	files := &headCounts{deployFiles: deployFiles{head: "aaa1111"}, n: map[string]int{}}
	at := time.Now()
	s.Deploys, s.RepoFiles = &deployFacts{}, files
	s.deployHost = &deployReads{passed: at, seen: []deploy.Seen{{Commit: "aaa1111", At: at, Done: true, OK: true}}}
	s.deployRepos = func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
	return files
}

// In always mode a push reads the repository's deploy fact again once the
// burst is over, long before the job's own pace would.
func TestDeployEventWakesJobInAlwaysMode(t *testing.T) {
	testAppKey(t)
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, mem := loopServer(t)
		deployFactsOn(s)
		inLoop(t, s, s.KeepDeployFacts, func() {
			time.Sleep(loopSettles)
			synctest.Wait()
			before := len(mem.runs())
			if before != 1 {
				t.Errorf("%d runs before the push, want 1", before)
			}
			for range 3 { // a burst makes one read
				s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
			}
			time.Sleep(deployDebounce - time.Second)
			synctest.Wait()
			if n := len(mem.runs()) - before; n != 0 {
				t.Errorf("%d runs before the burst was over, want 0", n)
			}
			time.Sleep(deployJitter + 2*time.Second)
			synctest.Wait()
			if n := len(mem.runs()) - before; n != 1 {
				t.Errorf("%d runs after the burst, want 1", n)
			}
		})
	})
}

// loopSettles is long enough for the loop's first look and shorter than
// deployEvery less a debounce, so only the push can make the next run.
const loopSettles = 20 * time.Second
