package web

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// recoveryCheckFor runs a check as the watchdog does, with no targets.
func (s *Server) recoveryCheckFor(ctx context.Context, repo string, cfg config.Config, facts recovery.Facts) error {
	return s.recoveryCheck(ctx, repo, cfg, facts, savedfacts.Refs{}, nil)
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

func actionServer(t *testing.T, now *time.Time, asker askwho.Asker) (*Server, *fakeActionStore) {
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
	facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
	heads := savedfacts.Targets(&facts, savedfacts.Inputs{Findings: findings}, nil)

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
	line := s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now)
	if line != `Stuck. Suggested by the test model: “The merge check missed its last event.” Mergepace did: checked the merge of PR #4 again.` {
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
			facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
			heads := savedfacts.Targets(&facts, savedfacts.Inputs{Findings: findings}, nil)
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
	did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, facts.Key(c), recoveryWho, 5, savedfacts.Refs{}, s.recoveryStillFn("acme/app", nil))
	if ok || !strings.Contains(did, "no longer applies") || len(db.tried) != 0 {
		t.Fatalf("%q %v %v", did, ok, db.tried)
	}
	// update_branch with no known head never runs.
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 9, NeedsYou: "x"}}
	c = recovery.Candidate{Action: recovery.UpdateBranch, Target: "PR #9"}
	did, ok = s.recoveryAct(context.Background(), db, "acme/app", c, facts.Key(c), recoveryWho, 5, savedfacts.Refs{}, s.recoveryStillFn("acme/app", findings))
	if ok || !strings.Contains(did, "head isn't known") {
		t.Fatalf("%q %v", did, ok)
	}
}

// launchStore is a LauncherStore (and level reader) that counts reads.
type launchStore struct {
	LauncherStore
	mu         sync.Mutex
	ls         []launcher.Launcher
	reads      int
	unknown    bool // LaunchersInForce says the levels are unknown without an ID
	forceCalls []store.LauncherRepo
}

func (l *launchStore) RepoLaunchers(context.Context, string) ([]launcher.Launcher, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	return l.ls, nil
}

func (l *launchStore) LaunchersInForce(_ context.Context, r store.LauncherRepo) ([]launcher.Launcher, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forceCalls = append(l.forceCalls, r)
	if l.unknown {
		return nil, store.ErrLauncherLevelsUnknown
	}
	return nil, nil
}

// The wiring around savedfacts.Targets: starts and launchers read from saved
// data reach the facts (pause_connection offered); launchers are not read
// without starts or a store; with levels unknown, no connection is named
// and the repository's ID is never asked for.
func TestRecoveryRefsForReadsLaunchersFromSavedData(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	var starts []launcher.Start // three that ended at once
	for i := range 3 {
		began := at.Add(-time.Duration(i) * time.Minute)
		starts = append(starts, launcher.Start{LauncherID: "a-1", At: began, Ended: began.Add(30 * time.Second), Result: launcher.ResultSent})
	}
	pauseOffered := func(facts recovery.Facts) bool {
		return slices.ContainsFunc(recovery.SafeActions(facts), func(c recovery.Candidate) bool {
			return c.Action == recovery.PauseConnection && c.Target == "connection 1"
		})
	}
	run := func(st *launchStore, starts []launcher.Start) (recovery.Facts, savedfacts.Refs) {
		s := &Server{}
		s.Now = func() time.Time { return now }
		if st != nil {
			s.Launch.Store = st
		}
		facts := recovery.Facts{Now: now}
		refs, _ := s.recoveryRefsFor(context.Background(), "acme/app", &facts, nil, nil, nil, starts, now)
		return facts, refs
	}

	st := &launchStore{ls: []launcher.Launcher{{ID: "a-1", Kind: "webhook"}}}
	facts, refs := run(st, starts)
	if !pauseOffered(facts) || refs.Conns["connection 1"] != "a-1" {
		t.Fatalf("not offered: %+v %v", facts.Connections, refs.Conns)
	}

	st = &launchStore{ls: []launcher.Launcher{{ID: "a-1"}}}
	facts, _ = run(st, nil)
	if st.reads != 0 || len(st.forceCalls) != 0 || len(facts.Connections) != 0 {
		t.Fatalf("read launchers with no starts: %d %v", st.reads, facts.Connections)
	}
	if facts, _ = run(nil, starts); len(facts.Connections) != 0 {
		t.Fatal("connections without a store")
	}

	st = &launchStore{ls: []launcher.Launcher{{ID: "a-1"}}, unknown: true}
	facts, refs = run(st, starts)
	if len(facts.Connections) != 0 || len(refs.Conns) != 0 || pauseOffered(facts) {
		t.Fatalf("named connections with the levels unknown: %+v", facts.Connections)
	}
	if len(st.forceCalls) != 1 || st.forceCalls[0].RepoID != "" || st.forceCalls[0].Host != "" {
		t.Fatalf("asked for the repository's ID: %+v", st.forceCalls)
	}
}

