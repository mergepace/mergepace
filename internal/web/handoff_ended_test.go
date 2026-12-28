package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/usage"
)

// stoppedRuns keeps the interrupted tasks (route.InterruptedStore) beside
// the hand-offs, as the database does.
type stoppedRuns struct {
	*triedHandoffs
	interrupted.Memory
}

// endedRun is a server with one claim on #5, made by a start's run.
type endedRun struct {
	app   *Server
	srv   *httptest.Server
	host  *pullHost
	saved *triedHandoffs
	stops *stoppedRuns
	at    *time.Time
	named string // the branch Mergepace named for the task
	claim lease.Lease
}

// newEndedRun takes #5 for a run Mergepace started, with
// handoff.open_pull_request on.
func newEndedRun(t *testing.T) *endedRun {
	t.Helper()
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	e := &endedRun{host: &pullHost{t: t}, saved: &triedHandoffs{}, at: &at}
	e.srv, e.app = handoffOpenServer(t, e.host, e.saved, true, e.at)
	e.app.Router.OnHandoffsWaiting(e.app.handoffsWaiting)
	settleBackground(t, e.app)
	e.stops = &stoppedRuns{triedHandoffs: e.saved}
	e.app.Router.Handoffs = e.stops
	e.app.Router.Leases.OnEvent = e.app.ClaimEvent
	e.app.Router.Leases.Now = e.app.Now
	code, out := post(t, e.srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-s-00000000a1"}`)
	if code != http.StatusOK || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	e.named, _ = out["branch"].(string)
	id := out["lease"].(map[string]any)["id"].(string)
	l, held, err := e.app.Router.Leases.Lookup(id, e.app.Now())
	if err != nil || !held {
		t.Fatalf("lookup: %v %v", held, err)
	}
	e.claim = l
	settleBackground(t, e.app)
	return e
}

// push puts branches on the host, their head committed age after now.
func (e *endedRun) push(age time.Duration, branches ...string) {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	e.host.branches, e.host.committed = branches, e.app.Now().Add(age)
}

// workerEnds ends the run as /api/v1/work/end does for its start key.
func (e *endedRun) workerEnds() {
	e.app.releaseHeldBy(context.Background(), "acme/app", e.claim.Holder)
}

// checkContinued fails unless branch is saved as #5's unfinished work, no
// pull request was opened and the next builder is told to continue it.
func (e *endedRun) checkContinued(t *testing.T, branch string) {
	t.Helper()
	settleBackground(t, e.app)
	if _, still, _ := e.app.Router.Leases.Lookup(e.claim.ID, e.app.Now()); still {
		t.Fatal("the claim didn't end")
	}
	rows, _ := e.saved.Handoffs(context.Background(), "acme/app", 10)
	if len(rows) != 1 || rows[0].Branch != branch || !rows[0].Unfinished() {
		t.Fatalf("saved %+v, want %s, unfinished", rows, branch)
	}
	*e.at = e.at.Add(10 * time.Minute) // past the hold after a give-back
	code, out := post(t, e.srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-2"}`)
	if code != http.StatusOK || out["status"] != "assigned" || out["continue_branch"] != branch {
		t.Fatalf("next builder: %d %v, want to continue %s", code, out, branch)
	}
	settleBackground(t, e.app)
	if got := e.host.opened(); len(got) != 0 {
		t.Fatalf("opened %+v from unfinished work", got)
	}
}

// However a run ends with its claim still held, the branch it pushed is
// saved for the next builder, and Mergepace opens no pull request from it:
// the work may be half-done (#6510, #1453).
func TestEndedRunBranchIsContinued(t *testing.T) {
	t.Parallel()
	for _, tc := range runEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEndedRun(t)
			e.push(time.Minute, e.named+"-2")
			tc.end(t, e)
			e.checkContinued(t, e.named+"-2")
		})
	}
}

// runEnd is one way a run ends with its claim held, and why Mergepace
// knows it stopped.
type runEnd struct {
	name, why string
	end       func(t *testing.T, e *endedRun)
}

// runEnds are the ways a run ends with its claim still held.
func runEnds() []runEnd {
	return []runEnd{
		{"its worker ends the start", "", func(_ *testing.T, e *endedRun) { e.workerEnds() }},
		{"its final report", interrupted.WhyRunEnded, func(t *testing.T, e *endedRun) {
			e.app.Usage = &fakeUsage{ids: map[string]bool{}}
			rep := usage.Report{Repo: "acme/app", ReportID: "r1", Kind: "final", StartID: "s-00000000a1"}
			if code, out := e.app.takeUsage(context.Background(), rep, usageFrom{login: "octo", start: "s-00000000a1"}, e.app.Now()); code >= 400 {
				t.Fatalf("report: %d %s", code, out)
			}
		}},
		{"its claim runs out", interrupted.WhyQuiet, func(_ *testing.T, e *endedRun) {
			*e.at = e.claim.Expires.Add(time.Second)
			e.app.Router.Leases.Expire(e.app.Now())
		}},
		{"it stops calling in", interrupted.WhyStalled, func(t *testing.T, e *endedRun) {
			if gone, err := e.app.Router.Leases.ReleaseStalled("acme/app", e.app.Now()); err != nil || len(gone) != 1 {
				t.Fatalf("stalled: %v %v", gone, err)
			}
		}},
	}
}

