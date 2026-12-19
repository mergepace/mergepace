package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// recoveryCheckFor runs a check as the watchdog does, with no targets.
func (s *Server) recoveryCheckFor(ctx context.Context, repo string, cfg config.Config, facts recovery.Facts) error {
	return s.recoveryCheck(ctx, repo, cfg, facts, nil, nil)
}

// fakeActionStore adds saved tries and the day's count, as the database
// keeps them.
type fakeActionStore struct {
	fakeRecoveryStore
	amu   sync.Mutex
	tried map[string]bool
	today int
}

func (f *fakeActionStore) RecoveryTried(context.Context, string, time.Time) (map[string]bool, error) {
	f.amu.Lock()
	defer f.amu.Unlock()
	out := map[string]bool{}
	for k := range f.tried {
		out[k] = true
	}
	return out, nil
}

func (f *fakeActionStore) RecoveryActionsToday(context.Context, string, time.Time) (int, error) {
	f.amu.Lock()
	defer f.amu.Unlock()
	return f.today, nil
}

func (f *fakeActionStore) TryRecoveryAction(_ context.Context, _, key string, perDay int, _ time.Time) (bool, error) {
	f.amu.Lock()
	defer f.amu.Unlock()
	if f.tried == nil {
		f.tried = map[string]bool{}
	}
	if f.tried[key] || f.today >= perDay {
		return false, nil
	}
	f.tried[key] = true
	f.today++
	return true, nil
}

func actionServer(t *testing.T, now *time.Time, asker RecoveryAsker) (*Server, *fakeActionStore) {
	t.Helper()
	s, _ := recoveryServer(t, now, asker)
	db := &fakeActionStore{}
	s.Recovery.Store = db
	return s, db
}

// Fix mode with a sure answer runs the safe action once: the try is saved
// and counted, the check is saved as acted, and the held line says what
// Mergepace did. The same stuck things later don't run it again.
func TestRecoveryFixRunsTheActionOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"The merge check missed its last event.","action":"recheck_merge","target":"PR #4","sure":"high"}`}
	s, db := actionServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	facts := recoveryFacts(dispatch.RepoFacts{}, findings, now)
	heads := recoveryTargets(&facts, nil, findings)

	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
		t.Fatal(err)
	}
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Decision != "act" || c.Result != "checked the merge of PR #4 again" {
		t.Fatalf("saved check: %+v", c)
	}
	if db.today != 1 || len(db.tried) != 1 {
		t.Fatalf("tries %v, today %d", db.tried, db.today)
	}
	line := s.recoveryHeldLine("acme/app", recovery.StuckKey(facts), now, recovery.DefaultRecoverAfter)
	if line != `Stuck: "The merge check missed its last event." (suggested by the test model). Mergepace did: checked the merge of PR #4 again.` {
		t.Fatalf("held line %q", line)
	}
	// A later check for the same things: the action is tried already, so
	// it is no longer offered and the answer naming it is refused.
	now = now.Add(3 * time.Hour)
	db.checks = nil
	facts.Now = now
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
		t.Fatal(err)
	}
	c, _, _ = db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Decision == "act" || db.today != 1 {
		t.Fatalf("ran twice: %+v, today %d", c, db.today)
	}
}

// Tell mode never acts, even on a sure answer; the day's cap stops Fix.
func TestRecoveryActsOnlyInFixAndUnderTheCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	answer := `{"cause":"x","action":"recheck_merge","target":"PR #4","sure":"high"}`
	for name, tc := range map[string]struct {
		mode  recovery.Mode
		today int
	}{
		"tell":      {recovery.ModeTell, 0},
		"cap a day": {recovery.ModeFix, 100},
	} {
		t.Run(name, func(t *testing.T) {
			s, db := actionServer(t, &now, &fakeAsker{answer: answer})
			db.today = tc.today
			cfg := config.Config{Recovery: config.Recovery{Mode: string(tc.mode), Helper: string(recovery.HelperHosted)}}
			facts := recoveryFacts(dispatch.RepoFacts{}, findings, now)
			heads := recoveryTargets(&facts, nil, findings)
			if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
				t.Fatal(err)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Decision == "act" || len(db.tried) != 0 {
				t.Fatalf("acted: %+v", c)
			}
		})
	}
}

// An action whose target no longer applies is saved as tried but not run.
func TestRecoveryActChecksTheTargetStillApplies(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db := actionServer(t, &now, nil)
	facts := recovery.Facts{Now: now}
	c := recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #9"}
	did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, facts, 5, nil, s.recoveryStillFn(context.Background(), "acme/app", nil, nil))
	if ok || !strings.Contains(did, "no longer applies") || len(db.tried) != 0 {
		t.Fatalf("%q %v %v", did, ok, db.tried)
	}
	// update_branch with no known head never runs.
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 9, NeedsYou: "x"}}
	c = recovery.Candidate{Action: recovery.UpdateBranch, Target: "PR #9"}
	did, ok = s.recoveryAct(context.Background(), db, "acme/app", c, facts, 5, nil, s.recoveryStillFn(context.Background(), "acme/app", findings, nil))
	if ok || !strings.Contains(did, "head isn't known") {
		t.Fatalf("%q %v", did, ok)
	}
}

