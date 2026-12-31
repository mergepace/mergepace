package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// triageFacts is base() with triage on, a triage-only launcher and the
// outside issues asked; nothing triaged yet.
func triageFacts(asked ...int) Facts {
	f := base()
	f.Launchers[RoleTriage] = 1
	f.TriageLevel = "on"
	f.TriageAsked = asked
	return f
}

// triageStarts is d's triage starts, each checked to be of the triage role.
func triageStarts(t *testing.T, d Decision) []StartRequest {
	t.Helper()
	var out []StartRequest
	for _, s := range d.Starts {
		if s.Rule == RuleTriage {
			if s.Role != RoleTriage {
				t.Fatalf("a triage start of role %s", s.Role)
			}
			out = append(out, s)
		}
	}
	return out
}

// With triage on, the oldest outside issue gets one start that names it,
// at the light tier (any triage launcher serves it); an issue already
// triaged is skipped for the next.
func TestTriageStartsForTheIssue(t *testing.T) {
	t.Parallel()
	f := triageFacts(12, 15)
	got := triageStarts(t, Decide(f))
	if len(got) != 1 || got[0].Task != "#12" || got[0].Tier != TierLight || !strings.Contains(got[0].Reason, "someone without write access opened #12 in acme/app") {
		t.Fatalf("starts %+v, want one for #12", got)
	}
	f.Starts = []Start{{ID: "s-1", Role: RoleTriage, Rule: RuleTriage, Task: "#12", At: ago(time.Hour), CalledIn: true, Ended: true, EndedAt: ago(30 * time.Minute)}}
	if got := triageStarts(t, Decide(f)); len(got) != 1 || got[0].Task != "#15" {
		t.Fatalf("#12 triaged: %+v, want one for #15", got)
	}
	f.TriageAsked = []int{12}
	if got := triageStarts(t, Decide(f)); len(got) != 0 {
		t.Fatalf("every issue triaged: %+v", got)
	}
	if got := triageStarts(t, Decide(triageFacts())); len(got) != 0 {
		t.Fatalf("no outside issue: %+v", got)
	}
}

// Off, or a value Mergepace can't read, starts none; facts that couldn't
// be read start none (fail closed).
func TestTriageOffOrUnread(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"off", "", "yes"} {
		f := triageFacts(12)
		f.TriageLevel = level
		if got := triageStarts(t, Decide(f)); len(got) != 0 {
			t.Errorf("triage %q: %+v", level, got)
		}
	}
	f := triageFacts(12)
	f.TriageUnread = true
	d := Decide(f)
	if got := triageStarts(t, d); len(got) != 0 || !heldHas(d, "Couldn't read which outside issues wait for triage") {
		t.Fatalf("unread: %+v, held %+v", got, d.Held)
	}
}

// At most triage_daily starts a day, counted from the saved starts of the
// last day (older ones don't count); over it the hold says so and names
// the issue that waits. A value outside its limits counts as the default.
func TestTriageDailyCap(t *testing.T) {
	t.Parallel()
	f := triageFacts(20)
	f.TriageDaily = 2
	ended := func(id, task string, at time.Time) Start {
		return Start{ID: id, Role: RoleTriage, Rule: RuleTriage, Task: task, At: at, CalledIn: true, Ended: true, EndedAt: at.Add(time.Minute)}
	}
	f.Starts = []Start{ended("s-1", "#10", ago(3*time.Hour)), ended("s-2", "#11", ago(2*time.Hour))}
	d := Decide(f)
	if got := triageStarts(t, d); len(got) != 0 || !heldHas(d, "The most triage starts a day (2) were made in the last day: #20 waits") {
		t.Fatalf("at the cap: %+v, held %+v", got, d.Held)
	}
	for _, h := range d.Held {
		if strings.Contains(h.Why, "The most triage starts a day") && (h.Reason != HeldDailyLimit || h.Task != "#20") {
			t.Fatalf("the cap's hold %+v", h)
		}
	}
	f.Starts[0].At = ago(BudgetWindow + time.Minute) // more than a day ago
	if got := triageStarts(t, Decide(f)); len(got) != 1 || got[0].Task != "#20" {
		t.Fatalf("one start a day ago no longer counts: %+v", got)
	}
	// 0 or more than 50 counts as the default, 4.
	for _, daily := range []int{0, 51} {
		g := triageFacts(20)
		g.TriageDaily = daily
		for i, h := range []time.Duration{4, 3, 2, 1} {
			g.Starts = append(g.Starts, ended("s-"+string(rune('a'+i)), "#"+string(rune('1'+i)), ago(h*time.Hour)))
		}
		if got := triageStarts(t, Decide(g)); len(got) != 0 {
			t.Errorf("triage_daily %d, 4 starts today: %+v", daily, got)
		}
	}
}

