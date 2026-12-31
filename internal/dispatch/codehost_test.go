package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// While Mergepace's own budget at the code host is low, no builder for new
// work starts; a reviewer for a pull request waiting still does (#719).
func TestDecideCodeHostLowHoldsOnlyNewWork(t *testing.T) {
	until := now.Add(20 * time.Minute)
	f := base()
	f.FreeTask = true
	f.PaceTarget = 3
	f.WaitingReview = []PRHead{{PR: 7, Head: "abc"}}
	f.CodeHostLow = until
	d := Decide(f)
	if len(d.Starts) != 1 || d.Starts[0].Rule != RuleReview {
		t.Fatalf("starts %+v, want only the reviewer", d.Starts)
	}
	var h *Hold
	for i := range d.Held {
		if d.Held[i].Code == HoldCodeHostLimit {
			h = &d.Held[i]
		}
	}
	if h == nil || h.Role != RoleBuilder || h.Why != "The code host is limiting Mergepace's requests until 12:20 UTC." || !h.Resets.Equal(until) {
		t.Fatalf("held %+v", d.Held)
	}
	// Once it has passed, new work starts again.
	f.CodeHostLow = now
	if d := Decide(f); len(d.Starts) != 2 {
		t.Fatalf("after the reset: %+v", d.Starts)
	}
}

// A role whose only launchers wait for the code host's reset says so, with
// its own code.
func TestDecideCodeHostHeldLaunchers(t *testing.T) {
	until := now.Add(40 * time.Minute)
	f := base()
	f.FreeTask = true
	f.PaceTarget = 3
	f.Launchers = map[Role]int{RoleReviewer: 1}
	f.CodeHostHeld = map[Role]time.Time{RoleBuilder: until}
	d := Decide(f)
	if len(d.Starts) != 0 || len(d.Held) != 1 || d.Held[0].Code != HoldCodeHostLimit || !d.Held[0].Resets.Equal(until) ||
		!strings.Contains(d.Held[0].Why, "hit or came close to the code host's API limit. Starts resume at 12:40 UTC.") {
		t.Fatalf("decision %+v", d)
	}
}

// Work that needs a tier whose launchers (and the stronger ones) wait for
// the code host's reset says so, with the earliest reset, even while a
// weaker launcher works; a held weaker launcher doesn't count (#573).
func TestDecideCodeHostHeldTier(t *testing.T) {
	f := base()
	f.FreeTask = true
	f.PaceTarget = 3
	f.Launchers = map[Role]int{RoleBuilder: 1, RoleReviewer: 1}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierLight: 1}, RoleReviewer: {TierStandard: 1}}
	f.CodeHostHeldTiers = map[Role]map[Tier]time.Time{RoleBuilder: {
		TierStandard: now.Add(50 * time.Minute),
		TierStrong:   now.Add(20 * time.Minute),
	}}
	d := Decide(f)
	if len(d.Starts) != 0 || len(d.Held) != 1 || d.Held[0].Code != HoldCodeHostLimit || d.Held[0].Role != RoleBuilder ||
		!d.Held[0].Resets.Equal(now.Add(20*time.Minute)) || d.Held[0].Why != "No builder can be started for acme/app: the work needs a standard agent and the builder connections of that tier or stronger wait, because their runs hit or came close to the code host's API limit. Starts resume at 12:20 UTC." {
		t.Fatalf("decision %+v", d)
	}
	// Only a weaker launcher waits: the tier is simply missing.
	f.CodeHostHeldTiers = map[Role]map[Tier]time.Time{RoleBuilder: {TierLight: now.Add(20 * time.Minute)}}
	if d := Decide(f); len(d.Held) != 1 || d.Held[0].Code != HoldNoLauncher {
		t.Fatalf("decision %+v", d)
	}
}

// A reset that isn't today (UTC) says its date too, so a hold of more
// than a day's end isn't read as today's (#573).
func TestDecideCodeHostResetOnAnotherDay(t *testing.T) {
	f := base()
	f.FreeTask = true
	f.PaceTarget = 3
	f.CodeHostLow = time.Date(2026, 11, 2, 0, 30, 0, 0, time.UTC)
	d := Decide(f)
	if len(d.Held) != 1 || d.Held[0].Why != "The code host is limiting Mergepace's requests until 2 Nov 00:30 UTC." {
		t.Fatalf("held %+v", d.Held)
	}
	f.CodeHostLow = time.Time{}
	f.Launchers = map[Role]int{RoleReviewer: 1}
	f.CodeHostHeld = map[Role]time.Time{RoleBuilder: time.Date(2026, 11, 2, 9, 5, 0, 0, time.UTC)}
	d = Decide(f)
	if len(d.Held) != 1 || !strings.Contains(d.Held[0].Why, "Starts resume at 2 Nov 09:05 UTC.") {
		t.Fatalf("held %+v", d.Held)
	}
}