// threeActionServer is a server with one connection, a source that can ask
// for a check to run again, and the other-app check of PR #9 pending at h9.
func threeActionServer(t *testing.T, now time.Time, paused bool) (*Server, *fakeActionStore, *fakeLaunchers, *fakeSuites, savedfacts.Refs) {
	t.Helper()
	s := &Server{Log: slog.New(slog.DiscardHandler)}
	s.Now = func() time.Time { return now }
	db := &fakeActionStore{}
	s.Recovery.Store = db
	ls := &fakeLaunchers{saved: map[string]launcher.Launcher{"a-1": {ID: "a-1", Repo: "acme/app", Kind: "webhook", Paused: paused}}}
	s.Launch.Store = ls
	su := &fakeSuites{suites: []github.PendingSuite{{ID: 31, App: "cf-pages", AppName: "Cloudflare Pages"}}}
	s.Router = &route.Router{Src: su}
	s.noteCI("acme/app", 9, "h9", cleanupMark{kind: otherAppPending, app: "Cloudflare Pages", since: now.Add(-time.Hour), read: now})
	refs := savedfacts.Refs{
		Heads: map[string]string{"PR #9": "h9", "PR #5": "abc"},
		Conns: map[string]string{"connection 1": "a-1"},
	}
	return s, db, ls, su, refs
}

func actTry(t *testing.T, s *Server, db *fakeActionStore, c recovery.Candidate, refs savedfacts.Refs, findings []watchdog.Finding) (string, bool) {
	t.Helper()
	facts := recovery.Facts{Now: s.Now()}
	return s.recoveryAct(context.Background(), db, "acme/app", c, facts.Key(c), recoveryWho, 5, refs, s.recoveryStillFn("acme/app", findings))
}

func TestRecoveryPausesTheConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, ls, _, refs := threeActionServer(t, now, false)
	c := recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}
	did, ok := actTry(t, s, db, c, refs, nil)
	if !ok || did != "paused connection 1" {
		t.Fatalf("%q %v", did, ok)
	}
	if !ls.saved["a-1"].Paused || len(db.tried) != 1 {
		t.Fatalf("paused %v, tries %v", ls.saved["a-1"].Paused, db.tried)
	}
}

func TestRecoveryRunsTheCheckAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, su, refs := threeActionServer(t, now, false)
	c := recovery.Candidate{Action: recovery.RunAgain, Target: "PR #9"}
	did, ok := actTry(t, s, db, c, refs, nil)
	if !ok || did != "asked the other app's check on PR #9 to run again" {
		t.Fatalf("%q %v", did, ok)
	}
	if got := su.askedIDs(); len(got) != 1 || got[0] != 31 {
		t.Fatalf("asked %v", got)
	}
	// The same try is saved: a second check doesn't ask again.
	if did, ok = actTry(t, s, db, c, refs, nil); ok || len(su.askedIDs()) != 1 {
		t.Fatalf("asked twice: %q %v %v", did, ok, su.askedIDs())
	}
}