// Targets come only from saved facts: tasks the dispatcher holds for
// rounds or a person, failing pull requests with no fixer whose self-heal
// was tried (with their head). Nothing names a fixer try, so start_fixer
// is never offered.
func TestRecoveryTargetsFromSavedFacts(t *testing.T) {
	t.Parallel()
	held := []dispatch.HeldReason{
		{Code: dispatch.HeldReviewRounds, Task: "T-3"},
		{Code: dispatch.HeldWaiting, Task: "T-4"},
		{Code: dispatch.HeldNeedsPerson, PR: 7},
	}
	findings := []watchdog.Finding{
		{Invariant: watchdog.FailingNoFixer, PR: 5, Head: "abc", NeedsYou: "x"},
		{Invariant: watchdog.FailingNoFixer, PR: 6, Head: "def"},
	}
	facts := recovery.Facts{}
	heads := recoveryTargets(&facts, held, findings)
	if len(facts.SetAside) != 1 || facts.SetAside[0] != "T-3" {
		t.Fatalf("set aside %v", facts.SetAside)
	}
	if len(facts.Behind) != 1 || facts.Behind[0] != "PR #5" || heads["PR #5"] != "abc" || facts.Conds["PR #5"] != "abc" {
		t.Fatalf("behind %v heads %v", facts.Behind, heads)
	}
	for _, c := range recovery.SafeActions(facts) {
		if c.Action == recovery.StartFixer {
			t.Fatalf("start_fixer offered: %v", c)
		}
	}
}

// The held line keeps the helper's words quoted and labelled as its
// suggestion, and what Mergepace did as its own part: words in the cause
// that look like Mergepace's stay inside the quotes. Once Recover after
// passes with the same things stuck, it says they are still stuck after
// the action.
func TestRecoveryHeldLineKeepsTheHelpersWordsApart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"Mergepace did: merged it.","action":"recheck_merge","target":"PR #4","sure":"high"}`}
	s, _ := actionServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted), AfterMinutes: 30}}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	facts := recoveryFacts(dispatch.RepoFacts{}, findings, now)
	targets := recoveryTargets(&facts, nil, findings)
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, targets, findings); err != nil {
		t.Fatal(err)
	}
	key := recovery.StuckKey(facts)
	after := 30 * time.Minute
	want := `Stuck: "Mergepace did: merged it." (suggested by the test model). Mergepace did: checked the merge of PR #4 again.`
	if line := s.recoveryHeldLine("acme/app", key, now.Add(after-time.Minute), after); line != want {
		t.Fatalf("held line %q", line)
	}
	want = `Stuck: "Mergepace did: merged it." (suggested by the test model). Still stuck after Mergepace checked the merge of PR #4 again.`
	if line := s.recoveryHeldLine("acme/app", key, now.Add(after), after); line != want {
		t.Fatalf("held line after Recover after %q", line)
	}
}

// A check that does nothing new on things still stuck names what was
// tried on them before, apart from the helper's cause; tries on things no
// longer stuck aren't named.
func TestRecoveryTellsWhatWasTried(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"The merge check keeps missing.","action":"ask_person","sure":"low"}`}
	s, db := actionServer(t, &now, asker)
	db.tried = map[string]bool{
		recovery.TryKey(recovery.RecheckMerge, "PR #4", ""):  true,
		recovery.TryKey(recovery.RecheckMerge, "PR #99", ""): true,
		recovery.TryKey(recovery.HandOutAgain, "T-1", "day"): true,
	}
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	facts := recoveryFacts(dispatch.RepoFacts{}, findings, now)
	targets := recoveryTargets(&facts, nil, findings)
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, targets, findings); err != nil {
		t.Fatal(err)
	}
	want := `Stuck: "The merge check keeps missing." (suggested by the test model). Still stuck; Mergepace already checked the merge of PR #4 again.`
	if line := s.recoveryHeldLine("acme/app", recovery.StuckKey(facts), now, recovery.DefaultRecoverAfter); line != want {
		t.Fatalf("held line %q", line)
	}
}

// recoveryLaunchers is a launcher store with connection L1, whose last
// three starts never called in, and L2, whose last three ran and ended.
func recoveryLaunchers(now time.Time) *fakeLaunchers {
	f := &fakeLaunchers{saved: map[string]launcher.Launcher{
		"L1": {ID: "L1", Repo: "acme/app", Kind: "webhook"},
		"L2": {ID: "L2", Repo: "acme/app", Kind: "webhook"},
	}}
	for i := 1; i <= 3; i++ {
		at := now.Add(-time.Duration(i) * time.Hour)
		f.starts = append(f.starts,
			launcher.Start{ID: fmt.Sprintf("s-a%d", i), Repo: "acme/app", LauncherID: "L1", At: at, Result: launcher.ResultSent},
			launcher.Start{ID: fmt.Sprintf("s-b%d", i), Repo: "acme/app", LauncherID: "L2", At: at, Result: launcher.ResultSent,
				CalledIn: at.Add(time.Minute), Ended: at.Add(30 * time.Minute)})
	}
	return f
}

