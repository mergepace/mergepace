package web

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/duework"
)

// #4913: in requests mode the deploy fact is a due-work job. With a clock
// that never moves, facts are read only when the job runs (each repository
// once, then none while nothing is due), and a deploy event makes the next
// run read that repository first and alone.
func TestDeployFactsAsDueWork(t *testing.T) {
	t.Parallel()
	files := &headCounts{deployFiles: deployFiles{head: "aaa1111"}, n: map[string]int{}}
	host := &deployReads{passed: tickNow, seen: []deploy.Seen{{Commit: "aaa1111", At: tickNow, Done: true, OK: true}}}
	app := &Server{Deploys: &deployFacts{}, RepoFiles: files, deployHost: host, Now: func() time.Time { return tickNow },
		Log: slog.New(slog.DiscardHandler), Background: duework.Requests}
	app.deployRepos = func(context.Context) ([]string, error) { return []string{"acme/app", "acme/web"}, nil }
	testDue(t, app)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { app.KeepDeployFacts(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for {
		if app.per.deployPacer.peek() != nil {
			break
		}
		runtime.Gosched()
	}
	reads := func(repo string) int { files.mu.Lock(); defer files.mu.Unlock(); return files.n[repo] }
	if reads("acme/app")+reads("acme/web") != 0 {
		t.Fatal("deploy facts were read before the job ran")
	}
	run := func() []string {
		t.Helper()
		rep, err := app.Due.RunDue(context.Background(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rep.Ran {
			if r.Job == deployJobName {
				out = append(out, r.Repo)
			}
		}
		return out
	}
	if got := run(); len(got) != 2 || reads("acme/app") != 1 || reads("acme/web") != 1 {
		t.Fatalf("first run read %v (app %d, web %d), want both once", got, reads("acme/app"), reads("acme/web"))
	}
	if got := run(); len(got) != 0 || reads("acme/app") != 1 {
		t.Fatalf("a run with nothing due read %v", got)
	}
	// A push to the default branch wakes only that repository's pair.
	app.noteDeployEvent("push", "", "acme/web", "main", "refs/heads/main", nil)
	if got := run(); len(got) != 1 || got[0] != "acme/web" || reads("acme/web") != 2 || reads("acme/app") != 1 {
		t.Fatalf("after the event ran %v (app %d, web %d), want acme/web alone", got, reads("acme/app"), reads("acme/web"))
	}
	// An event that isn't a deploy change reads nothing.
	app.noteDeployEvent("pull_request", "opened", "acme/app", "main", "", nil)
	if got := run(); len(got) != 0 {
		t.Fatalf("a pull request event made a read: %v", got)
	}
}

// The job's pace: busy repositories come back after deployEvery plus
// jitter, and one quiet for deployStopAfter waits for an event (zero).
func TestDeployJobRunPace(t *testing.T) {
	t.Parallel()
	files := &deployFiles{head: "aaa1111"}
	host := &deployReads{passed: tickNow, seen: []deploy.Seen{{Commit: "aaa1111", At: tickNow, Done: true, OK: true}}}
	now := tickNow
	app := &Server{Deploys: &deployFacts{}, RepoFiles: files, deployHost: host, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	p := &deployPacer{now: app.Now}
	next, err := app.deployJobRun(context.Background(), p, "acme/app", now)
	if err != nil {
		t.Fatal(err)
	}
	if d := next.Sub(now); d < deployEvery || d >= deployEvery+deployJitter {
		t.Fatalf("next in %v, want %v plus under %v of jitter", d, deployEvery, deployJitter)
	}
	now = now.Add(deployStopAfter)
	if next, err = app.deployJobRun(context.Background(), p, "acme/app", now); err != nil || !next.IsZero() {
		t.Fatalf("after a week quiet next = %v, %v; want zero (wait for an event)", next, err)
	}
}
