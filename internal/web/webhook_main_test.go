package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// mainHost is a Source for main breaks: the default branch's runs and the
// pull request each commit was merged by.
type mainHost struct {
	mu       sync.Mutex
	runs     []codehost.Run
	runsErr  error
	runReads int
	merged   map[string]int // commit → pull request
	prErr    error
	prReads  int
}

func (h *mainHost) DefaultBranch(_ context.Context, owner, name string) (string, error) {
	return "main", nil
}

func (h *mainHost) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return nil, nil
}

func (h *mainHost) OpenPulls(context.Context, string, string) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *mainHost) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}

func (h *mainHost) PullFiles(context.Context, string, string, int) ([]string, error) { return nil, nil }

func (h *mainHost) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *mainHost) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}

func (h *mainHost) QueuedRuns(context.Context, string, string) (int, error) { return 0, nil }

func (h *mainHost) CIRuns(_ context.Context, _, _, branch string, n int) ([]codehost.Run, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runReads++
	if branch != "main" || n <= 0 {
		return nil, nil
	}
	return append([]codehost.Run(nil), h.runs...), h.runsErr
}

func (h *mainHost) MergedPullForCommit(_ context.Context, _, _, sha string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prReads++
	if h.prErr != nil {
		return 0, h.prErr
	}
	return h.merged[sha], nil
}