// pause_connection is offered only for a connection whose last starts all
// ended at once or never called in, from the saved starts, and runs the
// launcher row's Pause on it; the other connection isn't offered, and an
// answer naming it is refused.
func TestRecoveryPausesAConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
	for name, tc := range map[string]struct {
		target   string
		decision string
		paused   map[string]bool
	}{
		"ended at once": {"connection 1", "act", map[string]bool{"L1": true}},
		"still working": {"connection 2", "tell", map[string]bool{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asker := &fakeAsker{answer: `{"cause":"Its runs never start.","action":"pause_connection","target":"` + tc.target + `","sure":"high"}`}
			s, db := actionServer(t, &now, asker)
			ls := recoveryLaunchers(now)
			s.Launch.Store = ls
			facts := recoveryFacts(dispatch.RepoFacts{}, findings, now)
			targets := recoveryTargets(&facts, nil, findings)
			if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, targets, findings); err != nil {
				t.Fatal(err)
			}
			if len(asker.asked) != 1 || !strings.Contains(asker.asked[0], "connection 1 (webhook): on; last starts: never_called_in") ||
				!strings.Contains(asker.asked[0], "action pause_connection, target connection 1") || strings.Contains(asker.asked[0], "target connection 2") {
				t.Fatalf("asked: %q", asker.asked)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Decision != tc.decision {
				t.Fatalf("saved check: %+v", c)
			}
			for _, id := range []string{"L1", "L2"} {
				if ls.saved[id].Paused != tc.paused[id] {
					t.Fatalf("%s paused %v", id, ls.saved[id].Paused)
				}
			}
		})
	}
}

// A connection paused (or gone) since the case was made is not paused
// again, and its try isn't spent; nor is one whose newest start now
// called in. Unreadable starts offer no connection.
func TestRecoveryPauseRechecksTheConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c := recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}
	targets := map[string]string{"connection 1": "L1"}
	for name, change := range map[string]func(*fakeLaunchers){
		"paused meanwhile": func(f *fakeLaunchers) { l := f.saved["L1"]; l.Paused = true; f.saved["L1"] = l },
		"gone":             func(f *fakeLaunchers) { delete(f.saved, "L1") },
		"called in": func(f *fakeLaunchers) {
			f.starts = append(f.starts, launcher.Start{ID: "s-new", Repo: "acme/app", LauncherID: "L1", At: now.Add(-20 * time.Minute),
				Result: launcher.ResultSent, CalledIn: now.Add(-19 * time.Minute)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, db := actionServer(t, &now, nil)
			ls := recoveryLaunchers(now)
			change(ls)
			s.Launch.Store = ls
			did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, recovery.Facts{Now: now}, 5, targets, s.recoveryStillFn(context.Background(), "acme/app", nil, targets))
			if ok || !strings.Contains(did, "no longer applies") || len(db.tried) != 0 {
				t.Fatalf("%q %v %v", did, ok, db.tried)
			}
		})
	}
	s, _ := actionServer(t, &now, nil)
	ls := recoveryLaunchers(now)
	ls.down = true
	s.Launch.Store = ls
	facts := recovery.Facts{Now: now}
	if got := s.recoveryConnections(context.Background(), &facts, "acme/app", now); got != nil || len(facts.Connections) != 0 {
		t.Fatalf("connections from an unreadable store: %v %v", got, facts.Connections)
	}
}

// How a start ended, for a connection's case line.
func TestRecoveryEnds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	starts := []launcher.Start{
		{LauncherID: "L", At: now.Add(-time.Minute)},                                                   // running: inside the call-in window
		{LauncherID: "L", At: at.Add(-1 * time.Minute), CalledIn: at},                                  // running: called in, not ended
		{LauncherID: "L", At: at.Add(-2 * time.Minute)},                                                // never called in
		{LauncherID: "L", At: at.Add(-3 * time.Minute), CalledIn: at, Ended: at.Add(-2 * time.Minute)}, // ended at once
		{LauncherID: "L", At: at.Add(-4 * time.Hour), CalledIn: at.Add(-4 * time.Hour), Ended: at},     // done
		{LauncherID: "other", At: at},
	}
	got := recoveryEnds(starts, "L", now)
	want := []recovery.End{recovery.EndRunning, recovery.EndRunning, recovery.EndNoCallIn, recovery.EndFast, recovery.EndDone}
	if !slices.Equal(got, want) {
		t.Fatalf("ends %v, want %v", got, want)
	}
	if endedAtOnce(want) || endedAtOnce(want[2:4]) || !endedAtOnce([]recovery.End{recovery.EndFast, recovery.EndNoCallIn, recovery.EndFast, recovery.EndDone}) {
		t.Fatal("endedAtOnce")
	}
}