func TestRecoveryAsksForAFixer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, _, refs := threeActionServer(t, now, false)
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 5, Head: "abc", NeedsYou: "x"}}
	c := recovery.Candidate{Action: recovery.StartFixer, Target: "PR #5"}
	did, ok := actTry(t, s, db, c, refs, findings)
	if !ok || did != "asked for one more fixer on PR #5" {
		t.Fatalf("%q %v", did, ok)
	}
	if got := s.takeRecoveryFixes("acme/app"); len(got) != 1 || got[5] != "abc" {
		t.Fatalf("asks %v", got)
	}
	if got := s.takeRecoveryFixes("acme/app"); len(got) != 0 {
		t.Fatalf("read twice: %v", got)
	}
	// A second ask for the same repository (any case) replaces, not adds.
	s.askRecoveryFix("Acme/App", 5, "abc")
	if got := s.takeRecoveryFixes("acme/app"); got[5] != "abc" {
		t.Fatalf("repository case matters: %v", got)
	}
}

func TestRecoveryActionNoLongerApplies(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		c        recovery.Candidate
		paused   bool
		finished bool // the other app's check finished
		findings []watchdog.Finding
	}{
		"already paused":     {c: recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}, paused: true},
		"check finished":     {c: recovery.Candidate{Action: recovery.RunAgain, Target: "PR #9"}, finished: true},
		"finding gone":       {c: recovery.Candidate{Action: recovery.StartFixer, Target: "PR #5"}},
		"finding lost head":  {c: recovery.Candidate{Action: recovery.StartFixer, Target: "PR #5"}, findings: []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 5}}},
		"other head pending": {c: recovery.Candidate{Action: recovery.RunAgain, Target: "PR #9"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, db, ls, su, refs := threeActionServer(t, now, tc.paused)
			if tc.finished {
				s.noteCI("acme/app", 9, "h9", cleanupMark{kind: needsNothing})
			}
			if name == "other head pending" {
				refs.Heads["PR #9"] = "h8"
			}
			did, ok := actTry(t, s, db, tc.c, refs, tc.findings)
			if ok || !strings.Contains(did, "no longer applies") && !strings.Contains(did, "head isn't known") {
				t.Fatalf("%q %v", did, ok)
			}
			if len(db.tried) != 0 || len(su.askedIDs()) != 0 || len(s.takeRecoveryFixes("acme/app")) != 0 || ls.saved["a-1"].Paused != tc.paused {
				t.Fatalf("something ran: tries %v asked %v", db.tried, su.askedIDs())
			}
		})
	}
}

// The next dispatcher run reads a fixer ask once, into its facts.
func TestRecoveryNoteHandsTheFixerAskToTheNextRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _, _, _, _ := threeActionServer(t, now, false)
	s.Router = &route.Router{Src: &fakeSuites{}, Config: config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix)}}}
	s.askRecoveryFix("acme/app", 5, "abc")
	f := &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if f.RecoveryFix[5] != "abc" {
		t.Fatalf("not handed over: %v", f.RecoveryFix)
	}
	f = &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if len(f.RecoveryFix) != 0 {
		t.Fatalf("read twice: %v", f.RecoveryFix)
	}
}

