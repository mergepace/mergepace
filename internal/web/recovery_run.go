package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/recovery"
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

// RecoveryAsker asks a model helper one question: the hosted service's
// model (connection "") or an organization's model connection. It returns
// the raw answer; errors are plain words with no secret in them.
type RecoveryAsker interface {
	Ask(ctx context.Context, repo, connection, system, user string) (string, error)
	// Name is what people see the helper called ("the hosted model").
	Name(connection string) string
}

// Recovery is what the server needs for recovery: its saved state and the
// helpers it may ask (nil: that helper isn't offered, and rules are used).
type Recovery struct {
	Store  RecoveryStore
	Hosted RecoveryAsker // the hosted service's model, a hosted server only
	Models RecoveryAsker // organizations' own model connections
	// Uses keeps what the helper's other uses made (task files
	// suggestions, ...) in the database, so a restart or another server
	// copy never asks again. Without a store those uses ask nothing.
	Uses helperuse.Keeper
}

const (
	// recoveryTimeout bounds one check, the helper's answer included.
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
// connections are named: fail closed).
func (s *Server) recoveryRefsFor(ctx context.Context, repo string, facts *recovery.Facts, held []dispatch.HeldReason, findings []watchdog.Finding, pulls []watchdogPull, starts []launcher.Start, now time.Time) recoveryRefs {
	in := recoveryInputs{held: held, findings: findings, starts: starts, pulls: pulls, now: now}
	if len(starts) > 0 && s.Launch.Store != nil {
		if ls, err := s.launchersOf(ctx, repo, false); err == nil {
			in.launchers = ls
		}
	}
	return recoveryTargets(facts, in, func(pr int) bool {
		if s.rerunner() == nil {
			return false
		}
		_, _, ok := s.otherAppPendingMark(repo, pr)
		return ok
	})
}

// recoveryNote is called from the dispatcher's run (watchdogRun) with what
// it read and the watchdog's findings. It adds the last told cause to the
// held lines while the same things are stuck, and starts a check when one
// is due. stuckOf gives Stuck now's items (stuckLists.Full; nil: none), read
// only once recovery is on (recoveryAddStuck). It never waits for the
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
	if cfg.RecoveryMode() == string(recovery.ModeOff) {
		return
	}
	f.RecoveryFix = asked // for the dispatcher's decision right after this
	f.RecoveryStart = start
	now := s.Now()
	facts := recoveryFacts(*f, findings, now)
	if stuckOf != nil {
		recoveryAddStuck(&facts, stuckOf())
	}
	if facts.MainRed {
		// Since when: the log's last main_red, or when this server first saw
		// it, so the check is due once it has lasted Recover after.
		facts.MainRedSince = s.mainRedSince(repo)
		for i := range facts.Items {
			if facts.Items[i].Kind == "main_red" {
				facts.Items[i].Since = facts.MainRedSince
			}
		}
	}
	var held []dispatch.HeldReason
	if s.Launch.Held != nil {
		held = s.Launch.Held(repo)
	}
	refs := s.recoveryRefsFor(ctx, repo, &facts, held, findings, pulls, starts, now)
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
		run(ctx)
		return
	}
	s.goBackground("recovery check", func() { run(context.WithoutCancel(ctx)) })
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
			if last.Decision == "act" {
				t.did = last.Result
			}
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

// recoveryToldLine is what people see: the helper's cause, quoted and
// labelled as its suggestion (the design's "The answer"), and apart from
// it what Mergepace did, when it acted ("Telling people"). Templates escape
// it; no link is made from it.
func recoveryToldLine(helper, cause, did string, tried []recovery.Candidate) string {
	line := "Stuck."
	if cause != "" {
		line += fmt.Sprintf(" Suggested by %s: %q", helper, cause)
	}
	if did != "" {
		line += " Mergepace did: " + did + "."
	}
	if len(tried) > 0 {
		names := make([]string, len(tried))
		for i, c := range tried {
			names[i] = c.String()
		}
		line += " Already tried: " + strings.Join(names, ", ") + "."
	}
	return line
}

// recoveryTriedFor is whether do is for a stuck thing one of tried was
// already for (its For, or its Target when it has none).
func recoveryTriedFor(tried []recovery.Candidate, do recovery.Candidate) bool {
	of := func(c recovery.Candidate) string {
		if c.For != "" {
			return c.For
		}
		return c.Target
	}
	for _, t := range tried {
		if of(t) == of(do) {
			return true
		}
	}
	return false
}

