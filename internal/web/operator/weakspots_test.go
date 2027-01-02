package operator

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/weakspot/keep"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// weakFake is the saved counts and tasks in memory (fake).
type weakFake struct {
	days    []weakspot.Day
	watches []weakspot.Watch
}

func (f *fake) WeakDays(context.Context, store.WeakWho, time.Time, time.Time, time.Time) ([]weakspot.Day, error) {
	if f.down {
		return nil, errDown
	}
	return f.weak.days, nil
}

func (f *fake) WeakSpots(context.Context, time.Time) ([]weakspot.Watch, error) {
	return f.weak.watches, nil
}

func (f *fake) OpenWeakSpot(_ context.Context, w weakspot.Watch) (bool, error) {
	f.weak.watches = append(f.weak.watches, w)
	return true, nil
}

// weakHost opens issues in memory.
type weakHost struct {
	apperrors.IssueHost
	bodies []string
	fail   bool
}

func (h *weakHost) FindTitledIssue(context.Context, string, string, string) (int, bool, error) {
	return 0, false, nil
}
func (h *weakHost) OpenIssue(_ context.Context, _, _, _, body string, _ []string) (int, error) {
	if h.fail {
		return 0, errors.New("down")
	}
	h.bodies = append(h.bodies, body)
	return 40 + len(h.bodies), nil
}

var (
	idle  = weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}
	hold  = weakspot.Spot{Kind: weakspot.PromiseBroken, What: "unnamed_hold"}
	stale = weakspot.Spot{Kind: weakspot.PromiseBroken, What: "merge_stop_stale"}
)

func weakDay(ws string, s weakspot.Spot, count int) weakspot.Day {
	return weakspot.Day{Workspace: ws, Repo: ws + "/secret-app", Date: weakspot.Today(t0).AddDate(0, 0, -1), Spot: s, Count: count, Chances: 10}
}