// The day's start budget holds triage too.
func TestTriageInsideTheBudget(t *testing.T) {
	t.Parallel()
	f := triageFacts(12)
	f.StartsToday = f.Budget
	d := Decide(f)
	if got := triageStarts(t, d); len(got) != 0 || !heldHas(d, "agent starts of the last 24 hours are used") {
		t.Fatalf("budget used up: %+v, held %+v", got, d.Held)
	}
}

// One at a time: a triage start still pending or working holds the next
// outside issue.
func TestTriageOneAtATime(t *testing.T) {
	t.Parallel()
	f := triageFacts(12, 13)
	f.Starts = []Start{{ID: "s-1", Role: RoleTriage, Rule: RuleTriage, Task: "#12", At: ago(10 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
	d := Decide(f)
	if got := triageStarts(t, d); len(got) != 0 || !heldHas(d, "A triage agent is already working") {
		t.Fatalf("one working: %+v, held %+v", got, d.Held)
	}
}

// With no launcher that starts triage alone, the hold names the one next
// action, as the no_launcher code a start_blocked item is made from.
func TestTriageNoLauncher(t *testing.T) {
	t.Parallel()
	f := triageFacts(12)
	delete(f.Launchers, RoleTriage)
	d := Decide(f)
	if got := triageStarts(t, d); len(got) != 0 {
		t.Fatalf("no launcher: %+v", got)
	}
	found := false
	for _, h := range d.Held {
		if h.Why == NoTriageWhy && h.Code == HoldNoLauncher && h.Role == RoleTriage {
			found = true
		}
	}
	if !found || !strings.Contains(NoTriageWhy, "add a connection with only the triage role on Agents › Connections") {
		t.Fatalf("held %+v", d.Held)
	}
}

// Never while starting agents is paused, in Watch only, or while main is
// broken.
func TestTriagePausedWatchOnlyMainRed(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*Facts){
		"paused":     func(f *Facts) { f.Paused = true },
		"watch only": func(f *Facts) { f.Paused, f.WatchOnly = true, true },
		"main red":   func(f *Facts) { f.MainRed = true },
	} {
		f := triageFacts(12)
		set(&f)
		if got := triageStarts(t, Decide(f)); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Triage starts go only to a launcher whose roles are triage alone: one
// that also builds is neither used nor listed as down for it, so the run
// holds with the one next action; a triage-only launcher gets the start,
// which names the issue.
func TestRunTriageOnlyLauncher(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	l := h.addLauncher("l-team00000001", "acme/app", launcher.RoleBuilder)
	l.Roles = []launcher.Role{launcher.RoleBuilder, launcher.RoleTriage}
	h.facts = RepoFacts{TriageLevel: "on", TriageAsked: []int{12}, LastMerge: h.clock.Now().Add(-time.Minute)}
	h.run()
	for _, s := range h.store.made(0) {
		if s.Role == launcher.RoleTriage {
			t.Fatalf("a launcher that also builds got a triage start: %+v", s)
		}
	}
	held := h.runner.Held("acme/app")
	found := false
	for _, x := range held {
		found = found || x.Why == NoTriageWhy
	}
	if !found {
		t.Fatalf("held %+v, want %q", held, NoTriageWhy)
	}

	h.addLauncher("l-triage000001", "acme/app", launcher.RoleTriage)
	h.run()
	var tri []launcher.Start
	for _, s := range h.store.made(0) {
		if s.Role == launcher.RoleTriage {
			tri = append(tri, s)
		}
	}
	if len(tri) != 1 || tri[0].LauncherID != "l-triage000001" || tri[0].Task != "#12" || tri[0].Rule != string(RuleTriage) {
		t.Fatalf("triage starts %+v, want one through the triage-only launcher for #12", tri)
	}
	h.checkLogs()
}

// The daily cap is counted from the saved starts: a fresh runner (a
// restart) over the same store starts none more once the day's are made.
func TestRunTriageCapSurvivesRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-triage000001", "acme/app", launcher.RoleTriage)
	h.facts = RepoFacts{TriageLevel: "on", TriageDaily: 1, TriageAsked: []int{12, 13}, LastMerge: h.clock.Now().Add(-time.Minute)}
	h.store.mu.Lock()
	at := h.clock.Now().Add(-2 * time.Hour)
	h.store.starts = append(h.store.starts, launcher.Start{ID: "s-00000000t1", Repo: "acme/app", LauncherID: "l-triage000001",
		Role: launcher.RoleTriage, Rule: string(RuleTriage), Task: "#12", At: at, CalledIn: at.Add(time.Minute), Ended: at.Add(10 * time.Minute), Result: launcher.ResultSent})
	h.store.mu.Unlock()
	h.run()
	for _, s := range h.store.made(1) {
		if s.Role == launcher.RoleTriage {
			t.Fatalf("a triage start over the day's cap: %+v", s)
		}
	}
	found := false
	for _, x := range h.runner.Held("acme/app") {
		found = found || strings.Contains(x.Why, "The most triage starts a day (1) were made in the last day: #13 waits")
	}
	if !found {
		t.Fatalf("held %+v", h.runner.Held("acme/app"))
	}
}
