package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// toolStub is a connected task tool that holds ENG- tasks: what it says of
// each, route.ErrRefMissing for one it doesn't have.
type toolStub struct {
	mu     sync.Mutex
	states map[string]string
	err    error
	reads  int
}

func (*toolStub) Name() string                                        { return "tracker" }
func (*toolStub) Title() string                                       { return "Tracker" }
func (*toolStub) Owns(ref string) bool                                { return strings.HasPrefix(ref, "ENG-") }
func (*toolStub) Tasks(context.Context, string) ([]route.Task, error) { return nil, nil }
func (*toolStub) Done(context.Context, string, string) error          { return nil }
func (*toolStub) Connected(context.Context, string) (bool, error)     { return true, nil }
func (s *toolStub) RefState(_ context.Context, _, ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return "", s.err
	}
	if st, ok := s.states[ref]; ok {
		return st, nil
	}
	return "", route.ErrRefMissing
}

func (s *toolStub) set(ref, state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states, s.err = map[string]string{}, err
	if state != "" {
		s.states[ref] = state
	}
}

// toolSite is approvedSite with #42 fixing ENG-3, a task of a connected tool
// that an agent claimed, in the state given.
func toolSite(t *testing.T, state string, err error) (*Server, *prHost, *toolStub) {
	t.Helper()
	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.body = "Fixes ENG-3"
	h.mu.Unlock()
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "ENG-3"})
	tool := &toolStub{}
	tool.set("ENG-3", state, err)
	app.Router.TaskSources = []route.TaskSource{tool}
	return app, h, tool
}

// Mergepace doesn't merge work on a task that was canceled, closed or
// deleted in its task tool, nor while the tool can't say; a task that is
// open, or finished there, merges as ever.
func TestMergepaceDoesntMergeACanceledTask(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, state string
		err         error
		merged      bool
		words       string
	}{
		{"canceled", route.RefCanceled, nil, false, "ENG-3 was canceled in Tracker. So this pull request isn't merged."},
		{"closed, no reason", route.RefClosedUnsaid, nil, false, "ENG-3 was closed in Tracker."},
		{"deleted", "", nil, false, "ENG-3 isn't in Tracker any more."},
		{"the tool is down", "", errors.New("down"), false, "can't tell whether it was canceled. It isn't merged until Tracker answers."},
		{"open", route.RefOpen, nil, true, ""},
		{"finished", route.RefClosed, nil, true, ""},
		{"another team's", "", route.ErrRefNotHere, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, h, _ := toolSite(t, c.state, c.err)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); (len(got) == 1) != c.merged {
				t.Fatalf("merges %v, want merged %v", got, c.merged)
			}
			if ans, _, _ := app.keptDecision("acme/app", 42); !strings.Contains(ans.mergeHeld, c.words) {
				t.Fatalf("held: %q, want %q", ans.mergeHeld, c.words)
			}
		})
	}
}

// Opened again in its tool, the next check merges it: nothing is marked
// tried while it is held.
func TestACanceledTaskOpenedAgainMerges(t *testing.T) {
	t.Parallel()
	app, h, tool := toolSite(t, route.RefCanceled, nil)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while canceled: %v", got)
	}
	tool.set("ENG-3", route.RefOpen, nil)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("open again: merges %v, want one", got)
	}
}

// A pull request that names two tasks is held by the canceled one, also when
// the other can't be read.
func TestOneCanceledTaskOfTwoHolds(t *testing.T) {
	t.Parallel()
	app, _, tool := toolSite(t, route.RefOpen, nil)
	tool.states["ENG-4"] = route.RefCanceled
	got, held := canceledTask(app, mergeAnswer{Repo: "acme/app", PR: 42, tasks: []string{"claude/x", "ENG-3", "ENG-4"}})
	if !held || got.Ref != "ENG-4" || got.State != route.ToolCanceled {
		t.Fatalf("%+v, %v; want ENG-4 canceled", got, held)
	}
	tool.states["ENG-3"] = "a word nobody knows"
	if got, held = canceledTask(app, mergeAnswer{Repo: "acme/app", PR: 42, tasks: []string{"ENG-3", "ENG-4"}}); !held || got.Ref != "ENG-4" {
		t.Fatalf("%+v, %v; want ENG-4 before the unread ENG-3", got, held)
	}
}

// can_merge says no, and why, to an agent that would merge by itself; the
// one that still holds the task is told to stop. A tool that is down says
// "not yet" and keeps the claim.
func TestCanMergeOnACanceledTask(t *testing.T) {
	t.Parallel()
	srv, app, h := mergeSite(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	h.mu.Lock()
	h.body, h.ref = "Fixes ENG-3", "feat/x"
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`
	h.mu.Unlock()
	tool := &toolStub{}
	app.Router.TaskSources = []route.TaskSource{tool}
	l, err := app.Router.Leases.GrantBy("acme/app", "b1", "shared", "ENG-3", []string{"web/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ask := func() map[string]any {
		t.Helper()
		app.forgetMerge("acme/app")
		code, out := post(t, srv.URL+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":42,"agent":"b1"}`)
		if code != http.StatusOK {
			t.Fatalf("can_merge: %d %v", code, out)
		}
		settleBackground(t, app)
		return out
	}
	tool.set("ENG-3", route.RefOpen, nil)
	if out := ask(); out["allowed"] != true {
		t.Fatalf("open: %v, want allowed", out)
	}
	tool.set("", "", errors.New("down"))
	if out := ask(); out["allowed"] != false || out["stop"] != nil || !strings.Contains(fmt.Sprint(out["why"]), "can't read ENG-3 in Tracker") {
		t.Fatalf("down: %v, want not yet and no stop", out)
	}
	if _, ok := app.Router.Leases.Find("acme/app", "b1", "ENG-3", time.Now()); !ok {
		t.Fatal("a tool that is down ended the claim")
	}
	tool.set("ENG-3", route.RefCanceled, nil)
	out := ask()
	if out["allowed"] != false || out["merge_with"] != nil || out["stop"] != lease.EndTaskClosed || !strings.Contains(fmt.Sprint(out["why"]), "ENG-3 was canceled in Tracker") || !strings.Contains(fmt.Sprint(out["needs"]), "open ENG-3 again in Tracker") {
		t.Fatalf("canceled: %v, want no, why, and stop", out)
	}
	if e, ok, err := app.Router.Leases.Ended(l.ID, time.Now()); err != nil || !ok || e.Reason != lease.EndTaskClosed {
		t.Fatalf("end record %+v, %v, %v", e, ok, err)
	}
}

// renew_claim, through the API and the connector: canceled in its tool, the
// claim ends and the agent is told to stop; while the tool is down it is
// renewed.
func TestRenewOnACanceledTask(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	tool := &toolStub{}
	app.Router.TaskSources = []route.TaskSource{tool}
	l, err := app.Router.Leases.GrantBy("acme/app", "b1", "shared", "ENG-3", []string{"web/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	renew := func() map[string]any {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+l.ID+`"}`)
		if code != http.StatusOK {
			t.Fatalf("renew: %d %v", code, out)
		}
		return out
	}
	tool.set("", "", errors.New("down"))
	if out := renew(); out["renewed"] != true {
		t.Fatalf("down: %v, want renewed", out)
	}
	tool.set("", "", nil) // deleted
	if out := renew(); out["renewed"] != false || out["stop"] != lease.EndTaskClosed {
		t.Fatalf("deleted: %v, want stop", out)
	}
}
