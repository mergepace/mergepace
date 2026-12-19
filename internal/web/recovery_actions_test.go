package web

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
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
	line := s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now)
	if line != `Stuck. Suggested by the test model: "The merge check missed its last event." Mergepace did: checked the merge of PR #4 again.` {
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
	did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, facts, 5, nil, s.recoveryStillFn("acme/app", nil))
	if ok || !strings.Contains(did, "no longer applies") || len(db.tried) != 0 {
		t.Fatalf("%q %v %v", did, ok, db.tried)
	}
	// update_branch with no known head never runs.
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 9, NeedsYou: "x"}}
	c = recovery.Candidate{Action: recovery.UpdateBranch, Target: "PR #9"}
	did, ok = s.recoveryAct(context.Background(), db, "acme/app", c, facts, 5, nil, s.recoveryStillFn("acme/app", findings))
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
