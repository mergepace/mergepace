package web

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// pauseKey pauses an agent that works on the worker key nonce in
// acme/app, as Team does, and resumes it when resume is true.
func pauseKey(t *testing.T, app *Server, name, nonce string, resume bool) {
	t.Helper()
	_, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		if resume {
			st.ResumeAgent(name)
			return
		}
		if _, err := st.PauseAgentWith(name, "octo", app.Now(), nonce, ""); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// #41: a worker whose agent is paused isn't available and gets no start,
// the reason names the pause, and it gets work again once resumed.
func TestPausedWorkerGetsNoStart(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 5 * time.Second
	tok, c := worker(t, app, "builder")
	kind := workerKind{app}
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", tok)
	waitUntil(t, "the worker to be available", func() bool { return kind.Available("acme/app", "builder", "standard") })

	pauseKey(t, app, "octo/builder", c.Nonce, false)
	if kind.Available("acme/app", "builder", "standard") {
		t.Fatal("a worker whose agent is paused is available")
	}
	req := record(t, db, "s-00004101", "builder", time.Now())
	out, _ := kind.Start(context.Background(), launcher.Launcher{ID: "w-1", Tier: "standard"}, "", req)
	if out.Result != launcher.ResultFailed || !strings.Contains(out.Detail, "paused on Agents") {
		t.Fatalf("start for a paused worker: %+v, want failed naming the pause", out)
	}

	pauseKey(t, app, "octo/builder", "", true)
	if !kind.Available("acme/app", "builder", "standard") {
		t.Fatal("not available again after the resume")
	}
}

// #41: the same on another server copy, whose waiting worker is only known
// through the database.
func TestPausedWorkerOnOtherCopyGetsNoStart(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, _, _ := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	tok, c := worker(t, a, "builder")
	b.Issued.Add(c, b.Now())
	kindB := workerKind{b}
	waitFor(urlA+"/api/v1/work/wait?tiers=standard", tok)
	waiting(a, 1)
	waitUntil(t, "a worker to be waiting", func() bool { return kindB.Available("acme/app", "builder", "standard") })

	// The pause is saved in the database every copy reads.
	pauseKey(t, b, "octo/builder", c.Nonce, false)
	if kindB.Available("acme/app", "builder", "standard") {
		t.Fatal("a worker waiting on another copy is available while its agent is paused")
	}
	pauseKey(t, b, "octo/builder", "", true)
	waitUntil(t, "the worker to be available again", func() bool { return kindB.Available("acme/app", "builder", "standard") })
}

// #41: while the pauses can't be read (settings not loaded), no worker is
// available, a start fails saying so, and none is offered: fail closed.
func TestPausedWorkerUnreadableFailsClosed(t *testing.T) {
	t.Parallel()

	app, _, fake := launcherServer(t)
	db := &stateLaunchers{fakeLaunchers: fake}
	app.Launch.Store = db
	var loading atomic.Bool
	app.SettingsReady = func() bool { return !loading.Load() } // set before the server starts
	srv := serveApp(t, app)
	app.WaitLength = 5 * time.Second
	tok, _ := worker(t, app, "builder")
	kind := workerKind{app}
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", tok)
	waitUntil(t, "the worker to be available", func() bool { return kind.Available("acme/app", "builder", "standard") })

	loading.Store(true)
	if kind.Available("acme/app", "builder", "standard") {
		t.Fatal("a worker is available while the pauses can't be read")
	}
	req := record(t, db, "s-00004102", "builder", time.Now())
	out, _ := kind.Start(context.Background(), launcher.Launcher{ID: "w-1", Tier: "standard"}, "", req)
	if out.Result != launcher.ResultFailed || out.Detail != pauseUnreadDetail {
		t.Fatalf("start while pauses are unreadable: %+v, want failed with %q", out, pauseUnreadDetail)
	}
	if app.offerStart(context.Background(), db, launcher.Start{ID: "s-00004102", Repo: "acme/app", Role: launcher.RoleBuilder}) {
		t.Fatal("a start was offered while the pauses can't be read")
	}
}