// After a safe action is saved as tried, a later check for the same stuck
// things names what was tried in the told line and runs nothing again.
func TestRecoveryTellsWhatWasTried(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"The merge check missed its last event.","action":"recheck_merge","target":"PR #4","sure":"high"}`}
	s, db := actionServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
	heads := savedfacts.Targets(&facts, savedfacts.Inputs{Findings: findings}, nil)
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
		t.Fatal(err)
	}
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Decision != "act" || strings.Contains(c.Told, "Already tried") {
		t.Fatalf("first check: %+v", c)
	}
	now = now.Add(3 * time.Hour)
	db.checks = nil
	facts.Now = now
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
		t.Fatal(err)
	}
	c, _, _ = db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Decision != "tell" || !strings.HasSuffix(c.Told, " Already tried: recheck_merge PR #4.") || !strings.HasPrefix(c.Told, "Stuck.") {
		t.Fatalf("second check: %+v", c)
	}
	if db.today != 1 || len(db.tried) != 1 {
		t.Fatalf("ran again: tries %v, today %d", db.tried, db.today)
	}
}

// An already-tried item is named in the line and its stuck thing is never
// acted on again; a sure answer for another stuck thing still acts.
func TestRecoveryActsForAnotherStuckThing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	findings := twoApprovedNotMerged(now)
	for name, tc := range map[string]struct {
		target   string
		decision string
		today    int
	}{
		"untried other thing acts":      {"PR #6", "act", 1},
		"tried thing tells, no new try": {"PR #4", "tell", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asker := &fakeAsker{answer: `{"cause":"x","action":"recheck_merge","target":"` + tc.target + `","sure":"high"}`}
			s, db := actionServer(t, &now, asker)
			cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
			facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
			heads := savedfacts.Targets(&facts, savedfacts.Inputs{Findings: findings}, nil)
			probe := recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #4", For: "PR #4"}
			db.tried = map[string]bool{facts.Key(probe): true}
			if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, heads, findings); err != nil {
				t.Fatal(err)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Decision != tc.decision || db.today != tc.today || len(db.tried) != 1+tc.today {
				t.Fatalf("%+v today %d tries %v", c, db.today, db.tried)
			}
			if !strings.Contains(c.Told, "Already tried: recheck_merge PR #4.") || strings.Contains(c.Told, "recheck_merge PR #6") {
				t.Fatalf("line %q", c.Told)
			}
		})
	}
}

// twoApprovedNotMerged is findings for pull requests 4 and 6, approved
// and not merged for an hour.
func twoApprovedNotMerged(now time.Time) []watchdog.Finding {
	f := func(pr int) watchdog.Finding {
		return watchdog.Finding{Invariant: watchdog.ApprovedNotMerged, PR: pr, Since: now.Add(-time.Hour), NeedsYou: "x"}
	}
	return []watchdog.Finding{f(4), f(6)}
}

// The check is only offered when this server can ask for a check to run
// again.
func TestRecoveryRefsForNeedsARerunner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for name, canRerun := range map[string]bool{"can rerun": true, "cannot rerun": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _, _, _, _ := threeActionServer(t, now, false)
			if !canRerun {
				s.Router = &route.Router{}
			}
			facts := recovery.Facts{Now: now}
			pulls := []watchdogPull{{pr: 9, head: "h9"}}
			s.recoveryRefsFor(context.Background(), "acme/app", &facts, nil, nil, pulls, nil, now)
			if got := len(facts.RunAgainOn) == 1; got != canRerun {
				t.Fatalf("run again on %v, can rerun %v", facts.RunAgainOn, canRerun)
			}
		})
	}
}

// A guard hit says so, and doesn't claim recovery asked.
func TestRecoveryRunAgainGuardHit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, su, refs := threeActionServer(t, now, false)
	if _, _, err := s.rerunOtherApps(context.Background(), "acme/app", 9); err != nil {
		t.Fatal(err)
	}
	c := recovery.Candidate{Action: recovery.RunAgain, Target: "PR #9"}
	did, _ := actTry(t, s, db, c, refs, nil)
	if did != "the other app's check on PR #9 was asked to run again a moment ago" || len(su.askedIDs()) != 1 {
		t.Fatalf("%q asked %v", did, su.askedIDs())
	}
}

// A connection removed after the check but before the pause is reported
// gone, not paused.
func TestRecoveryPauseOfARemovedConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, ls, _, refs := threeActionServer(t, now, false)
	s.Launch.Store = &removedAfterRead{fakeLaunchers: ls}
	c := recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}
	did, ok := actTry(t, s, db, c, refs, nil)
	if ok || did != "didn't pause connection 1: that connection is gone" {
		t.Fatalf("%q %v", did, ok)
	}
}

// removedAfterRead is launchers whose pause finds the launcher gone.
type removedAfterRead struct{ *fakeLaunchers }

func (r *removedAfterRead) SetLauncherPaused(context.Context, string, string, bool) (bool, error) {
	return false, nil
}

// fakePosted is the saved posted checks, as recovery's fresh read sees them.
type fakePosted struct {
	checks map[int]store.PostedCheck
	err    error
}

func (f *fakePosted) SavePostedCheck(context.Context, store.PostedCheck) error { return nil }

func (f *fakePosted) PostedCheckOf(_ context.Context, _ string, pr int) (store.PostedCheck, bool, error) {
	c, ok := f.checks[pr]
	return c, ok, f.err
}

// Right before it acts, recovery reads the saved facts again for every
// action that names a pull request, merging and updating a branch
// included: a head that moved since the run, a read that failed or no
// saved row means nothing runs and nothing is tried.
func TestRecoveryReadsSavedFactsAgainBeforeEveryAction(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	refs := savedfacts.Refs{Heads: map[string]string{"PR #4": "old"}}
	findings := []watchdog.Finding{
		{Invariant: watchdog.ApprovedNotMerged, PR: 4, NeedsYou: "x"},
		{Invariant: watchdog.FailingNoFixer, PR: 4, Head: "old", NeedsYou: "x"},
	}
	for _, action := range []recovery.Action{recovery.RecheckMerge, recovery.UpdateBranch, recovery.StartFixer} {
		for name, posted := range map[string]*fakePosted{
			"the head moved": {checks: map[int]store.PostedCheck{4: {PR: 4, Head: "new"}}},
			"read failed":    {checks: map[int]store.PostedCheck{4: {PR: 4, Head: "old"}}, err: errors.New("down")},
			"nothing saved":  {},
		} {
			s, db := actionServer(t, &now, nil)
			s.KeepPostedChecks(func() PostedCheckStore { return posted })
			c := recovery.Candidate{Action: action, Target: "PR #4"}
			facts := recovery.Facts{Now: now}
			did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, facts.Key(c), recoveryWho, 5, refs, s.recoveryStillFn("acme/app", findings))
			if ok || !strings.Contains(did, "no longer applies") || len(db.tried) != 0 {
				t.Errorf("%s, %s: %q %v, tries %v", action, name, did, ok, db.tried)
			}
		}
	}
	// The saved head is the case's: it goes on.
	s, db := actionServer(t, &now, nil)
	s.KeepPostedChecks(func() PostedCheckStore {
		return &fakePosted{checks: map[int]store.PostedCheck{4: {PR: 4, Head: "old"}}}
	})
	c := recovery.Candidate{Action: recovery.StartFixer, Target: "PR #4"}
	facts := recovery.Facts{Now: now}
	if did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, facts.Key(c), recoveryWho, 5, refs, s.recoveryStillFn("acme/app", findings)); !ok {
		t.Fatalf("a head that still holds was refused: %q", did)
	}
}

// When the server can't ask for a check to run again, the message says
// that, and says the code host couldn't be reached or didn't take it only
// when that is what happened.
func TestRecoveryRunAgainSaysWhyItFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errRunAgainOff, "this server can't ask for a check to run again"},
		{errRunAgainUnread, "the code host couldn't be reached"},
		{errRunAgainRefused, "the code host didn't take it"},
	} {
		if got := runAgainFailed("PR #9", tc.err); !strings.HasSuffix(got, tc.want) {
			t.Errorf("%v: %q, want it to end %q", tc.err, got, tc.want)
		}
	}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, _, refs := threeActionServer(t, now, false)
	s.Router = nil // no way to ask the code host
	c := recovery.Candidate{Action: recovery.RunAgain, Target: "PR #9"}
	did, ok := actTry(t, s, db, c, refs, nil)
	if ok || strings.Contains(did, "didn't take it") {
		t.Fatalf("%q %v", did, ok)
	}
}
