package web

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// memUnknown is an UnknownSinceStore in memory, as store.DB keeps it: the
// same head keeps its time, a new one starts again, the rest are dropped.
// Shared by two servers, it stands in for the database across a restart.
type memUnknown struct {
	mu   sync.Mutex
	rows map[int]store.UnknownPR
	at   map[int]time.Time
	fail bool
}

func (m *memUnknown) NoteUnknown(_ context.Context, _ string, unknown []store.UnknownPR, now time.Time) (map[int]time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, context.DeadlineExceeded
	}
	rows, at := map[int]store.UnknownPR{}, map[int]time.Time{}
	for _, u := range unknown {
		rows[u.PR], at[u.PR] = u, now
		if old, ok := m.rows[u.PR]; ok && old.Head == u.Head {
			at[u.PR] = m.at[u.PR]
		}
	}
	m.rows, m.at = rows, at
	out := map[int]time.Time{}
	for k, v := range at {
		out[k] = v
	}
	return out, nil
}

// unknownHost is a dispatch host whose one agent pull request (#1 at h1)
// can't be decided, with the merge rules asking for a reviewer agent.
func unknownHost(t *testing.T, db UnknownSinceStore, clock *fakeClock) *dispatchHost {
	t.Helper()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.failing["pull"] = true
	})
	h.app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	h.app.Now = clock.Now
	h.app.UnknownSince = db
	return h
}

