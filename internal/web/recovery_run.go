package web

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Recovery in the server (docs/design/recovery/README.md; #138, first
// part: the "Tell me" path). Each dispatcher run hands the watchdog's
// findings and what it read to recoveryNote; when a check is due for the
// repository (recovery.Due, against the saved last check), one copy opens
// it (the database keeps one open per repository), asks the repository's
// helper, checks the answer (recovery.Check), decides (recovery.Decide),
// saves how it ended, and shows the cause as a Needs-you line through the
// dispatcher's held lines (recoveryHeldLine) until the stuck things change.
//
// The safe actions come in the next part: until then a decision to act is
// told instead, so Fix mode tells, and nothing is done for anyone.
//
// Events first: it runs only from the dispatcher's own runs (claims,
// merges, CI results, starts, and its backstop at the repository's pace),
// reads no code host, and makes one outside call, to the helper, at most
// once per Recover after per repository.

// RecoveryStore is recovery's saved state (store.DB).
type RecoveryStore interface {
	OpenRecoveryCheck(ctx context.Context, repo, stuckKey, helper, connection string, due, now time.Time) (int64, bool, error)
	CloseRecoveryCheck(ctx context.Context, id int64, end store.RecoveryEnd, now time.Time) error
	LastRecoveryCheck(ctx context.Context, repo string) (store.RecoveryCheck, bool, error)
	CountModelCheck(ctx context.Context, conn string, perMonth int, now time.Time) (bool, error)
}

// Recovery is what the server needs for recovery: its saved state and the
// helpers it may ask (nil: that helper isn't offered, and rules are used).
type Recovery struct {
	Store  RecoveryStore
	Hosted askwho.Asker // the hosted service's model, a hosted server only
	Models askwho.Asker // organizations' own model connections
	// Uses keeps what the helper's other uses made (task files
	// suggestions, ...) in the database, so a restart or another server
	// copy never asks again. Without a store those uses ask nothing.
	Uses helperuse.Keeper
	// Refused remembers which helper refusals were already logged (nil: every one is logged).
	Refused *askwho.Refusals
	// Cases turns stuck work into operator cases, with recovery on or off
	// (noteStuckCases; nil: no cases, as without a database).
	Cases *operator.Feed
	// Fixes saves the fixes an operator may press and runs the ones asked
	// for, with recovery on or off (noteOperatorFixes; nil: none).
	Fixes *operator.Fixes
}

const (
	// recoveryTimeout bounds one check, the helper's answer (askwho.AskTimeout)
	// included.
	recoveryTimeout = 30 * time.Second
	// recoveryRepos bounds the repositories whose last cause is kept in
	// memory for the held line.
	recoveryRepos = 5000
	// recoveryAgentAbandon is how long an agent helper's open check may
	// wait for its answer before it counts as abandoned: the recovery
	// start's key lasts 30 minutes.
	recoveryAgentAbandon = 35 * time.Minute
	// recoveryToldReread is how long a saved "nothing told" is trusted on
	// this copy before it reads again (another copy may tell meanwhile).
	recoveryToldReread = 5 * time.Minute
	// recoveryToldReadTimeout bounds that read in the dispatcher's run.
	recoveryToldReadTimeout = 2 * time.Second
	// recoveryCauseFor is how long a told cause stays as a held line when
	// the stuck things haven't changed.
	recoveryCauseFor = 24 * time.Hour
)

// A helper's answer must fit in its check: this line doesn't compile when
// askwho.AskTimeout is the longer one.
const _ = uint64(recoveryTimeout - askwho.AskTimeout)

// recoveryMem keeps each repository's last told cause and the stuck key it
// was told for, so each dispatcher run can show it without a database
// read, and which repositories have a check running on this copy.
type recoveryMem struct {
	mu      sync.Mutex
	told    *listcache.LRU[string, recoveryTold]
	running map[string]bool
	// fixes are the fixer asks not yet read by a dispatcher run, by
	// repository (recovery_actions.go).
	fixes *listcache.LRU[string, map[int]string]
	// armed is when each repository's next check was last set to be due
	// (recovery_due.go), so a run that finds it unchanged writes nothing;
	// timers are always mode's timers for it.
	armed  map[string]time.Time
	timers map[string]*recoveryTimer
	// starts are the recovery start asks not yet read by a dispatcher
	// run, and agents the repositories with an agent check this copy
	// opened and hasn't closed yet, by repository (recovery_agent.go).
	starts *listcache.LRU[string, dispatch.RecoveryAsk]
	agents *listcache.LRU[string, bool]
	// dueRuns are the repositories whose next dispatcher run was asked for
	// by recovery's due work, with when (markDueRun), bounded by recoveryRepos.
	dueRuns map[string]time.Time
	// approver is the approver summaries made on this copy
	// (approver_summary.go), made when missing.
	approver *approverMem
	// taskFiles is the task-files suggestions made on this copy
	// (taskfiles_suggest.go), made when missing.
	taskFiles *taskFilesMem
}

type recoveryTold struct {
	key, line string
	did       string // what Mergepace did, when it acted

	at   time.Time // when it was told
	read time.Time // when this copy last read it
}

func (s *Server) recoveryMemory() *recoveryMem {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoveryMem == nil {
		s.recoveryMem = &recoveryMem{
			told:    listcache.NewLRU[string, recoveryTold](recoveryRepos, recoveryRepos, func(string) string { return "" }),
			running: map[string]bool{},
			armed:   map[string]time.Time{},
			timers:  map[string]*recoveryTimer{},
			fixes:   listcache.NewLRU[string, map[int]string](recoveryRepos, recoveryRepos, func(string) string { return "" }),
			starts:  listcache.NewLRU[string, dispatch.RecoveryAsk](recoveryRepos, recoveryRepos, func(string) string { return "" }),
			agents:  listcache.NewLRU[string, bool](recoveryRepos, recoveryRepos, func(string) string { return "" }),
		}
	}
	return s.recoveryMem
}

// recoveryRefsFor adds the targets saved facts name to facts, from what the
// dispatcher's run read: the launchers are read from saved data only, and
// only when starts were read (no code host read; with levels unknown, no
// connections are named: fail closed). read is false when the launchers
// couldn't be read, so the connections are missing.
func (s *Server) recoveryRefsFor(ctx context.Context, repo string, facts *recovery.Facts, held []dispatch.HeldReason, findings []watchdog.Finding, pulls []watchdogPull, starts []launcher.Start, now time.Time) (refs savedfacts.Refs, read bool) {
	in := savedfacts.Inputs{Held: held, Findings: findings, Starts: starts, Now: now}
	for _, p := range pulls {
		in.Pulls = append(in.Pulls, savedfacts.Pull{PR: p.pr, Head: p.head})
	}
	read = true
	if len(starts) > 0 && s.Launch.Store != nil {
		ls, err := s.launchersOf(ctx, repo, false)
		in.Launchers, read = ls, err == nil
	}
	return savedfacts.Targets(facts, in, func(pr int) bool {
		if s.rerunner(repo) == nil {
			return false
		}
		_, _, ok := s.otherAppPendingMark(repo, pr)
		return ok
	}), read
}

// recoveryNote is called from the dispatcher's run (watchdogRun) with what
// it read and the watchdog's findings. It adds the last told cause to the
// held lines while the same things are stuck, and starts a check when one
// is due. stuckOf gives Stuck now's items (stuckLists.Full; nil: none), read
// only once recovery is on (savedfacts.AddStuck). It never waits for the
// helper: in always mode the check runs in the background; in requests
// mode it runs here, within recoveryTimeout.
func (s *Server) recoveryNote(ctx context.Context, repo string, f *dispatch.RepoFacts, findings []watchdog.Finding, pulls []watchdogPull, starts []launcher.Start, stuckOf func() []stuck.Item) {
	if s.Recovery.Store == nil || s.Router == nil {
		return
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return // unreadable settings leave recovery alone, and the ask kept: the rules still run
	}
	asked := s.takeRecoveryFixes(repo) // read once, so only after the settings are
	start := s.takeRecoveryStart(repo) // one dispatcher run gets it: one try per check
	// For the dispatcher's decision right after this, with recovery off
	// too: an operator's fix may have asked (noteOperatorFixes).
	f.RecoveryFix = asked
	if cfg.RecoveryMode() == string(recovery.ModeOff) {
		return
	}
	f.RecoveryStart = start
	now := s.Now()
	facts := stuckFacts(repo, *f, findings, stuckOf, now, s.mainRedSince)
	var held []dispatch.HeldReason
	if s.Launch.Held != nil {
		held = s.Launch.Held(repo)
	}
	refs, _ := s.recoveryRefsFor(ctx, repo, &facts, held, findings, pulls, starts, now)
	key := recovery.StuckKey(facts)
	if line := s.recoveryHeldLine(ctx, repo, key, now); line != "" {
		f.WatchdogHolds = append(f.WatchdogHolds, line)
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	// An agent check this copy opened is followed up even once nothing is
	// stuck any more, so it closes.
	if m.running[strings.ToLower(repo)] || (key == "" && !m.agentWaits(repo)) {
		m.mu.Unlock()
		return
	}
	m.running[strings.ToLower(repo)] = true
	m.mu.Unlock()
	run := func(ctx context.Context) {
		defer func() {
			m.mu.Lock()
			delete(m.running, strings.ToLower(repo))
			m.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(ctx, recoveryTimeout)
		defer cancel()
		if err := s.recoveryCheck(ctx, repo, cfg, facts, refs, findings); err != nil && ctx.Err() == nil {
			s.Log.Warn("recovery: the check couldn't finish; the next run tries again", "repo", repo, "err", err)
		}
	}
	if s.requestsMode() {
		if s.Due == nil || m.takeDueRun(repo, now) {
			run(ctx) // as its own piece of due work (recoveryJob), or nothing to save it on
			return
		}
		// An agent's call (or any request) never waits for the helper: the
		// check is saved as due now, and runs as its own piece of due work,
		// where the dispatcher's run it asks for finds it (recoveryJob).
		m.mu.Lock()
		delete(m.running, strings.ToLower(repo))
		m.mu.Unlock()
		if err := s.Due.WakeAt(ctx, RecoveryJobName, strings.ToLower(repo), now); err != nil && ctx.Err() == nil {
			s.Log.Warn("recovery: couldn't save the check as due work; the next run tries again", "repo", repo, "err", err)
		}
		return
	}
	s.goBackground("recovery check", func() { run(context.WithoutCancel(ctx)) })
}

// dueRunFor is how long the due work's mark for the dispatcher's run it
// asked for stays good.
const dueRunFor = 5 * time.Minute

// markDueRun notes that repo's next dispatcher run is the due work's own, so
// its recovery check may run in it, with no request waiting.
func (m *recoveryMem) markDueRun(repo string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dueRuns == nil {
		m.dueRuns = map[string]time.Time{}
	}
	if len(m.dueRuns) < recoveryRepos {
		m.dueRuns[strings.ToLower(repo)] = now
	}
}

// takeDueRun reports whether this run is one the due work asked for, and
// forgets the mark: one run per mark.
func (m *recoveryMem) takeDueRun(repo string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo)
	at, ok := m.dueRuns[key]
	delete(m.dueRuns, key)
	return ok && now.Sub(at) < dueRunFor
}

// stuckFacts is recovery's facts for repo from what the dispatcher's run
// read (f, findings) and Stuck now's items (stuckOf; nil: none), with main's
// since-time (mainRedSince). Saved and kept facts only: nothing is read
// from the code host.
func stuckFacts(repo string, f dispatch.RepoFacts, findings []watchdog.Finding, stuckOf func() []stuck.Item, now time.Time, mainRedSince func(string) time.Time) recovery.Facts {
	facts := savedfacts.From(f, findings, now)
	if stuckOf != nil {
		savedfacts.AddStuck(&facts, stuckOf())
	}
	if facts.MainRed {
		// Since when: the log's last main_red, or when this server first saw
		// it, so the check is due once it has lasted Recover after.
		facts.MainRedSince = mainRedSince(repo)
		for i := range facts.Items {
			if facts.Items[i].Kind == "main_red" {
				facts.Items[i].Since = facts.MainRedSince
			}
		}
	}
	return facts
}

// stuckCasesIn is what noteStuckCases needs from the server.
type stuckCasesIn struct {
	Cases  *operator.Feed                                       // nil: no cases
	Config func(repo string) (config.Config, error)             // the repository's settings
	Now    func() time.Time                                     // the clock
	Log    *slog.Logger                                         // for a failed write
	DueAt  func(ctx context.Context, repo string, at time.Time) // asks for the dispatcher's run then
}

// noteStuckCases notes repo's stuck work for the operator's cases (#735;
// docs/design/operator/README.md, "What becomes a case"), with recovery on
// or off: a thing still stuck 2 hours after recovery's turn (its Recover
// after; 30 minutes with recovery off) opens a case. Called from the
// dispatcher's run (watchdogRun) next to recoveryNote, with what that run
// read (facts, built only when needed): no code host read. Settings that
// can't be read, or a run whose context ended (the list may be cut
// short), note nothing, so open cases stay open. The time the next thing
// becomes due asks for the dispatcher's run then (in.DueAt): no timer of
// its own.
func noteStuckCases(ctx context.Context, in stuckCasesIn, repo string, facts func(now time.Time) recovery.Facts) {
	if in.Cases == nil || in.Config == nil {
		return
	}
	cfg, err := in.Config(repo)
	if err != nil {
		return
	}
	after := operator.RecoverAfterOff
	if cfg.RecoveryMode() != string(recovery.ModeOff) {
		after = time.Duration(cfg.RecoveryAfterMinutes()) * time.Minute
	}
	now := in.Now()
	items := facts(now).Items
	if ctx.Err() != nil {
		return
	}
	next, err := in.Cases.Note(ctx, repo, items, after, now)
	if err != nil && ctx.Err() == nil {
		in.Log.Warn("operator: couldn't save the stuck work's cases; the next run tries again", "repo", repo, "err", err)
	}
	in.DueAt(ctx, repo, next)
}

// operatorFixesIn is what noteOperatorFixes needs from the server.
type operatorFixesIn struct {
	Fixes  *operator.Fixes                          // nil: no fixes
	Config func(repo string) (config.Config, error) // the repository's settings
	// Facts is recovery's facts with their targets (the same as recovery's
	// own, with nothing counted as tried); false when a part couldn't be
	// read.
	Facts func(now time.Time) (recovery.Facts, bool)
	Mode  func(ctx context.Context) (recovery.Mode, int, error) // read fresh: operator.RunIn.Mode
	Act   func(ctx context.Context, c recovery.Candidate, key, who string, perDay int) (string, bool)
	Event func(events.Event) // the repository's activity
	Now   func() time.Time
	Log   *slog.Logger
}

// noteOperatorFixes saves repo's fixes an operator may press, and runs the
// ones asked for (#827; docs/design/operator/README.md, "What an operator
// may do"), with recovery on or off. Called from the dispatcher's run
// (watchdogRun) with what that run read: no code host read. Settings or
// facts that couldn't be read, or a run whose context ended, change
// nothing: the fixes on offer stay, and none runs. Each fix that ran is in
// the repository's activity, by who did it, with the reason.
func noteOperatorFixes(ctx context.Context, in operatorFixesIn, repo string) {
	if in.Fixes == nil || in.Config == nil {
		return
	}
	if _, err := in.Config(repo); err != nil {
		return
	}
	now := in.Now()
	facts, read := in.Facts(now)
	if !read || ctx.Err() != nil {
		return
	}
	// A person's press may repeat what recovery tried, and the day's
	// actions are counted when one runs (recoveryAct).
	facts.Tried, facts.ActionsToday = nil, 0
	offered := recovery.SafeActions(facts)
	if err := in.Fixes.Offer(ctx, repo, offered, now); err != nil && ctx.Err() == nil {
		in.Log.Warn("operator: couldn't save the fixes on offer; the next run tries again", "repo", repo, "err", err)
	}
	err := in.Fixes.Run(ctx, repo, operator.RunIn{Offered: offered, Mode: in.Mode, Act: in.Act, Now: in.Now,
		Done: func(a operator.Asked, did string) {
			who, _ := operator.By(a)
			in.Event(events.Event{Repo: repo, Kind: events.OperatorFixed, Agent: who, Detail: operator.DoneText(a, did), At: in.Now()})
		}})
	if err != nil && ctx.Err() == nil {
		in.Log.Warn("operator: couldn't run the fixes asked for; they wait for a later run", "repo", repo, "err", err)
	}
}

// recoveryHeldLine is the cause last told for repo while every thing it
// was told for is still stuck (key covers it, whatever else got stuck or
// cleared since: recovery.KeyCovers), within recoveryCauseFor; ""
// otherwise. The told key is what is remembered, so the Needs-you item
// (recoveryNeedFor) stays too.
func (s *Server) recoveryHeldLine(ctx context.Context, repo, key string, now time.Time) string {
	if key == "" {
		// Nothing stuck: remembered, so the Needs-you item goes (#140).
		s.recoveryRemember(repo, recoveryTold{read: now})
		return ""
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	t, ok := m.told.Get(strings.ToLower(repo))
	m.mu.Unlock()
	if ok && (t.key == key || t.line != "" && recovery.KeyCovers(key, t.key)) && (t.line != "" || now.Sub(t.read) < recoveryToldReread) {
		if now.Sub(t.at) < recoveryCauseFor {
			return t.line
		}
		return ""
	}
	// Not known here (a restart, or another copy told it): read the saved
	// line once, and remember the answer, a "none" included, for a while.
	t = recoveryTold{key: key, read: now}
	if s.Recovery.Store != nil {
		rctx, cancel := context.WithTimeout(ctx, recoveryToldReadTimeout)
		last, found, err := s.Recovery.Store.LastRecoveryCheck(rctx, repo)
		cancel()
		if err != nil {
			return "" // try again on the next run
		}
		if found && !last.Open() && last.Told != "" && recovery.KeyCovers(key, last.StuckKey) {
			t.key, t.line, t.at = last.StuckKey, last.Told, last.Closed
			t.did = recoveryDidOf(last).did
		}
	}
	s.recoveryRemember(repo, t)
	if t.line != "" && now.Sub(t.at) < recoveryCauseFor {
		return t.line
	}
	return ""
}

// recoveryRemember keeps t as repo's told line on this copy.
func (s *Server) recoveryRemember(repo string, t recoveryTold) {
	if t.read.IsZero() {
		t.read = t.at
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	m.told.Put(strings.ToLower(repo), t)
	m.mu.Unlock()
}

// recoveryCheck runs one check for repo when one is due, or follows up
// an open check of the organization's own agent (recoveryAgentFollow).
func (s *Server) recoveryCheck(ctx context.Context, repo string, cfg config.Config, facts recovery.Facts, refs savedfacts.Refs, findings []watchdog.Finding) error {
	db := s.Recovery.Store
	after := time.Duration(cfg.RecoveryAfterMinutes()) * time.Minute
	last, found, err := db.LastRecoveryCheck(ctx, repo)
	if err != nil {
		return err
	}
	now := facts.Now
	if found && last.Open() && last.Helper == string(recovery.HelperAgent) {
		// Before the abandon rule: its answer, or none in time, ends it.
		return s.recoveryAgentFollow(ctx, repo, cfg, last, facts, refs, findings)
	}
	if found && last.Open() && now.Sub(last.Opened) > recoveryAbandonAfter(last.Helper) {
		// The copy that opened it stopped before closing it (a deploy, a
		// crash): close it, or no check would ever open here again.
		if err := db.CloseRecoveryCheck(ctx, last.ID, store.RecoveryEnd{Decision: "none", Result: "abandoned: the server stopped during the check"}, now); err != nil && !errors.Is(err, store.ErrRecoveryNotOpen) {
			return err
		}
		last.Closed = now
	}
	l := recovery.Last{}
	if found {
		l = recovery.Last{Open: last.Open(), Opened: last.Opened, Key: last.StuckKey}
	}
	due, at := recovery.Due(facts, l, after)
	if !due {
		s.recoveryDueAt(ctx, repo, at) // the dispatcher runs again then, if no event comes first
		return nil
	}
	if found && last.Due.After(now) {
		s.recoveryDueAt(ctx, repo, last.Due) // the saved due time, from the setting as it was then (#137)
		return nil
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	person := recovery.NewPersonOnly(facts, l)
	if person {
		// All that is newly stuck only a person can clear: the rules tell,
		// with no helper asked and no check counted.
		helper, conn = string(recovery.HelperRules), ""
	}
	agent := helper == string(recovery.HelperAgent)
	var picks []askwho.Pick
	why := ""
	if person {
		picks = []askwho.Pick{askwho.Rules}
	} else if !agent {
		// Saved as the first it may ask; the told line names the one
		// actually asked (askwho.Chooser.AskCase).
		picks, why = s.asking().Picks(ctx, repo, helper, conn, cfg)
		helper, conn = picks[0].Helper, picks[0].Conn
	}
	acts := s.recoveryHistory(ctx, repo, cfg, &facts)
	tried := recovery.AlreadyTried(facts)
	key := recovery.StuckKey(facts)
	id, opened, err := db.OpenRecoveryCheck(ctx, repo, key, helper, conn, now.Add(after), now)
	if err != nil || !opened {
		return err // another copy has it open
	}
	c := recovery.BuildCase(facts)
	if agent {
		return s.recoveryAgentAsk(ctx, repo, cfg, id, conn, c, key, tried)
	}
	used, raw, ans := s.asking().AskCase(ctx, db, repo, picks, why, c)
	o := recoveryOutcome{id: id, helper: used.Helper, name: askwho.PickName(used), key: key, raw: raw, ans: ans, c: c, tried: tried, person: person}
	if person && found && !last.Open() && last.Told != "" && now.Sub(last.Closed) < recoveryCauseFor && recovery.KeyCovers(key, last.StuckKey) {
		o.earlier = last.Told // still true: kept, the person line added
		o.kept = s.recoveryKeptCause(ctx, repo, last)
	}
	return s.recoveryDecide(ctx, repo, cfg, o,
		facts, refs, findings, acts)
}

// recoveryHistory adds the saved tries and the day's count to facts, and
// returns the store that keeps them (nil without one). Unreadable, or
// none, nothing is offered but ask_person.
func (s *Server) recoveryHistory(ctx context.Context, repo string, cfg config.Config, facts *recovery.Facts) RecoveryActions {
	acts, _ := s.Recovery.Store.(RecoveryActions)
	facts.ActionsADay = cfg.RecoveryActionsADay()
	if acts != nil {
		tried, terr := acts.RecoveryTried(ctx, repo, facts.Now)
		today, cerr := acts.RecoveryActionsToday(ctx, repo, facts.Now)
		if terr != nil || cerr != nil {
			facts.SetAside, facts.Behind, facts.RunAgainOn, facts.FixerLeft = nil, nil, nil, nil
		}
		facts.Tried, facts.ActionsToday = tried, today
	} else {
		facts.SetAside, facts.Behind, facts.RunAgainOn, facts.FixerLeft = nil, nil, nil, nil
	}
	return acts
}

// recoveryOutcome is one check's answer, to decide on: the check, its
// helper (and the name people see), the stuck key, the raw answer as
// checked against case c, and the actions already tried.
type recoveryOutcome struct {
	id                int64
	helper, name, key string
	raw               string
	ans               recovery.Checked
	c                 recovery.Case
	tried             []recovery.Candidate
	// person: only a person can clear all that is newly stuck, so the
	// rules tell even with no cause (recovery.PersonTold); earlier is the
	// line told before it, while everything it was told for is still
	// stuck.
	person  bool
	earlier string
	// kept is the earlier check's cause, saved again on this one so the
	// Needs-you item keeps it too (#284); zero when it had none.
	kept recoveryEarlier
}

// recoveryDecide decides on o, acts when it should, tells, and closes the
// check.
func (s *Server) recoveryDecide(ctx context.Context, repo string, cfg config.Config, o recoveryOutcome, facts recovery.Facts, refs savedfacts.Refs, findings []watchdog.Finding, acts RecoveryActions) error {
	ans, tried := o.ans, o.tried
	d := recovery.Decide(recovery.ParseMode(cfg.RecoveryMode()), recovery.Helper(o.helper), o.c, ans)
	decision, result, done := "none", "", ""
	switch {
	case d.Act && recovery.TriedFor(tried, d.Do):
		// The thing Mergepace already acted on is back: say so, run nothing.
		decision, result = "tell", "already tried; told, nothing run again"
	case d.Act && acts != nil:
		did, ok := s.recoveryAct(ctx, acts, repo, d.Do, facts.Key(d.Do), recoveryWho, facts.ActionsADay, refs, s.recoveryStillFn(repo, findings))
		decision, result = "tell", did
		if ok {
			decision = "act"
			s.Log.Info("recovery: safe action run", "repo", repo, "action", string(d.Do.Action), "target", d.Do.Target)
			done = did
		}
	case d.Act:
		decision, result = "tell", "would "+d.Do.String()+"; no database, so it was told"
	case d.Tell:
		decision = "tell"
	}
	line, keep := "", false
	if decision != "none" && o.person && ans.Cause == "" && done == "" && len(tried) == 0 {
		line = recovery.PersonTold(o.earlier)
		// Only here, and only while the earlier line still holds, is its
		// cause kept (#284).
		keep = o.earlier != "" && o.kept.answer != ""
		did := ""
		if keep {
			did = o.kept.did
		}
		s.recoveryRemember(repo, recoveryTold{key: o.key, line: line, did: did, at: facts.Now})
	} else if decision != "none" && (ans.Cause != "" || done != "" || len(tried) > 0) {
		line = recovery.ToldLine(o.name, ans.Cause, done, tried)
		s.recoveryRemember(repo, recoveryTold{key: o.key, line: line, did: done, at: facts.Now})
	}
	end := store.RecoveryEnd{Answer: o.raw, Action: string(ans.Action), Target: ans.Target,
		Sure: string(ans.Sure), Decision: decision, Result: result, Told: line}
	if keep {
		// The earlier cause is told still: saved here too, so the
		// Needs-you item shows it (recoveryNeedFor). Nothing is counted:
		// no helper was asked.
		o.kept.save(&end)
	}
	err := s.Recovery.Store.CloseRecoveryCheck(ctx, o.id, end, s.Now())
	if errors.Is(err, store.ErrRecoveryNotOpen) {
		return nil
	}
	if err == nil && line != "" {
		s.recoveryNotify(repo, o.key, done, facts.Now) // the admins' notice (needsperson_recovery.go)
	}
	return err
}

// recoveryAbandonAfter is how long a check by helper may stay open before
// it counts as abandoned: a little over the longest it can take.
func recoveryAbandonAfter(helper string) time.Duration {
	if helper == string(recovery.HelperAgent) {
		return recoveryAgentAbandon
	}
	return 2 * recoveryTimeout
}
