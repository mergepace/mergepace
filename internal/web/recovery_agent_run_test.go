package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// agentRecoveryServer is a server whose repository acme/app picked its
// own agent, connection l-1, as the recovery helper in mode (acme/app and
// l-1 are organization 42's: ownAgentOrg).
func agentRecoveryServer(t *testing.T, now *time.Time, mode recovery.Mode) (*Server, *fakeAgentRecovery, *fakeLaunchers, config.Config) {
	t.Helper()
	s, _ := recoveryServer(t, now, nil)
	db := &fakeAgentRecovery{}
	s.Recovery.Store = db
	ls := &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-1": {ID: "l-1", Repo: "acme/app", Kind: "test_routine", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1},
	}}
	s.Launch.Store = ls
	ownAgentOrg(t, s, ls)
	cfg := config.Config{Recovery: config.Recovery{Mode: string(mode), Helper: string(recovery.HelperAgent), Connection: "l-1"}}
	return s, db, ls, cfg
}

// approvedNotMerged is the watchdog finding that pull request pr is
// approved and not merged, tried by its self-heal.
func approvedNotMerged(pr int, now time.Time) []watchdog.Finding {
	return []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: pr, Since: now.Add(-time.Hour), NeedsYou: "x"}}
}

// runAgentCheck is one recovery check with these findings at now.
func runAgentCheck(t *testing.T, s *Server, cfg config.Config, findings []watchdog.Finding, now time.Time) recovery.Facts {
	t.Helper()
	facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
	refs := savedfacts.Targets(&facts, savedfacts.Inputs{Findings: findings}, nil)
	if err := s.recoveryCheck(context.Background(), "acme/app", cfg, facts, refs, findings); err != nil {
		t.Fatal(err)
	}
	return facts
}

// A due check with the agent helper opens, saves its case and asks one
// dispatcher run (only one) for a start through the chosen connection; no
// model is asked and the check stays open for the answer.
func TestRecoveryAgentStartsTheConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if !c.Open() || c.Helper != "agent" || c.Connection != "l-1" || !strings.Contains(c.Case, "PR #4") {
		t.Fatalf("check: %+v", c)
	}
	ask := s.takeRecoveryStart("acme/app")
	if ask == nil || ask.CheckID != c.ID || ask.Launcher != "l-1" {
		t.Fatalf("ask: %+v", ask)
	}
	if again := s.takeRecoveryStart("acme/app"); again != nil {
		t.Fatalf("handed out twice: %+v", again)
	}
	// Still waiting a minute later: nothing changes, nothing asked again.
	now = now.Add(time.Minute)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() || s.takeRecoveryStart("acme/app") != nil {
		t.Fatalf("while waiting: %+v", c)
	}
}

// agentAnswers links the open check to a start and saves its answer.
func agentAnswers(t *testing.T, db *fakeAgentRecovery, answer string, now time.Time) {
	t.Helper()
	if _, err := db.LinkRecoveryStart(context.Background(), "acme/app", 1, "s-000000009a"); err != nil {
		t.Fatal(err)
	}
	if err := db.AnswerRecoveryCheck(context.Background(), "acme/app", "s-000000009a", answer, now); err != nil {
		t.Fatal(err)
	}
}

// The agent's answer is checked against a case built from fresh facts:
// in Fix mode a sure answer for a target still stuck runs the safe action
// and tells it as the agent's suggestion; one whose target isn't stuck any
// more is refused (ask_person) and runs nothing.
func TestRecoveryAgentAnswerActsOnFreshFacts(t *testing.T) {
	t.Parallel()
	answer := `{"cause":"The merge check missed its last event.","action":"recheck_merge","target":"PR #4","sure":"high"}`
	t.Run("still stuck", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeFix)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		agentAnswers(t, db, answer, now.Add(5*time.Minute))
		now = now.Add(6 * time.Minute)
		facts := runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
		if c.Open() || c.Decision != "act" || c.Action != "recheck_merge" || db.today != 1 {
			t.Fatalf("check: %+v, today %d", c, db.today)
		}
		line := s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now)
		if !strings.HasPrefix(line, `Stuck. Suggested by test_routine agent: “The merge check missed its last event.” Mergepace did:`) {
			t.Fatalf("held line %q", line)
		}
	})
	t.Run("not stuck now", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeFix)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		agentAnswers(t, db, answer, now.Add(5*time.Minute))
		now = now.Add(6 * time.Minute)
		runAgentCheck(t, s, cfg, approvedNotMerged(7, now), now) // PR #4 merged meanwhile; #7 is stuck now
		c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
		if c.Open() || c.Action != string(recovery.AskPerson) || c.Decision != "tell" || db.today != 0 || len(db.tried) != 0 {
			t.Fatalf("check: %+v, today %d", c, db.today)
		}
	})
}

// No answer within the recovery key's lifetime closes the check as
// ask_person, saying so; before then it waits.
func TestRecoveryAgentNoAnswerTellsAPerson(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	opened := now
	s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	now = opened.Add(agenttoken.RecoveryLifetime - time.Second)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() {
		t.Fatalf("closed before its time: %+v", c)
	}
	now = opened.Add(agenttoken.RecoveryLifetime)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Open() || c.Action != string(recovery.AskPerson) || c.Decision != "tell" || c.Result != "no answer in time" {
		t.Fatalf("check: %+v", c)
	}
}