func TestNoteMainRun(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 1, 13, 0, 0, 0, time.UTC)
	now := t0
	newRouter := func(h *mainHost) *route.Router {
		store, _ := lease.Open("")
		return &route.Router{Src: h, Leases: store, Config: config.Default(), Now: func() time.Time { return now }}
	}
	var id int64
	run := func(name, concl string) codehost.Run {
		id++
		sha := strconv.FormatInt(id, 10) + "77829e3a0b1c2d3e4f"
		return github.Run{ID: id, Name: name, HeadBranch: "main", HeadSHA: sha, Event: "push", Status: "completed",
			Conclusion: concl, CreatedAt: t0.Add(time.Duration(id) * time.Minute)}.Neutral()
	}
	var rec func() (bool, bool) // what the event log says was recorded last; nil: nothing
	note := func(t *testing.T, r *route.Router, ru codehost.Run) *events.Event {
		t.Helper()
		e, err := r.NoteMainRun(context.Background(), "acme/app", "main", ru, rec)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	want := func(t *testing.T, e *events.Event, kind string, pr int, ru codehost.Run) {
		t.Helper()
		if kind == "" {
			if e != nil {
				t.Fatalf("got %+v, want no event", *e)
			}
			return
		}
		if e == nil || e.Kind != kind || e.PR != pr || e.Detail != ru.SHA[:12] || e.Repo != "acme/app" || !e.At.Equal(now) {
			t.Fatalf("got %+v, want %s with PR %d at %s", e, kind, pr, ru.SHA[:12])
		}
	}

	t.Run("one failure then success", func(t *testing.T) {
		h := &mainHost{merged: map[string]int{}}
		r := newRouter(h)
		bad := run("ci", "failure")
		h.merged[bad.SHA] = 190
		want(t, note(t, r, bad), events.MainRed, 190, bad)
		want(t, note(t, r, run("ci", "timed_out")), "", 0, codehost.Run{}) // already red
		good := run("ci", "success")
		want(t, note(t, r, good), events.MainGreen, 0, good)
		want(t, note(t, r, run("ci", "success")), "", 0, codehost.Run{})
		if h.runReads != 1 || h.prReads != 1 {
			t.Fatalf("reads: runs %d, pull requests %d; want 1 and 1", h.runReads, h.prReads)
		}
	})

	t.Run("re-run of an older run is the first delivery after a restart", func(t *testing.T) {
		old := run("ci", "failure")
		newer := run("ci", "success")
		h := &mainHost{runs: []codehost.Run{newer, old}}
		r := newRouter(h)                                // a restart: nothing in memory
		rec = func() (bool, bool) { return false, true } // main_green was recorded last
		t.Cleanup(func() { rec = nil })
		rerun := old
		rerun.Attempt = 2
		want(t, note(t, r, rerun), "", 0, codehost.Run{}) // says nothing about main now
		rerun.Attempt = 3
		want(t, note(t, r, rerun), "", 0, codehost.Run{}) // nor does the next attempt
		next := run("ci", "failure")
		want(t, note(t, r, next), events.MainRed, 0, next)
	})

	t.Run("re-run of an older run while the newest run is red, after a restart", func(t *testing.T) {
		old := run("ci", "failure")
		newer := run("ci", "failure")
		h := &mainHost{runs: []codehost.Run{newer, old}}
		r := newRouter(h)
		rec = func() (bool, bool) { return true, true } // main_red was recorded last
		t.Cleanup(func() { rec = nil })
		rerun := old
		rerun.Attempt, rerun.Result = 2, codehost.RunPassed
		want(t, note(t, r, rerun), "", 0, codehost.Run{}) // ci is still failing
		want(t, note(t, r, run("lint", "success")), "", 0, codehost.Run{})
	})

	t.Run("restart: a newer run failed while down, an older one is delivered first", func(t *testing.T) {
		old := run("ci", "success")
		newer := run("ci", "failure") // delivery still to come
		h := &mainHost{runs: []codehost.Run{newer, old}}
		r := newRouter(h)
		rec = func() (bool, bool) { return false, true } // main_green was recorded last
		t.Cleanup(func() { rec = nil })
		want(t, note(t, r, old), events.MainRed, 0, newer) // the change shown by the runs read
		want(t, note(t, r, newer), "", 0, codehost.Run{})  // already recorded
	})

	t.Run("two workflows", func(t *testing.T) {
		r := newRouter(&mainHost{})
		a := run("ci", "failure")
		want(t, note(t, r, a), events.MainRed, 0, a)
		want(t, note(t, r, run("lint", "failure")), "", 0, codehost.Run{})
		want(t, note(t, r, run("ci", "success")), "", 0, codehost.Run{}) // lint still fails
		b := run("lint", "success")
		want(t, note(t, r, b), events.MainGreen, 0, b)
	})

	t.Run("runs that aren't a verdict", func(t *testing.T) {
		r := newRouter(&mainHost{})
		a := run("ci", "failure")
		want(t, note(t, r, a), events.MainRed, 0, a)
		for _, c := range []string{"cancelled", "skipped", "neutral", "", "action_required"} {
			want(t, note(t, r, run("ci", c)), "", 0, codehost.Run{})
		}
		b := run("ci", "success")
		want(t, note(t, r, b), events.MainGreen, 0, b)
	})

	t.Run("a late older run", func(t *testing.T) {
		r := newRouter(&mainHost{})
		old := run("ci", "failure")
		good := run("ci", "success")
		want(t, note(t, r, good), "", 0, codehost.Run{})
		want(t, note(t, r, old), "", 0, codehost.Run{})  // older than the success: ignored
		want(t, note(t, r, good), "", 0, codehost.Run{}) // delivered twice
	})

	t.Run("restart while red", func(t *testing.T) {
		before := run("ci", "failure")
		h := &mainHost{runs: []codehost.Run{before, run("docs", "success")}}
		r := newRouter(h) // a new process: nothing in memory
		again := run("ci", "failure")
		h.runs = append(h.runs, again) // the list already has the run being delivered
		want(t, note(t, r, again), "", 0, codehost.Run{})
		good := run("ci", "success")
		want(t, note(t, r, good), events.MainGreen, 0, good)
		if h.runReads != 1 {
			t.Fatalf("runs read %d times, want once", h.runReads)
		}
	})

	t.Run("restart while green", func(t *testing.T) {
		h := &mainHost{runs: []codehost.Run{run("ci", "success")}}
		r := newRouter(h)
		bad := run("ci", "failure")
		later := run("ci", "success") // newer than bad, already in the list
		h.runs = append(h.runs, bad, later)
		// later finished first and may have been delivered before the
		// restart: bad, delivered late, says nothing about main now, and
		// later's delivery (if it comes again) changes nothing.
		want(t, note(t, r, bad), "", 0, codehost.Run{})
		want(t, note(t, r, later), "", 0, codehost.Run{})
	})

	// One push starts every workflow at the same time: after a restart, the
	// other workflows' finished runs of that push stay in the state.
	samePush := func(name, concl string, at time.Time, sha string) codehost.Run {
		id++
		return github.Run{ID: id, Name: name, HeadBranch: "main", HeadSHA: sha, Event: "push", Status: "completed",
			Conclusion: concl, CreatedAt: at, RunAttempt: 1}.Neutral()
	}
	recorded := func(red bool) func() (bool, bool) { return func() (bool, bool) { return red, true } }

	t.Run("restart: another workflow of the same push already failed", func(t *testing.T) {
		at := t0.Add(time.Hour)
		lint := samePush("lint", "failure", at, "aaaa11112222bbbb")
		h := &mainHost{runs: []codehost.Run{lint}}
		r := newRouter(h)
		rec = recorded(true) // lint's main_red was recorded before the restart
		defer func() { rec = nil }()
		tests := samePush("tests", "failure", at, lint.SHA)
		h.runs = append(h.runs, tests)
		want(t, note(t, r, tests), "", 0, codehost.Run{}) // no second main_red
		want(t, note(t, r, samePush("tests", "success", at.Add(time.Minute), "cccc")), "", 0, codehost.Run{})
		good := samePush("lint", "success", at.Add(2*time.Minute), "dddd33334444eeee")
		want(t, note(t, r, good), events.MainGreen, 0, good)
	})

	t.Run("restart: the same push's other workflow failed, this one passes", func(t *testing.T) {
		at := t0.Add(2 * time.Hour)
		lint := samePush("lint", "failure", at, "ffff11112222aaaa")
		h := &mainHost{runs: []codehost.Run{lint}}
		r := newRouter(h)
		rec = recorded(true)
		defer func() { rec = nil }()
		tests := samePush("tests", "success", at, lint.SHA)
		h.runs = append(h.runs, tests)
		want(t, note(t, r, tests), "", 0, codehost.Run{}) // lint still fails: not lost
		good := samePush("lint", "success", at.Add(time.Minute), "1111aaaa2222bbbb")
		want(t, note(t, r, good), events.MainGreen, 0, good)
	})

	t.Run("restart: recorded green, a pending failure of the same push is already listed", func(t *testing.T) {
		at := t0.Add(3 * time.Hour)
		lint := samePush("lint", "failure", at, "2222bbbb3333cccc") // its delivery hasn't come yet
		h := &mainHost{runs: []codehost.Run{lint}}
		r := newRouter(h)
		rec = recorded(false)
		defer func() { rec = nil }()
		tests := samePush("tests", "failure", at, lint.SHA)
		h.runs = append(h.runs, tests)
		want(t, note(t, r, tests), events.MainRed, 0, tests) // red, though lint's run was read first
		want(t, note(t, r, lint), "", 0, codehost.Run{})     // lint's own delivery: already counted
	})

	t.Run("a re-run that passes", func(t *testing.T) {
		r := newRouter(&mainHost{})
		bad := run("ci", "failure")
		bad.Attempt = 1
		want(t, note(t, r, bad), events.MainRed, 0, bad)
		want(t, note(t, r, bad), "", 0, codehost.Run{}) // the same attempt delivered again
		again := bad
		again.Attempt, again.Result = 2, codehost.RunPassed // same ID and creation time
		want(t, note(t, r, again), events.MainGreen, 0, again)
		older := bad // attempt 1 delivered late
		want(t, note(t, r, older), "", 0, codehost.Run{})
	})

	t.Run("reading the runs fails", func(t *testing.T) {
		h := &mainHost{runsErr: errors.New("502")}
		r := newRouter(h)
		if e, err := r.NoteMainRun(context.Background(), "acme/app", "main", run("ci", "failure"), nil); err == nil || e != nil {
			t.Fatalf("got %v, %v; want an error and no event", e, err)
		}
		h.runsErr = nil
		bad := run("ci", "failure")
		want(t, note(t, r, bad), events.MainRed, 0, bad)
	})

	t.Run("the pull request can't be read", func(t *testing.T) {
		h := &mainHost{prErr: &github.Error{Status: http.StatusForbidden}}
		r := newRouter(h)
		bad := run("ci", "failure")
		want(t, note(t, r, bad), events.MainRed, 0, bad) // recorded without it
		good := run("ci", "success")
		want(t, note(t, r, good), events.MainGreen, 0, good)
		h.prErr = nil
		h.merged = map[string]int{}
		bad = run("ci", "failure")
		h.merged[bad.SHA] = 7
		want(t, note(t, r, bad), events.MainRed, 0, bad) // backing off: not read
		if h.prReads != 1 {
			t.Fatalf("pull requests read %d times while backing off, want 1", h.prReads)
		}
		good = run("ci", "success")
		want(t, note(t, r, good), events.MainGreen, 0, good)
		now = now.Add(31 * time.Second)
		bad = run("ci", "failure")
		h.merged[bad.SHA] = 7
		want(t, note(t, r, bad), events.MainRed, 7, bad)
	})
}

