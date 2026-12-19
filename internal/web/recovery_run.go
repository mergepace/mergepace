package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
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
// In Fix mode a sure answer runs its safe action (recovery_actions.go,
// #163); the held line then says what Mergepace did, apart from the
// helper's quoted cause, and, once Recover after passes with the same
// things still stuck, that they are still stuck after it.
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
}

type recoveryTold struct {
	key string
	// cause is the helper's words and helper its name; did is what
	// Mergepace did at this check, tried what it had done before for the
	// things still stuck. Each is told in its own part (recoveryLine).
	cause, helper, did string
	tried              []string
	at                 time.Time
}

func (s *Server) recoveryMemory() *recoveryMem {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoveryMem == nil {
		s.recoveryMem = &recoveryMem{
			told:    listcache.NewLRU[string, recoveryTold](recoveryRepos, recoveryRepos, func(string) string { return "" }),
			running: map[string]bool{},
		}
	}
	return s.recoveryMem
}

// recoveryNote is called from the dispatcher's run (watchdogRun) with what
// it read and the watchdog's findings. It adds the last told cause to the
// held lines while the same things are stuck, and starts a check when one
// is due. It never waits for the helper: in always mode the check runs in
// the background; in requests mode it runs here, within recoveryTimeout.
func (s *Server) recoveryNote(ctx context.Context, repo string, f *dispatch.RepoFacts, findings []watchdog.Finding) {
	if s.Recovery.Store == nil || s.Router == nil {
		return
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil || cfg.RecoveryMode() == string(recovery.ModeOff) {
		return // unreadable settings leave recovery alone: the rules still run
	}
	now := s.Now()
	facts := recoveryFacts(*f, findings, now)
	var held []dispatch.HeldReason
	if s.Launch.Held != nil {
		held = s.Launch.Held(repo)
	}
	heads := recoveryTargets(&facts, held, findings)
	key := recovery.StuckKey(facts)
	if line := s.recoveryHeldLine(repo, key, now, time.Duration(cfg.RecoveryAfterMinutes())*time.Minute); line != "" {
		f.WatchdogHolds = append(f.WatchdogHolds, line)
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	if m.running[strings.ToLower(repo)] || key == "" {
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
		if err := s.recoveryCheck(ctx, repo, cfg, facts, heads, findings); err != nil && ctx.Err() == nil {
			s.Log.Warn("recovery: the check couldn't finish; the next run tries again", "repo", repo, "err", err)
		}
	}
	if s.requestsMode() {
		run(ctx)
		return
	}
	s.goBackground("recovery check", func() { run(context.WithoutCancel(ctx)) })
}

// recoveryHeldLine is the line last told for repo while the same things
// (key) are stuck, within recoveryCauseFor, as it reads at now with
// Recover after set to after (recoveryLine); "" otherwise.
func (s *Server) recoveryHeldLine(repo, key string, now time.Time, after time.Duration) string {
	if key == "" {
		return ""
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.told.Get(strings.ToLower(repo)); ok && t.key == key && now.Sub(t.at) < recoveryCauseFor {
		return recoveryLine(t, now, after)
	}
	return ""
}

// recoveryLine is the held line of t at now: the helper's cause, quoted
// and labelled as its suggestion (never read as a fact), then, as its own
// part, what Mergepace did. Once Recover after has passed with the same
// things still stuck, it says they are still stuck after it; a check that
// did nothing new names what was tried before.
func recoveryLine(t recoveryTold, now time.Time, after time.Duration) string {
	var parts []string
	if t.cause != "" {
		parts = append(parts, "Stuck: \""+t.cause+"\" (suggested by "+t.helper+").")
	}
	switch {
	case t.did != "" && now.Sub(t.at) >= recovery.ClampRecoverAfter(after):
		parts = append(parts, "Still stuck after Mergepace "+t.did+".")
	case t.did != "":
		parts = append(parts, "Mergepace did: "+t.did+".")
	case len(t.tried) > 0:
		parts = append(parts, "Still stuck; Mergepace already "+strings.Join(t.tried, ", ")+".")
	}
	return strings.Join(parts, " ")
}

// recoveryCheck runs one check for repo when one is due.
func (s *Server) recoveryCheck(ctx context.Context, repo string, cfg config.Config, facts recovery.Facts, targets map[string]string, findings []watchdog.Finding) error {
	db := s.Recovery.Store
	after := time.Duration(cfg.RecoveryAfterMinutes()) * time.Minute
	last, found, err := db.LastRecoveryCheck(ctx, repo)
	if err != nil {
		return err
	}
	now := facts.Now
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
	if due, _ := recovery.Due(facts, l, after); !due {
		return nil
	}
	if found && last.Due.After(now) {
		return nil // the saved due time, from the setting as it was then (#137)
	}
	helper, conn := cfg.RecoveryHelper()
	asker := s.recoveryAsker(helper)
	if asker == nil {
		helper, conn = string(recovery.HelperRules), ""
	}
	acts, _ := db.(RecoveryActions)
	facts.ActionsADay = cfg.RecoveryActionsADay()
	if acts != nil {
		// Saved tries and the day's count decide what is still offered;
		// unreadable, nothing is offered but ask_person.
		tried, terr := acts.RecoveryTried(ctx, repo, now)
		today, cerr := acts.RecoveryActionsToday(ctx, repo, now)
		if terr != nil || cerr != nil {
			facts.SetAside, facts.Behind, facts.RunAgainOn, facts.FixerLeft = nil, nil, nil, nil
		} else if conns := s.recoveryConnections(ctx, &facts, repo, now); conns != nil {
			if targets == nil {
				targets = map[string]string{}
			}
			for k, v := range conns {
				targets[k] = v
			}
		}
		facts.Tried, facts.ActionsToday = tried, today
	} else {
		facts.SetAside, facts.Behind, facts.RunAgainOn, facts.FixerLeft = nil, nil, nil, nil
	}
	key := recovery.StuckKey(facts)
	id, opened, err := db.OpenRecoveryCheck(ctx, repo, key, helper, conn, now.Add(after), now)
	if err != nil || !opened {
		return err // another copy has it open
	}
	c := recovery.BuildCase(facts)
	var raw string
	ans := recovery.Checked{Action: recovery.AskPerson, Sure: recovery.SureLow}
	name := "Mergepace's rules"
	if asker != nil {
		name = asker.Name(conn)
		raw, ans = s.recoveryAsk(ctx, db, asker, repo, conn, cfg, c)
	}
	d := recovery.Decide(recovery.ParseMode(cfg.RecoveryMode()), recovery.Helper(helper), c, ans)
	decision, result, done := "none", "", ""
	switch {
	case d.Act && acts != nil:
		did, ok := s.recoveryAct(ctx, acts, repo, d.Do, facts, facts.ActionsADay, targets, s.recoveryStillFn(ctx, repo, findings, targets))
		decision, result = "tell", did
		if ok {
			decision, done = "act", did
			s.Log.Info("recovery: safe action run", "repo", repo, "action", string(d.Do.Action), "target", d.Do.Target)
		}
	case d.Act:
		decision, result = "tell", "would "+d.Do.String()+"; no database, so it was told"
	case d.Tell:
		decision = "tell"
	}
	told := recoveryTold{key: key, cause: ans.Cause, helper: name, did: done, at: now}
	if done == "" {
		told.tried = recoveryTriedWords(facts, targets)
	}
	if decision != "none" && (told.cause != "" || told.did != "" || len(told.tried) > 0) {
		m := s.recoveryMemory()
		m.mu.Lock()
		m.told.Put(strings.ToLower(repo), told)
		m.mu.Unlock()
	}
	err = db.CloseRecoveryCheck(ctx, id, store.RecoveryEnd{Answer: raw, Action: string(ans.Action), Target: ans.Target,
		Sure: string(ans.Sure), Decision: decision, Result: result}, s.Now())
	if errors.Is(err, store.ErrRecoveryNotOpen) {
		return nil
	}
	return err
}

// recoveryAsker is the asker for helper, or nil when it isn't offered here
// (rules, an agent helper until its part is built, or a helper this
// server has no asker for).
func (s *Server) recoveryAsker(helper string) RecoveryAsker {
	switch helper {
	case string(recovery.HelperHosted):
		return s.Recovery.Hosted
	case string(recovery.HelperModel):
		return s.Recovery.Models
	}
	return nil
}

// recoveryAsk asks asker about c, within the connection's monthly checks
// (the hosted model's are the hosted service's own, counted under ""), and
// checks the answer. Anything that fails is ask_person.
func (s *Server) recoveryAsk(ctx context.Context, db RecoveryStore, asker RecoveryAsker, repo, conn string, cfg config.Config, c recovery.Case) (string, recovery.Checked) {
	person := recovery.Checked{Action: recovery.AskPerson, Sure: recovery.SureLow}
	countKey := conn
	if countKey == "" {
		countKey = "hosted:" + strings.ToLower(ownerOf(repo))
	}
	ok, err := db.CountModelCheck(ctx, countKey, cfg.RecoveryChecksAMonth(), s.Now())
	if err != nil || !ok {
		person.Refused = "the month's checks are used up"
		return "", person
	}
	raw, err := asker.Ask(ctx, repo, conn, recovery.Instructions, c.Render())
	if err != nil {
		s.Log.Info("recovery: the helper didn't answer; telling with the rules' words", "repo", repo, "err", err)
		person.Refused = "the helper didn't answer"
		return "", person
	}
	return raw, recovery.Check(c, raw)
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

// recoveryTriedWords names, in plain words, the actions saved as tried
// (facts.Tried) on things still stuck: a target among the stuck items,
// the findings, or this check's targets. Sorted, at most recoveryTriedMax.
func recoveryTriedWords(facts recovery.Facts, targets map[string]string) []string {
	stuck := map[string]bool{}
	for _, it := range facts.Items {
		stuck[it.Ref] = true
	}
	for _, x := range facts.Findings {
		stuck[x.Ref] = true
	}
	for _, t := range facts.SetAside {
		stuck[t] = true
	}
	for t := range targets {
		stuck[t] = true
	}
	var out []string
	for k := range facts.Tried {
		parts := strings.SplitN(k, "|", 3)
		if len(parts) < 2 || parts[1] == "" || !stuck[parts[1]] {
			continue
		}
		if w := recoveryActionWords(recovery.Action(parts[0]), parts[1]); w != "" {
			out = append(out, w)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > recoveryTriedMax {
		out = out[:recoveryTriedMax]
	}
	return out
}

// recoveryTriedMax caps the tried actions a held line names.
const recoveryTriedMax = 3

// recoveryActionWords is safe action a on target in plain words, as done.
func recoveryActionWords(a recovery.Action, target string) string {
	switch a {
	case recovery.HandOutAgain:
		return "handed " + target + " out again"
	case recovery.PauseConnection:
		return "paused " + target
	case recovery.UpdateBranch:
		return "brought " + target + " up to date"
	case recovery.RunAgain:
		return "ran " + target + "'s checks again"
	case recovery.EndClaim:
		return "ended the claim on " + target
	case recovery.StartFixer:
		return "started a fixer for " + target
	case recovery.RecheckMerge:
		return "checked the merge of " + target + " again"
	}
	return ""
}

// recoveryAbandonAfter is how long a check by helper may stay open before
// it counts as abandoned: a little over the longest it can take.
func recoveryAbandonAfter(helper string) time.Duration {
	if helper == string(recovery.HelperAgent) {
		return recoveryAgentAbandon
	}
	return 2 * recoveryTimeout
}