// recoveryAlreadyTried is the safe actions that apply to the stuck things
// but were tried before: SafeActions with nothing tried and the day's cap
// ignored, kept when f.Tried has them. ask_person is never one.
func recoveryAlreadyTried(f recovery.Facts) []recovery.Candidate {
	if len(f.Tried) == 0 {
		return nil
	}
	g := f
	g.Tried, g.ActionsToday = nil, 0
	var out []recovery.Candidate
	for _, c := range recovery.SafeActions(g) {
		if c.Action != recovery.AskPerson && f.Tried[f.Key(c)] {
			out = append(out, c)
		}
	}
	return out
}

// recoveryCheck runs one check for repo when one is due, or follows up
// an open check of the organization's own agent (recoveryAgentFollow).
func (s *Server) recoveryCheck(ctx context.Context, repo string, cfg config.Config, facts recovery.Facts, refs recoveryRefs, findings []watchdog.Finding) error {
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
	helper, conn := s.recoveryDefault(cfg).RecoveryHelper()
	person := recovery.NewPersonOnly(facts, l)
	if person {
		// All that is newly stuck only a person can clear: the rules tell,
		// with no helper asked and no check counted.
		helper, conn = string(recovery.HelperRules), ""
	}
	agent := helper == string(recovery.HelperAgent)
	var picks []recoveryPick
	why := ""
	if person {
		picks = []recoveryPick{rulesPick}
	} else if !agent {
		// Saved as the first it may ask; the told line names the one
		// actually asked (recoveryAskPicks).
		picks, why = s.recoveryPicks(ctx, repo, helper, conn, cfg)
		helper, conn = picks[0].helper, picks[0].conn
	}
	acts := s.recoveryHistory(ctx, repo, cfg, &facts)
	tried := recoveryAlreadyTried(facts)
	key := recovery.StuckKey(facts)
	id, opened, err := db.OpenRecoveryCheck(ctx, repo, key, helper, conn, now.Add(after), now)
	if err != nil || !opened {
		return err // another copy has it open
	}
	c := recovery.BuildCase(facts)
	if agent {
		return s.recoveryAgentAsk(ctx, repo, cfg, id, conn, c, key, tried)
	}
	used, raw, ans := s.recoveryAskPicks(ctx, db, repo, picks, why, c)
	o := recoveryOutcome{id: id, helper: used.helper, name: recoveryPickName(used), key: key, raw: raw, ans: ans, c: c, tried: tried, person: person}
	if person && found && !last.Open() && last.Told != "" && now.Sub(last.Closed) < recoveryCauseFor && recovery.KeyCovers(key, last.StuckKey) {
		o.earlier = last.Told // still true: kept, the person line added
		o.kept = s.recoveryKeptCause(ctx, repo, last)
	}
	return s.recoveryDecide(ctx, repo, cfg, o,
		facts, refs, findings, acts)
}

// recoveryRulesName is what people see the rules called.
const recoveryRulesName = "Mergepace's rules"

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
	// rules tell even with no cause (recoveryPersonTold); earlier is the
	// line told before it, while everything it was told for is still
	// stuck.
	person  bool
	earlier string
	// kept is the earlier check's cause, saved again on this one so the
	// Needs-you item keeps it too (#284); zero when it had none.
	kept recoveryKept
}

// recoveryKept is a helper's cause a person check keeps: the earlier
// check's answer as it was saved, and who gave it, in plain words.
type recoveryKept struct {
	answer, action, target, sure string
	name                         string
}

// recoveryKeptBy starts the Result of a person check that kept an earlier
// cause; the helper's name, in plain words, follows. recoveryNeedFor reads
// the name back from it: the check's own helper is the rules.
const recoveryKeptBy = "the earlier cause kept, suggested by "

// recoveryKeptCause is last's cause to keep on a person check: its own
// when a helper gave it, or the one it kept itself; zero for none.
func (s *Server) recoveryKeptCause(ctx context.Context, repo string, last store.RecoveryCheck) recoveryKept {
	if last.Answer == "" {
		return recoveryKept{}
	}
	k := recoveryKept{answer: last.Answer, action: last.Action, target: last.Target, sure: last.Sure}
	if name, ok := strings.CutPrefix(last.Result, recoveryKeptBy); ok && last.Helper == string(recovery.HelperRules) {
		k.name = name
	} else if last.Helper != string(recovery.HelperRules) && last.Helper != "" {
		k.name = s.recoveryHelperName(ctx, repo, last.Helper, last.Connection)
	}
	if k.name == "" {
		return recoveryKept{}
	}
	return k
}