// #5925: a pull request unknown for more than 10 minutes, with tests
// passed on its newest commit, counts as waiting for one review and the
// reviewers' line says why; under 10 minutes it is only "not known yet". A
// restart keeps the time; a new head starts it again.
func TestAgentPlanCountsUnknownTooLong(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &memUnknown{}
	clock := &fakeClock{t: time.Now().Truncate(time.Second)}
	h := unknownHost(t, db, clock)
	t0 := clock.Now()
	h.app.Events.Add(events.Event{At: t0.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h1"})
	h.app.Events.Add(events.Event{At: t0.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	open, err := h.app.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	young := func(app *Server, when string) {
		t.Helper()
		p, items := app.planWithStuck(ctx, "acme/app", route.Status{}, nil, open, nil)
		if p.Reviewers.Need != 0 || !strings.Contains(p.Reviewers.Text, "not known yet whether #1 wait for a review") || strings.Contains(p.Reviewers.Text, "waits for a review, but") || len(items) != 0 {
			t.Fatalf("%s: need %d, %q, stuck %+v", when, p.Reviewers.Need, p.Reviewers.Text, items)
		}
	}
	counted := func(app *Server, when string, mins string) {
		t.Helper()
		p, items := app.planWithStuck(ctx, "acme/app", route.Status{}, nil, open, nil)
		want := "#1 waits for a review, but Mergepace hasn't been able to check its merge rules for " + mins + " minutes: " + unknownFix
		if p.Reviewers.Need != 1 || !strings.Contains(p.Reviewers.Text, want) || strings.Contains(p.Reviewers.Text, "not known yet") || len(items) != 0 {
			t.Fatalf("%s: need %d, %q, stuck %+v", when, p.Reviewers.Need, p.Reviewers.Text, items)
		}
	}
	young(h.app, "first seen")
	clock.Add(10 * time.Minute)
	young(h.app, "at 10 minutes")
	clock.Add(time.Minute)
	counted(h.app, "after 11 minutes", "11")

	// A restart (or another server copy) reads the saved time: counted at once.
	again := unknownHost(t, db, clock)
	again.app.Events.Add(events.Event{At: t0.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h1"})
	again.app.Events.Add(events.Event{At: t0.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	counted(again.app, "after a restart", "11")

	// A plan made when the open pull requests couldn't be read keeps the time.
	h.app.planWithStuck(ctx, "acme/app", route.Status{}, nil, nil, nil)
	counted(h.app, "after a failed read", "11")

	// A new head starts again, and its tests haven't passed yet.
	h.app.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h2"})
	open[0].Head.SHA = "h2"
	young(h.app, "new head")
	clock.Add(11 * time.Minute)
	h.app.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	counted(h.app, "new head after 11 minutes", "11")

	// The store can't be read: stays "not known yet", never counted on a guess.
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	young(h.app, "store failing")
}

// #5931: once the open list is read without error and is empty, the saved
// since-times go: a pull request closed and reopened at the same head is
// young again, not counted at once with its old time.
func TestAgentPlanUnknownDroppedWhenAllClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &memUnknown{}
	clock := &fakeClock{t: time.Now().Truncate(time.Second)}
	h := unknownHost(t, db, clock)
	t0 := clock.Now()
	h.app.Events.Add(events.Event{At: t0.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h1"})
	h.app.Events.Add(events.Event{At: t0.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	open, err := h.app.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	need := func(open []github.PullRequest) int {
		p, _ := h.app.planWithStuck(ctx, "acme/app", route.Status{}, nil, open, nil)
		return p.Reviewers.Need
	}
	need(open)
	clock.Add(15 * time.Minute)
	if n := need(open); n != 1 {
		t.Fatalf("unknown for 15 minutes: need %d, want 1", n)
	}
	// All closed, the list read without error and empty.
	h.set(func() { h.pulls = nil; h.failing["pull"] = false })
	h.app.Router.Invalidate("acme/app")
	if got, err := h.app.Router.OpenPulls(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("open list: %v, %v", got, err)
	}
	need(nil)
	if len(db.rows) != 0 {
		t.Fatalf("saved rows kept after an empty read: %+v", db.rows)
	}
	// Reopened at the same head: young again.
	if n := need(open); n != 0 {
		t.Fatalf("reopened: need %d, want 0 (young again)", n)
	}
}

// #5925: a plan made while the settings can't be read keeps the saved
// since-times: one failed read never resets the 10 minutes. Once the rules
// are read and ask for no reviewer, nothing waits and the times go.
func TestAgentPlanUnknownKeepsTimeOnSettingsFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{t: time.Now().Truncate(time.Second)}
	h := unknownHost(t, &memUnknown{}, clock)
	t0 := clock.Now()
	h.app.Events.Add(events.Event{At: t0.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h1"})
	h.app.Events.Add(events.Event{At: t0.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	open, err := h.app.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	failing := false
	cfg := h.app.Config
	h.app.Router.ConfigFor = func(string) (config.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return config.Config{}, context.DeadlineExceeded
		}
		return cfg, nil
	}
	setFailing := func(v bool) {
		mu.Lock()
		failing = v
		mu.Unlock()
	}
	plan := func() int {
		p, _ := h.app.planWithStuck(ctx, "acme/app", route.Status{}, nil, open, nil)
		return p.Reviewers.Need
	}
	if n := plan(); n != 0 {
		t.Fatalf("first seen: need %d", n)
	}
	clock.Add(8 * time.Minute)
	setFailing(true)
	if n := plan(); n != 0 {
		t.Fatalf("settings failing: need %d", n)
	}
	setFailing(false)
	clock.Add(3 * time.Minute)
	if n := plan(); n != 1 {
		t.Fatalf("at 11 minutes after a failed settings read: need %d, want 1", n)
	}

	// Rules read that ask for no reviewer: nothing waits, the time goes; a
	// reviewer asked again starts it anew.
	h.app.Config.Merge = mergerule.Policy{}
	plan()
	h.app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	if n := plan(); n != 0 {
		t.Fatalf("after the rules asked for no reviewer: need %d, want 0 (time started again)", n)
	}
}

// #5925: one unknown too long with no passing tests known on its newest
// commit can't be counted: repo_status shows it as stuck, with why and
// what to do, and the plan doesn't count it.
func TestRepoStatusShowsUnknownTooLong(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{t: time.Now().Truncate(time.Second)}
	h := unknownHost(t, &memUnknown{}, clock)
	t0 := clock.Now()
	// Tests passed, then a push nobody tested yet.
	h.app.Events.Add(events.Event{At: t0.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 1})
	h.app.Events.Add(events.Event{At: t0.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 1, Detail: "h1"})
	st, err := h.app.Router.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if v := h.app.statusFor(ctx, "acme/app", st); hasStuckKind(v.Stuck, stuckReviewUnknown) {
		t.Fatalf("stuck before 10 minutes: %+v", v.Stuck)
	}
	clock.Add(40 * time.Minute)
	v := h.app.statusFor(ctx, "acme/app", st)
	var it stuck.Item
	for _, i := range v.Stuck {
		if i.Kind == stuckReviewUnknown {
			it = i
		}
	}
	if it.Ref != "PR #1" || !it.Since.Equal(t0) ||
		it.Why != "Review state unknown for 40 min: Mergepace can't check its merge rules yet, and no test result is known for its newest commit" ||
		it.Fix != "Run its tests if they haven't run on its newest commit, then "+unknownFix+"." {
		t.Fatalf("stuck item %+v in %+v", it, v.Stuck)
	}
	if v.AgentPlan.Reviewers.Need != 0 {
		t.Fatalf("counted without passing tests: need %d", v.AgentPlan.Reviewers.Need)
	}
}

func hasStuckKind(items []stuck.Item, kind string) bool {
	for _, i := range items {
		if i.Kind == kind {
			return true
		}
	}
	return false
}

// The merge check still running is said as such.
func TestUnknownTooLongWords(t *testing.T) {
	t.Parallel()
	if got := unknownCountedLine(7, true, 40); got != "#7 waits for a review, but its merge check has been running for 40 minutes: "+unknownFix {
		t.Fatalf("line %q", got)
	}
	if got := unknownStuckItem(7, true, 40, time.Time{}); got.Why != "Review state unknown for 40 min: its merge check is still running, and no test result is known for its newest commit" {
		t.Fatalf("why %q", got.Why)
	}
}

// Tests count only when the newest result is a pass on the newest push,
// at the current head.
func TestTestsPassedOn(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 5, 19, 0, 0, 0, time.UTC)
	ev := func(min int, kind, detail string) events.Event {
		return events.Event{At: t0.Add(time.Duration(min) * time.Minute), PR: 1, Kind: kind, Detail: detail}
	}
	for _, c := range []struct {
		name string
		evs  []events.Event // newest first
		want bool
	}{
		{"pass after push at head", []events.Event{ev(2, events.CIPassed, ""), ev(1, events.PRPushed, "abc")}, true},
		{"pass, no push kept", []events.Event{ev(2, events.CIPassed, "")}, true},
		{"pass on an older head", []events.Event{ev(2, events.CIPassed, ""), ev(1, events.PRPushed, "old")}, false},
		{"push after the pass", []events.Event{ev(3, events.PRPushed, "abc"), ev(2, events.CIPassed, "")}, false},
		{"failed after the pass", []events.Event{ev(3, events.CIFailed, ""), ev(2, events.CIPassed, "")}, false},
		{"cancelled", []events.Event{ev(3, events.TestsCancelled, "")}, false},
		{"nothing", nil, false},
		{"another pull request's pass", []events.Event{{At: t0, PR: 2, Kind: events.CIPassed}}, false},
	} {
		if got := testsPassedOn(c.evs, 1, "abcdef"); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