// However a run ends with its claim still held, its task is saved as
// interrupted (#1467): with its start, why it stopped as far as Mergepace
// knows, the files its claim held and its pushed work's head and time, so
// the next run continues it.
func TestEndedRunIsInterrupted(t *testing.T) {
	t.Parallel()
	for _, tc := range runEnds() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEndedRun(t)
			var mu sync.Mutex
			var lost []events.Event
			e.app.Events.OnAdd = func(ev events.Event) {
				mu.Lock()
				defer mu.Unlock()
				if ev.Kind == events.RunInterrupted {
					lost = append(lost, ev)
				}
			}
			e.push(time.Minute, e.named)
			tc.end(t, e)
			settleBackground(t, e.app)
			list := e.stops.List("acme/app", 10)
			if len(list) != 1 {
				t.Fatalf("stops %+v, want one", list)
			}
			s := list[0]
			if s.Task != "#5" || s.Start != "s-00000000a1" || s.Why != tc.why || s.Head != "c2" ||
				!s.SavedAt.Equal(e.claim.Granted.Add(time.Minute).Truncate(time.Second)) || !slices.Equal(s.Paths, e.claim.Paths) || s.InARow != 1 {
				t.Fatalf("stop %+v (claim %+v)", s, e.claim)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(lost) != 1 || lost[0].Task != "#5" || lost[0].Detail != "0" {
				t.Fatalf("events %+v, want one with no minute lost: it was saved after its last call", lost)
			}
		})
	}
}

// The work lost with a run is counted from its last save to its last call
// (#1475): a commit it pushed or a push to its saved branch, whichever is
// later, and all of it when it saved nothing.
func TestWorkLost(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	l := lease.Lease{ID: "l1", Repo: "acme/app", Task: "#5", Granted: at, LastSeen: at.Add(50 * time.Minute)}
	saved := savework.BranchFor(l.Task, l.ID, l.Granted)
	for _, c := range []struct {
		name         string
		commit, push time.Duration
		want         time.Duration
	}{
		{"nothing saved", 0, 0, 50 * time.Minute},
		{"a commit it pushed", 20 * time.Minute, 0, 30 * time.Minute},
		{"its saved branch after that", 20 * time.Minute, 46 * time.Minute, 4 * time.Minute},
		{"saved after its last call", 0, 55 * time.Minute, 0},
	} {
		pushes := &fakeBranchPushes{}
		s := &Server{BranchPushes: pushes, Now: func() time.Time { return at.Add(2 * time.Hour) }, Log: slog.New(slog.DiscardHandler)}
		var w route.RunWork
		if c.commit > 0 {
			w.SavedAt = at.Add(c.commit)
		}
		if c.push > 0 {
			if err := pushes.SaveBranchPush(context.Background(), l.Repo, saved, at.Add(c.push)); err != nil {
				t.Fatal(err)
			}
		}
		if got := s.workLost(context.Background(), l, w); got != c.want {
			t.Errorf("%s: lost %v, want %v", c.name, got, c.want)
		}
	}
}

// No hand-off is saved when the run pushed nothing of its own, or its work
// has a pull request open or merged already; its task is interrupted unless
// its work was handed in.
func TestEndedRunBranchNotSaved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		handedIn bool
		set      func(e *endedRun)
	}{
		{"nothing pushed", false, func(*endedRun) {}},
		{"an older run's branch", false, func(e *endedRun) { e.push(-time.Hour, e.named) }},
		{"its pull request is open", true, func(e *endedRun) {
			e.push(time.Minute, e.named)
			e.host.created = []map[string]string{{"head": e.named}}
		}},
		{"its pull request merged", true, func(e *endedRun) {
			e.push(time.Minute, e.named)
			e.host.merged = map[string]time.Time{e.named: e.app.Now().Add(2 * time.Minute)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEndedRun(t)
			tc.set(e)
			e.workerEnds()
			settleBackground(t, e.app)
			if rows, _ := e.saved.Handoffs(context.Background(), "acme/app", 10); len(rows) != 0 {
				t.Fatalf("saved %+v", rows)
			}
			// Interrupted unless its work was handed in (#1467).
			stops := e.stops.List("acme/app", 10)
			if handedIn := tc.handedIn; handedIn != (len(stops) == 0) {
				t.Fatalf("stops %+v, handed in %v", stops, handedIn)
			}
		})
	}
}

// A claim on the fix for main isn't looked for when its run stops: a
// half-done fix must not get a pull request.
func TestFixMainIsNotUnfinishedWork(t *testing.T) {
	t.Parallel()
	e := newEndedRun(t)
	claims := []lease.Lease{{Task: route.FixMainRef}, {Task: ""}, {Task: "#5"}}
	if got := mayHaveBranch(e.app, claims); len(got) != 1 || got[0].Task != "#5" {
		t.Fatalf("looks for %+v, want only #5", got)
	}
}