// lists is the page's lists as "list: title | line".
func lists(v *WeakView) string {
	var b strings.Builder
	for _, l := range []struct {
		name string
		rows []ui.Row
	}{{"you", v.NeedsYou}, {"fixing", v.Fixing}, {"fixed", v.Fixed}, {"would", v.Would}} {
		for _, r := range l.rows {
			b.WriteString(l.name + ": " + r.Title + " | " + r.Line + " | " + strings.Join(r.Details, " "))
			if r.Action != nil {
				b.WriteString(" [" + r.Action.Label + "]")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func weakDeps(w Weak) func(*Deps) {
	return func(d *Deps) {
		d.Weak = func() Weak { return w }
		d.Tasks = func() *Tasks { return &Tasks{URL: func(int) string { return "https://host/issue" }} }
	}
}

func TestWeakPage(t *testing.T) {
	t.Parallel()
	who := store.WeakWho{Everyone: true}
	f := &fake{weak: weakFake{
		days: []weakspot.Day{weakDay("a", idle, 1), weakDay("b", idle, 1), weakDay("c", idle, 1), weakDay("a", hold, 2)},
		watches: []weakspot.Watch{{Spot: stale, Issue: 9, State: weakspot.Fixed, Down: 80, Ended: t0},
			{Spot: weakspot.Spot{Kind: weakspot.NeedlessHold, What: weakspot.BadMergeStop}, Issue: 8, State: weakspot.Person, Proposal: true}},
	}}
	page := func(w Weak) string {
		_, _, body := do(t, "GET", siteWith(t, f, true, "op", weakDeps(w)).URL+weakPath, nil)
		return body
	}
	off := page(Weak{Who: who})
	for _, want := range []string{"would: Ready tasks wait while no agent starts | 3 times in 3 workspaces", "you: No agent starts and nothing says why | 2 times in 1 workspace",
		"you: Merging stops after a bad merge", "fixed: Merging stays stopped after main is fixed | It happens 80% less often.", "Counted since 23 December"} {
		if !strings.Contains(off, want) {
			t.Errorf("no %q in:\n%s", want, off)
		}
	}
	if strings.Contains(off, "Make it a Mergepace task") || strings.Contains(off, "secret") {
		t.Errorf("a button with nowhere to go, or a name:\n%s", off)
	}
	on := page(Weak{Who: who, Tasks: true, To: &keep.Tasks{Repo: "o/server", Host: &weakHost{}}})
	if !strings.Contains(on, "fixing: Ready tasks wait") || strings.Contains(on, "would:") || !strings.Contains(on, "nothing says why | 2 times in 1 workspace") || !strings.Contains(on, "[Make it a Mergepace task]") {
		t.Errorf("with tasks on:\n%s", on)
	}
	if got := page(Weak{}); !strings.Contains(got, "weak_spots.own") {
		t.Errorf("with nothing set:\n%s", got)
	}
	f.down = true
	if got := page(Weak{Who: who}); !strings.Contains(got, "Unread") {
		t.Errorf("when it can't be read:\n%s", got)
	}
	f.down, f.weak = false, weakFake{}
	if got := page(Weak{Who: who}); !strings.Contains(got, "Nothing is counted yet") {
		t.Errorf("with nothing counted:\n%s", got)
	}
}

func TestWeakTask(t *testing.T) {
	t.Parallel()
	who := store.WeakWho{Everyone: true}
	form := func(s weakspot.Spot) url.Values {
		return url.Values{"kind": {string(s.Kind)}, "what": {s.What}}
	}
	h := &weakHost{}
	f := &fake{weak: weakFake{days: []weakspot.Day{weakDay("a", hold, 2)}}}
	var approved []string
	to := &keep.Tasks{Repo: "o/server", Host: h, Label: "agent-ready", Approve: func(_ context.Context, _ string, _ int, body string) error {
		approved = append(approved, body)
		return nil
	}}
	s := siteWith(t, f, true, "op", weakDeps(Weak{Who: who, To: to}))
	if code, at, _ := do(t, "POST", s.URL+weakPath+"/task", form(hold)); code != http.StatusSeeOther || at != weakPath+"?done=task" {
		t.Fatalf("%d to %q", code, at)
	}
	if len(h.bodies) != 1 || strings.Contains(h.bodies[0], "secret") || !strings.Contains(h.bodies[0], "one or two workspaces") || !slices.Equal(approved, h.bodies) {
		t.Errorf("issue %q, approved %q", h.bodies, approved)
	}
	if acts := f.logged(); len(acts) != 1 || acts[0].By != "op" || acts[0].Why != "#41" {
		t.Errorf("log: %+v", acts)
	}
	if code, _, body := do(t, "POST", s.URL+weakPath+"/task", form(hold)); code != http.StatusOK || !strings.Contains(body, msgWeakAlready) || len(h.bodies) != 1 {
		t.Errorf("a second press: %d, %d issues\n%s", code, len(h.bodies), body)
	}
	if code, _, _ := do(t, "POST", s.URL+weakPath+"/task", form(weakspot.Spot{Kind: weakspot.PromiseBroken, What: "octo/app"})); code != http.StatusConflict || len(h.bodies) != 1 {
		t.Errorf("a made-up one: %d, %d issues", code, len(h.bodies))
	}
	f.weak.watches, h.fail = nil, true
	if code, _, body := do(t, "POST", s.URL+weakPath+"/task", form(hold)); code != http.StatusServiceUnavailable || !strings.Contains(body, msgWeakFail) || len(f.weak.watches) != 0 {
		t.Errorf("when the host is down: %d\n%s", code, body)
	}
}

func TestWeakIsTheOperatorsOnly(t *testing.T) {
	t.Parallel()
	s := siteWith(t, &fake{}, false, "someone", weakDeps(Weak{Who: store.WeakWho{Everyone: true}, To: &keep.Tasks{}}))
	for _, m := range []string{"GET", "POST"} {
		path := weakPath
		if m == "POST" {
			path += "/task"
		}
		if code, _, _ := do(t, m, s.URL+path, url.Values{}); code != http.StatusNotFound {
			t.Errorf("%s: %d, want not found", m, code)
		}
	}
	out := siteWith(t, &fake{weak: weakFake{days: []weakspot.Day{weakDay("a", hold, 2)}}}, true, "", weakDeps(Weak{Who: store.WeakWho{Everyone: true}, To: &keep.Tasks{Host: &weakHost{}}}))
	if code, _, _ := do(t, "POST", out.URL+weakPath+"/task", url.Values{}); code != http.StatusForbidden {
		t.Errorf("signed out: %d", code)
	}
}

func TestWeakWouldSaysWhichDays(t *testing.T) {
	t.Parallel()
	old := weakDay("a", hold, 4)
	old.Own = true
	old.Date = weakspot.Today(t0).AddDate(0, 0, -15)
	now := weakDay("a", idle, 2)
	now.Own = true
	f := &fake{weak: weakFake{days: []weakspot.Day{old, now}}}
	_, _, body := do(t, "GET", siteWith(t, f, true, "op", weakDeps(Weak{Who: store.WeakWho{Everyone: true}})).URL+weakPath, nil)
	if !strings.Contains(body, "2 times in 1 workspace in the last 7 days") {
		t.Errorf("today's problem should say the last 7 days: %s", body)
	}
	if !strings.Contains(body, "4 times in 1 workspace in the 7 days to 15 December") || strings.Contains(body, "4 times in 1 workspace in the last 7 days") {
		t.Errorf("the old one should name its days: %s", body)
	}
}