// The chosen connection paused or gone when the check opens: the check
// closes at once as ask_person with why, and no start is asked. Paused, or
// its start held by the dispatcher, while it waits: closed the same way.
func TestRecoveryAgentConnectionPaused(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(ls *fakeLaunchers){
		"paused": func(ls *fakeLaunchers) { l := ls.saved["l-1"]; l.Paused = true; ls.saved["l-1"] = l },
		"gone":   func(ls *fakeLaunchers) { delete(ls.saved, "l-1") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			s, db, ls, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
			edit(ls)
			runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Open() || c.Action != string(recovery.AskPerson) || !strings.Contains(c.Result, "its connection is "+name) || c.Case != "" {
				t.Fatalf("check: %+v", c)
			}
			if ask := s.takeRecoveryStart("acme/app"); ask != nil {
				t.Fatalf("asked for a start: %+v", ask)
			}
		})
	}
	t.Run("held while waiting", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		why := "The recovery agent wasn't started for acme/app: all 24 agent starts of the last 24 hours are used."
		s.Launch.Held = func(string) []dispatch.HeldReason {
			return []dispatch.HeldReason{{Code: dispatch.HoldRecoveryStart, Task: dispatch.RecoveryTask(1), Why: why}}
		}
		now = now.Add(time.Minute)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); c.Open() || c.Result != why || c.Action != string(recovery.AskPerson) {
			t.Fatalf("check: %+v", c)
		}
	})
}

// The next dispatcher run reads the recovery start ask once, into its
// facts, after the settings are read; with recovery off it is dropped.
func TestRecoveryNoteHandsTheStartAskToOneRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	s.Router = &route.Router{Src: &fakeSuites{}, Config: cfg}
	s.askRecoveryStart("acme/app", dispatch.RecoveryAsk{CheckID: 3, Launcher: "l-1"})
	f := &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if f.RecoveryStart == nil || f.RecoveryStart.CheckID != 3 || f.RecoveryStart.Launcher != "l-1" {
		t.Fatalf("not handed over: %+v", f.RecoveryStart)
	}
	f = &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if f.RecoveryStart != nil {
		t.Fatalf("read twice: %+v", f.RecoveryStart)
	}
}

// A connection whose runs come through a person's connector session but
// that has no runs_as account can't get the recovery key to anyone: the
// check closes at once as ask_person, and no start is asked. A worker
// connection, whose runs have their own keys, needs none.
func TestRecoveryAgentConnectorWithoutRunsAs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, ls, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	l := ls.saved["l-1"]
	l.RunsAs, l.RunsAsID = "", 0
	ls.saved["l-1"] = l
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Open() || c.Action != string(recovery.AskPerson) || !strings.Contains(c.Result, "no runs_as account") || c.Case != "" {
		t.Fatalf("check: %+v", c)
	}
	if ask := s.takeRecoveryStart("acme/app"); ask != nil {
		t.Fatalf("asked for a start: %+v", ask)
	}

	now2 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, ls, cfg = agentRecoveryServer(t, &now2, recovery.ModeTell)
	ls.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Host: s.GitHub.Host(), RepoID: "7", Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "standard"}
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now2), now2)
	if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() || s.takeRecoveryStart("acme/app") == nil {
		t.Fatalf("worker connection: %+v", c)
	}
}

// An agent check counts against its connection's monthly checks, as a
// model's does: within the month's number it is counted and started; with
// them used up, a person is told with the rules' words and nothing is
// started or saved for the agent.
func TestRecoveryAgentMonthlyChecks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	cfg.Recovery.ChecksAMonth = 1
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	db.mu.Lock()
	counted := db.counts[askwho.CountKey(askwho.CountAgent, s.repoOrg(context.Background(), "acme/app"), "l-1")]
	db.mu.Unlock()
	if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() || counted != 1 || s.takeRecoveryStart("acme/app") == nil {
		t.Fatalf("first check: %+v, counted %d", c, counted)
	}
	// It ends with no answer; the next one finds the month used up.
	now = now.Add(agenttoken.RecoveryLifetime)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	now = now.Add(time.Hour)
	runAgentCheck(t, s, cfg, approvedNotMerged(9, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.ID != 2 || c.Open() || c.Action != string(recovery.AskPerson) || c.Result != recoveryMonthUsed || c.Case != "" {
		t.Fatalf("second check: %+v", c)
	}
	if ask := s.takeRecoveryStart("acme/app"); ask != nil {
		t.Fatalf("asked for a start past the month's checks: %+v", ask)
	}
}

// An answer saved after the run's key ended (agenttoken.RecoveryLifetime
// after the check opened) counts as none: nothing is acted on, and a
// person is told.
func TestRecoveryAgentLateAnswerIsNoAnswer(t *testing.T) {
	t.Parallel()
	answer := `{"cause":"The merge check missed its last event.","action":"recheck_merge","target":"PR #4","sure":"high"}`
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeFix)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	agentAnswers(t, db, answer, now.Add(agenttoken.RecoveryLifetime))
	now = now.Add(agenttoken.RecoveryLifetime + time.Minute)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Open() || c.Action != string(recovery.AskPerson) || c.Result != "no answer in time" || db.today != 0 {
		t.Fatalf("check: %+v, today %d", c, db.today)
	}
}