// recoveryPersonLine is the told line when only a person can clear all
// that is newly stuck: the Needs-you item names the stuck things, and
// Stuck now says what to do for each.
const recoveryPersonLine = "Stuck. Only a person can clear this: Stuck now says what to do."

// recoveryPersonRest is added to an earlier told line that still holds,
// so a helper's cause for what is still stuck isn't lost.
const recoveryPersonRest = "Only a person can clear the rest: Stuck now says what to do."

// recoveryPersonTold is the told line of a check by the rules for things
// only a person can clear: earlier, still true, with recoveryPersonRest
// added once, or recoveryPersonLine.
func recoveryPersonTold(earlier string) string {
	switch {
	case earlier == "":
		return recoveryPersonLine
	case earlier == recoveryPersonLine || strings.HasSuffix(earlier, recoveryPersonRest):
		return earlier
	}
	return earlier + " " + recoveryPersonRest
}

// recoveryDecide decides on o, acts when it should, tells, and closes the
// check.
func (s *Server) recoveryDecide(ctx context.Context, repo string, cfg config.Config, o recoveryOutcome, facts recovery.Facts, refs recoveryRefs, findings []watchdog.Finding, acts RecoveryActions) error {
	ans, tried := o.ans, o.tried
	d := recovery.Decide(recovery.ParseMode(cfg.RecoveryMode()), recovery.Helper(o.helper), o.c, ans)
	decision, result, done := "none", "", ""
	switch {
	case d.Act && recoveryTriedFor(tried, d.Do):
		// The thing Mergepace already acted on is back: say so, run nothing.
		decision, result = "tell", "already tried; told, nothing run again"
	case d.Act && acts != nil:
		did, ok := s.recoveryAct(ctx, acts, repo, d.Do, facts, facts.ActionsADay, refs, s.recoveryStillFn(repo, findings))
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
	line := ""
	if decision != "none" && o.person && ans.Cause == "" && done == "" && len(tried) == 0 {
		line = recoveryPersonTold(o.earlier)
		s.recoveryRemember(repo, recoveryTold{key: o.key, line: line, at: facts.Now})
	} else if decision != "none" && (ans.Cause != "" || done != "" || len(tried) > 0) {
		line = recoveryToldLine(o.name, ans.Cause, done, tried)
		s.recoveryRemember(repo, recoveryTold{key: o.key, line: line, did: done, at: facts.Now})
	}
	end := store.RecoveryEnd{Answer: o.raw, Action: string(ans.Action), Target: ans.Target,
		Sure: string(ans.Sure), Decision: decision, Result: result, Told: line}
	if line != "" && o.person && line != recoveryPersonLine && o.kept.answer != "" {
		// The earlier cause is told still: saved here too, so the
		// Needs-you item shows it (recoveryNeedFor). Nothing is counted:
		// no helper was asked.
		k := o.kept
		end.Answer, end.Action, end.Target, end.Sure, end.Result = k.answer, k.action, k.target, k.sure, recoveryKeptBy+k.name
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

// recoveryFacts are recovery's facts from what the dispatcher's run read
// and the watchdog found: Mergepace's own, nothing from outside text.
func recoveryFacts(f dispatch.RepoFacts, findings []watchdog.Finding, now time.Time) recovery.Facts {
	out := recovery.Facts{Now: now, Target: f.PaceTarget, Working: f.ActiveAgents, StartBudget: f.DailyStarts}
	if f.MainRed {
		out.MainRed = true
		out.Items = append(out.Items, recovery.Item{Kind: "main_red", Ref: "main"})
	}
	for _, x := range findings {
		ref := ""
		if x.PR > 0 {
			ref = fmt.Sprintf("PR #%d", x.PR)
		}
		out.Findings = append(out.Findings, recovery.Finding{Invariant: string(x.Invariant), Ref: ref, Since: x.Since, Tried: x.NeedsYou != ""})
	}
	return out
}

// recoveryAbandonAfter is how long a check by helper may stay open before
// it counts as abandoned: a little over the longest it can take.
func recoveryAbandonAfter(helper string) time.Duration {
	if helper == string(recovery.HelperAgent) {
		return recoveryAgentAbandon
	}
	return 2 * recoveryTimeout
}