func TestResetAt(t *testing.T) {
	now := time.Date(2026, 11, 10, 23, 50, 0, 0, time.UTC)
	for until, want := range map[time.Time]string{
		time.Date(2026, 11, 10, 23, 59, 0, 0, time.UTC):                  "23:59 UTC",
		time.Date(2026, 11, 11, 0, 10, 0, 0, time.UTC):                   "11 Nov 00:10 UTC",
		time.Date(2027, 11, 10, 1, 0, 0, 0, time.UTC):                    "10 Nov 01:00 UTC",
		time.Date(2026, 11, 11, 1, 0, 0, 0, time.FixedZone("CET", 3600)): "11 Nov 00:00 UTC",
	} {
		if got := resetAt(until, now); got != want {
			t.Errorf("resetAt(%s) = %q, want %q", until, got, want)
		}
	}
	// "Today" is UTC's: 23:30 in UTC-2 is already tomorrow in UTC.
	west := now.In(time.FixedZone("W", -2*3600))
	if got := resetAt(now.Add(5*time.Minute), west); got != "23:55 UTC" {
		t.Errorf("same UTC day from another zone: %q", got)
	}
}

// A run that reported code_host_limit holds its launcher back until the
// reset; another launcher is used meanwhile; a run with every launcher held
// that way says so without reading the repository's facts.
func TestRunCodeHostLimitedLauncherWaits(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-builder0000b", "acme/app", launcher.RoleBuilder)
	h.addStart("s-00000000a1", "l-builder0000a", launcher.RoleBuilder, 3*time.Hour, launcher.ResultSent)
	h.addStart("s-00000000b1", "l-builder0000b", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	reset := h.clock.Now().Add(30 * time.Minute)
	limits := map[string]time.Time{"s-00000000a1": reset}
	h.runner.CodeHostLimits = func(_ context.Context, repo string, since time.Time) (map[string]time.Time, error) {
		if repo != "acme/app" {
			t.Errorf("asked for %s", repo)
		}
		// The same window as the recent starts, from the run's own now.
		if want := h.clock.Now().Add(-BudgetWindow); !since.Equal(want) {
			t.Errorf("asked since %v, want %v", since, want)
		}
		return limits, nil
	}
	h.freeTask()
	h.run()
	if made := h.store.made(2); len(made) != 1 || made[0].LauncherID != "l-builder0000b" {
		t.Fatalf("A (oldest) was used while held: %+v", made)
	}

	// Both held: nothing starts, the hold says why, no facts are read.
	h.clock.Add(time.Minute)
	limits["s-00000000b1"] = reset.Add(10 * time.Minute)
	calls := h.calls.Load()
	h.run()
	if made := h.store.made(2); len(made) != 1 || h.calls.Load() != calls {
		t.Fatalf("started or read facts while every launcher waits: %+v", made)
	}
	// The hold ends at the first launcher's reset (A's).
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldCodeHostLimit || !held[0].Resets.Equal(reset) {
		t.Fatalf("held %+v", held)
	}

	// After A's reset (and a merge, for new work), A starts again.
	h.clock.Add(30 * time.Minute)
	h.freeTask()
	h.run()
	if made := h.store.made(2); len(made) != 2 || made[1].LauncherID != "l-builder0000a" {
		t.Fatalf("after the reset: %+v", made)
	}
}

// Not knowing which runs hit the limit starts nothing (fail closed).
func TestRunCodeHostLimitsUnreadStartsNothing(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	h.runner.CodeHostLimits = func(context.Context, string, time.Time) (map[string]time.Time, error) {
		return nil, errors.New("database down")
	}
	h.freeTask()
	if err := h.runner.Run(context.Background(), "acme/app"); err == nil {
		t.Fatal("no error")
	}
	if len(h.kind.Calls()) != 0 {
		t.Fatal("started anyway")
	}
}

// The runner asks CodeHostLow for the repository and holds new work.
func TestRunCodeHostLowHoldsNewWork(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	until := h.clock.Now().Add(15 * time.Minute)
	h.runner.CodeHostLow = func(repo string) (time.Time, bool) { return until, repo == "acme/app" }
	h.freeTask()
	h.run()
	if len(h.kind.Calls()) != 0 {
		t.Fatal("new work started while the budget is low")
	}
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldCodeHostLimit || !strings.Contains(held[0].Why, "limiting Mergepace's requests") || !held[0].Resets.Equal(until) {
		t.Fatalf("held %+v", held)
	}
	h.clock.Add(16 * time.Minute)
	h.runner.CodeHostLow = func(string) (time.Time, bool) { return time.Time{}, false }
	h.run()
	if len(h.kind.Calls()) != 1 {
		t.Fatal("no start after the reset")
	}
}

// A waiting-worker launcher isn't held by a code_host_limit report: it
// serves every waiting worker of its repository, role and tier, and only
// the worker key whose run hit the limit waits (internal/web) (#573).
func TestCodeHostLimitsSkipWorkerLaunchers(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	p := &pool{slots: []*slot{
		{l: launcher.Launcher{ID: "l-worker", Kind: launcher.KindWorker}},
		{l: launcher.Launcher{ID: "l-hook", Kind: "webhook"}},
	}}
	until := now.Add(time.Hour)
	p.codeHostLimits([]launcher.Start{
		{ID: "s-1", LauncherID: "l-worker"},
		{ID: "s-2", LauncherID: "l-hook"},
	}, map[string]time.Time{"s-1": until, "s-2": until})
	if !p.slots[0].codeHostUntil.IsZero() {
		t.Errorf("the worker launcher is held until %v", p.slots[0].codeHostUntil)
	}
	if !p.slots[1].codeHostUntil.Equal(until) {
		t.Errorf("the webhook launcher is held until %v, want %v", p.slots[1].codeHostUntil, until)
	}
}

// A launcher whose recent start called in as an account near the git host's
// secondary limits on content creation waits until that account's hold
// ends; a start with no account holds nothing, and a worker launcher is
// left to the per-key hold (#573).
func TestRunAccountWritesHoldTheirLaunchers(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-builder0000b", "acme/app", launcher.RoleBuilder)
	h.addStart("s-00000000a1", "l-builder0000a", launcher.RoleBuilder, 3*time.Hour, launcher.ResultSent)
	h.addStart("s-00000000b1", "l-builder0000b", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	h.store.mu.Lock()
	h.store.starts[0].MCPLogin = "Busy-Bot" // A's run called in as a busy account
	h.store.mu.Unlock()                     // B's run called in through the API: no account
	until := h.clock.Now().Add(20 * time.Minute)
	var asked []string
	h.runner.AccountWritesHeld = func(login string) (time.Time, bool) {
		asked = append(asked, login)
		return until, login == "busy-bot" && h.clock.Now().Before(until)
	}
	h.freeTask()
	h.run()
	if made := h.store.made(2); len(made) != 1 || made[0].LauncherID != "l-builder0000b" {
		t.Fatalf("A (oldest) was used while its account is held: %+v", made)
	}
	if len(asked) != 1 || asked[0] != "busy-bot" {
		t.Errorf("asked about %q, want only busy-bot", asked)
	}

	h.clock.Add(30 * time.Minute)
	h.freeTask()
	h.run()
	if made := h.store.made(2); len(made) != 2 || made[1].LauncherID != "l-builder0000a" {
		t.Fatalf("after the hold: %+v", made)
	}
}

func TestAccountLimits(t *testing.T) {
	until := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	got := accountLimits([]launcher.Start{
		{ID: "s-1", MCPLogin: "Bob"},
		{ID: "s-2", MCPLogin: "bob"},
		{ID: "s-3", MCPLogin: "alice"},
		{ID: "s-4"},
	}, func(login string) (time.Time, bool) { return until, login == "bob" })
	if len(got) != 2 || !got["s-1"].Equal(until) || !got["s-2"].Equal(until) {
		t.Fatalf("accountLimits = %v, want s-1 and s-2 until %v", got, until)
	}
	p := &pool{slots: []*slot{{l: launcher.Launcher{ID: "l-worker", Kind: launcher.KindWorker}}}}
	p.codeHostLimits([]launcher.Start{{ID: "s-1", LauncherID: "l-worker", MCPLogin: "bob"}}, got)
	if !p.slots[0].codeHostUntil.IsZero() {
		t.Error("a worker launcher is held for its account")
	}
}

// heldWorkersKind is a waiting-worker kind whose workers can all be held
// for the code host's limits (launcher.HostHeld).
type heldWorkersKind struct {
	*availKind
	until time.Time
	held  map[launcher.Role]bool
}

func (k *heldWorkersKind) HeldUntil(_ string, role launcher.Role, _ string) (time.Time, bool) {
	return k.until, k.held[role]
}

// #1450: when every waiting worker of a role is held for the code host's
// limits, the run's hold names the limit and its reset (with a start_held
// event code_host_limit), instead of saying no worker waits; with another
// launcher working, the role's hold says the same; once a worker waits
// again, or the hold ends, it starts.
func TestRunHeldWaitingWorkersNameTheLimit(t *testing.T) {
	h := newHarness(t)
	seen := &startHeldEvents{}
	h.runner.Events = &events.Log{OnAdd: seen.add}
	reset := h.clock.Now().Add(25 * time.Minute)
	k := &heldWorkersKind{availKind: &availKind{Fake: &launcher.Fake{KindName: "waiting"}}, until: reset,
		held: map[launcher.Role]bool{launcher.RoleBuilder: true}}
	h.runner.Kinds.(*launcher.Registry).Register(k)
	h.addLauncher("l-worker000001", "acme/app", launcher.RoleBuilder).Kind = "waiting"
	h.freeTask()
	h.run()
	if len(k.Calls()) != 0 {
		t.Fatal("started with every worker held")
	}
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldCodeHostLimit || !held[0].Resets.Equal(reset) ||
		!strings.Contains(held[0].Why, "hit or came close to the code host's API limit") {
		t.Fatalf("held %+v, want the code host's limit until %v", held, reset)
	}
	if seen.count() != 1 || seen.got[0].Detail != string(HoldCodeHostLimit) {
		t.Fatalf("start_held events %+v, want one code_host_limit", seen.got)
	}

	// Not held, nobody waiting: no worker, as before.
	k.held = nil
	h.clock.Add(time.Minute)
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 1 || held[0].Code != HoldNoLauncher {
		t.Fatalf("held %+v, want no launcher", held)
	}

	// A reviewer launcher works: the builder's own hold names the limit.
	k.held = map[launcher.Role]bool{launcher.RoleBuilder: true}
	h.addLauncher("l-review000001", "acme/app", launcher.RoleReviewer)
	h.clock.Add(time.Minute)
	h.run()
	var found bool
	for _, x := range h.runner.Held("acme/app") {
		found = found || x.Code == HoldCodeHostLimit && x.Role == RoleBuilder && x.Resets.Equal(reset) &&
			strings.Contains(x.Why, "No builder can be started for acme/app: its connections' runs hit or came close to the code host's API limit. Starts resume at ")
	}
	if !found {
		t.Fatalf("held %+v, want the builder held for the code host's limit", h.runner.Held("acme/app"))
	}

	// A hold already past counts as none; a worker waiting starts.
	k.until = h.clock.Now().Add(-time.Second)
	h.clock.Add(time.Minute)
	h.run()
	for _, x := range h.runner.Held("acme/app") {
		if x.Code == HoldCodeHostLimit {
			t.Fatalf("held for a past reset: %+v", x)
		}
	}
	k.open = true
	h.clock.Add(time.Minute)
	h.run()
	if len(k.Calls()) != 1 {
		t.Fatalf("%d starts with a worker waiting, want 1", len(k.Calls()))
	}
}

// A worker launcher serving two roles is held only when both are.
func TestWorkersHeldNeedsEveryRole(t *testing.T) {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	k := &heldWorkersKind{availKind: &availKind{Fake: &launcher.Fake{KindName: "waiting"}}, until: now.Add(time.Hour),
		held: map[launcher.Role]bool{launcher.RoleBuilder: true}}
	l := launcher.Launcher{ID: "l-w", Kind: "waiting", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	p := &pool{slots: []*slot{{l: l, kind: k}}}
	p.workersHeld(now)
	if p.slots[0].workersHeld || !p.slots[0].codeHostUntil.IsZero() {
		t.Fatalf("held with the reviewers not held: %+v", p.slots[0])
	}
	k.held[launcher.RoleReviewer] = true
	p.workersHeld(now)
	if !p.slots[0].workersHeld || !p.slots[0].codeHostUntil.Equal(k.until) {
		t.Fatalf("not held with both roles held: %+v", p.slots[0])
	}
}