// A finished run on the default branch reaches the log through the webhook;
// runs on other branches, or that a pull request started, don't.
func TestWebhookRecordsMainBreaks(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"workflow_runs":[]}`)
		case "/repos/acme/app/commits/c417c0a0000000000000/pulls":
			io.WriteString(w, `[{"number":3,"merged_at":null,"merge_commit_sha":"zzz"},{"number":190,"merged_at":"2026-11-01T13:40:00Z","merge_commit_sha":"c417c0a0000000000000"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	send := func(body string) {
		t.Helper()
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	mainEvents := func() []events.Event {
		var out []events.Event
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.MainRed || e.Kind == events.MainGreen {
				out = append(out, e)
			}
		}
		return out
	}
	waitFor := func(n int) []events.Event {
		t.Helper()
		app.mainFollowing().Wait() // followMain runs in the background, and starts more work
		settleBackground(t, app)
		if got := mainEvents(); len(got) >= n {
			return got
		}
		t.Fatalf("main events: %+v, want %d", mainEvents(), n)
		return nil
	}
	// Failing runs on another branch, or started by a pull request: nothing.
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":1,"name":"ci","head_branch":"feature","event":"push","head_sha":"aaa","conclusion":"failure","created_at":"2026-11-01T13:30:00Z"}}`)
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":2,"name":"ci","head_branch":"main","event":"pull_request","head_sha":"bbb","conclusion":"failure","created_at":"2026-11-01T13:31:00Z","pull_requests":[{"number":9}]}}`)
	send(`{"action":"requested",` + repo + `,"workflow_run":{"id":3,"name":"ci","head_branch":"main","event":"push","head_sha":"ccc","created_at":"2026-11-01T13:32:00Z"}}`)
	// Main turns red, then green.
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":4,"name":"ci","head_branch":"main","event":"push","head_sha":"c417c0a0000000000000","conclusion":"failure","created_at":"2026-11-01T13:41:00Z"}}`)
	got := waitFor(1)
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":5,"name":"ci","head_branch":"main","event":"push","head_sha":"d00d1e5000000000","conclusion":"success","created_at":"2026-11-01T14:02:00Z"}}`)
	got = waitFor(2)
	if len(got) != 2 || got[0].Kind != events.MainGreen || got[1].Kind != events.MainRed { // newest first
		t.Fatalf("main events: %+v", got)
	}
	if got[1].PR != 190 || got[1].Detail != "c417c0a00000" || got[0].Detail != "d00d1e500000" || got[0].PR != 0 {
		t.Fatalf("main events: %+v", got)
	}
	if n := client.Usage(); len(n) != 1 || n[0].Calls["webhook"] == 0 || n[0].Calls["other"] != 0 {
		t.Errorf("GitHub calls by caller: %+v, want them under \"webhook\"", n)
	}
	if s := eventText(got[1]); s != "The tests on main started failing after #190 merged (commit c417c0a00000)" {
		t.Errorf("red text: %q", s)
	}
	if s := eventText(got[0]); s != "Tests pass on main again. Tasks are handed out again." {
		t.Errorf("green text: %q", s)
	}
	if s := eventText(events.Event{Kind: events.MainRed, Detail: "c417c0a00000"}); s != "The tests on main started failing (commit c417c0a00000)" {
		t.Errorf("red text without a pull request: %q", s)
	}
}

func TestLastMainRecorded(t *testing.T) {
	t.Parallel()

	log := &events.Log{}
	if _, known := lastMainRecorded(log, "acme/app"); known {
		t.Fatal("empty log: want not known")
	}
	at := time.Date(2026, 11, 1, 13, 0, 0, 0, time.UTC)
	log.Add(events.Event{At: at, Repo: "acme/app", Kind: events.MainRed})
	log.Add(events.Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: events.CIPassed})
	if red, known := lastMainRecorded(log, "Acme/App"); !red || !known {
		t.Fatalf("got red=%v known=%v, want red", red, known)
	}
	log.Add(events.Event{At: at.Add(2 * time.Minute), Repo: "acme/app", Kind: events.MainGreen})
	if red, known := lastMainRecorded(log, "acme/app"); red || !known {
		t.Fatalf("got red=%v known=%v, want green", red, known)
	}
}
