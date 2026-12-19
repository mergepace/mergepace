package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Recovery by the organization's own agent (docs/design/recovery/README.md,
// "Your own agent"; #171). A recovery start is a start in the recovery
// role through the connection the repository picked; whichever way its
// run signs in (a waiting worker, a CI job's identity token, a person's
// connector session) it gets a recovery start key, which allows only
// start_info and recovery_answer. start_info links the start to its check
// and gives the recovery text and the case: nothing else.

// RecoveryLinks links a recovery start to its check and reads the case
// (store.DB).
type RecoveryLinks interface {
	LinkRecoveryStart(ctx context.Context, repo string, id int64, startID string) (store.RecoveryCheck, error)
}

// errRecoveryKey: the recovery start's key couldn't be made (the
// repository's code host and ID aren't known, or no keys are kept).
var errRecoveryKey = errors.New("the recovery start's key couldn't be made")

// errRecoveryCheckEnded answers start_info for a recovery start whose
// check is no longer waiting for it: no case is given.
var errRecoveryCheckEnded = &startInfoErr{http.StatusGone, "This recovery check has ended, or another run works it out: Mergepace isn't waiting for an answer from this start. Stop."}

// recoveryStartKey makes the start key of recovery start st, registered
// as made: never a worker's or a CI job's own role key. r names the
// repository; a code host or ID it leaves out is read from st's
// connection, then from the code host. With neither, no key (fail
// closed).
func (s *Server) recoveryStartKey(ctx context.Context, r agenttoken.Repo, st launcher.Start) (string, agenttoken.Claims, error) {
	if st.Role != launcher.RoleRecovery || s.Tokens == nil || s.Issued == nil {
		return "", agenttoken.Claims{}, errRecoveryKey
	}
	r.Name = st.Repo
	if r.Host == "" || r.ID == "" {
		if l, ok := s.recoveryLauncher(ctx, st.Repo, st.LauncherID); ok && l.Host != "" && l.RepoID != "" {
			r.Host, r.ID = l.Host, l.RepoID
		} else {
			r.Host, r.ID = s.CurrentRepoID(ctx, st.Repo)
		}
	}
	tok, c, err := s.Tokens.MakeRecoveryStart(r, st.LauncherID, st.ID, s.Now())
	if err == nil {
		err = s.Issued.Add(c, s.Now())
	}
	if err != nil {
		return "", agenttoken.Claims{}, err
	}
	return tok, c, nil
}

// recoveryWorkerRepo is the repository st is on as worker key w names it.
func recoveryWorkerRepo(w agenttoken.Claims, repo string) agenttoken.Repo {
	r := agenttoken.Repo{Name: repo}
	for i, name := range w.Repos {
		if strings.EqualFold(name, repo) && i < len(w.RepoIDs) {
			r.Host, r.ID = w.Host, w.RepoIDs[i]
		}
	}
	return r
}

// recoveryStartInfo is start_info's answer for recovery start st, which
// its caller holds now (bound): the start is linked to its check, and the
// answer is the recovery text and the case. No decisions, data, logs or
// review text. Through the connector (login set) the answer also gives
// the recovery key, once: only it can answer.
func (s *Server) recoveryStartInfo(ctx context.Context, st launcher.Start, ans startInfoAnswer, login string) (startInfoAnswer, error) {
	id, ok := dispatch.RecoveryCheckOf(st.Task)
	links, has := s.Recovery.Store.(RecoveryLinks)
	if !ok || !has {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	c, err := links.LinkRecoveryStart(ctx, st.Repo, id, st.ID)
	if errors.Is(err, store.ErrRecoveryNotOpen) {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	if err != nil {
		s.Log.Warn("start_info: linking a recovery start", "repo", st.Repo, "start", st.ID, "err", err)
		return startInfoAnswer{}, errStartsOff
	}
	if !c.Answered.IsZero() {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	text := prompts.Recovery(st.Repo)
	sum := sha256.Sum256([]byte(text))
	ans.RoleText, ans.RoleTextVersion = text, hex.EncodeToString(sum[:6])
	ans.Why = startWhy{Rule: string(dispatch.RuleRecovery)}
	ans.RecoveryCase = c.Case
	if login != "" {
		key, why, err := s.recoveryConnectorKey(ctx, st)
		if key == "" {
			// Why there's none, said and logged; never the key.
			attrs := []any{"repo", st.Repo, "start", st.ID, "launcher", st.LauncherID, "reason", why}
			if err != nil {
				attrs = append(attrs, "err", err)
			}
			s.Log.Warn("start_info: a recovery start's run gets no recovery key", attrs...)
			ans.RecoveryKeyMissing = why
			return ans, nil
		}
		ans.RecoveryKey = key
	}
	return ans, nil
}

// keyMissingNoRecoveryKeys: this server keeps no keys to give.
const keyMissingNoRecoveryKeys = "this server can't make recovery keys"

// recoveryKeyOnceID is the record that keeps start st to one recovery key
// given through the connector.
func recoveryKeyOnceID(st launcher.Start) string {
	return "recovery-key:" + strings.ToLower(st.Repo) + "/" + st.ID
}

// recoveryConnectorKey is the recovery key of start st for the run that
// took it through a person's connector session, once per start on every
// server copy (the one-key-per-start record CI sign-in uses). Only the
// start's owner gets it: the caller's account must be the account st's
// connection runs as (runs_as, read now), as for a reviewer's approval
// key (reviewerApprovalKey), so another writer who names the start gets
// none and doesn't use up the start's one key. The run keeps that
// person's own rights for every other tool; only the answer is bound to
// this key. With no key, it returns "" and why (a keyMissing reason) and
// the error behind it, if any. The key is never logged.
func (s *Server) recoveryConnectorKey(ctx context.Context, st launcher.Start) (key, why string, err error) {
	u := mcpUser(ctx)
	if u == nil || u.ID <= 0 {
		return "", keyMissingNoAccount, nil
	}
	_, once := s.ciDeps()
	if once == nil || s.Tokens == nil || s.Issued == nil {
		return "", keyMissingNoRecoveryKeys, nil
	}
	l, found, err := s.findLauncher(ctx, st.Repo, st.LauncherID)
	if err != nil {
		return "", keyMissingLauncherUnread, err
	}
	if !found {
		return "", keyMissingLauncherGone, nil
	}
	if strings.TrimSpace(l.RunsAs) == "" {
		return "", keyMissingNoRunsAs, nil
	}
	switch acct := s.launcherAccount(ctx, l); {
	case acct == runsAsUnread && s.gitHubHeld(st.Repo):
		return "", keyMissingGitHubLimit, nil
	case acct == runsAsUnread:
		return "", keyMissingAccountUnread, nil
	case acct == runsAsDisputed:
		return "", keyMissingAccountDisputed, nil
	case acct <= 0:
		return "", keyMissingAccountGone, nil
	case acct != u.ID:
		return "", keyMissingOtherAccount, nil
	}
	now := s.Now()
	ok, err := once.UseCIToken(ctx, recoveryKeyOnceID(st), st.Repo, st.ID, now.Add(agenttoken.RecoveryLifetime), now)
	if err != nil {
		return "", keyMissingNotRecorded, err
	}
	if !ok {
		return "", keyMissingGivenAlready, nil
	}
	tok, _, err := s.recoveryStartKey(ctx, agenttoken.Repo{}, st)
	if err != nil {
		return "", keyMissingNotMade, err
	}
	return tok, "", nil
}

// RecoveryCases keeps the case an agent check gives its start
// (store.DB).
type RecoveryCases interface {
	SaveRecoveryCase(ctx context.Context, id int64, caseText string) error
}

// askRecoveryStart hands ask to the next dispatcher run on repo
// (takeRecoveryStart), as fixer asks are, and asks for that run now. The
// repository's agent check is remembered as waiting on this copy, so it
// is followed up even once nothing is stuck.
func (s *Server) askRecoveryStart(repo string, ask dispatch.RecoveryAsk) {
	m := s.recoveryMemory()
	m.mu.Lock()
	m.starts.Put(strings.ToLower(repo), ask)
	m.agents.Put(strings.ToLower(repo), true)
	m.mu.Unlock()
	s.Launch.kick(repo)
}

// takeRecoveryStart returns repo's recovery start ask, if any, and
// forgets it: one dispatcher run reads it, so a start that fails or is
// held isn't tried again for the same check.
func (s *Server) takeRecoveryStart(repo string) *dispatch.RecoveryAsk {
	m := s.recoveryMemory()
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo)
	ask, ok := m.starts.Get(key)
	if !ok {
		return nil
	}
	m.starts.Delete(key)
	return &ask
}

// agentWaits says whether this copy opened an agent check on repo that
// isn't closed yet (m.mu held).
func (m *recoveryMem) agentWaits(repo string) bool {
	_, ok := m.agents.Get(strings.ToLower(repo))
	return ok
}

// recoveryAgentEnded forgets repo's waiting agent check on this copy.
func (s *Server) recoveryAgentEnded(repo string) {
	m := s.recoveryMemory()
	m.mu.Lock()
	m.agents.Delete(strings.ToLower(repo))
	m.mu.Unlock()
}

// recoveryAgentAsk is a just-opened check id of the organization's own
// agent: its case is saved for start_info, and one start through
// connection conn is asked of the next dispatcher run. A connection that
// can't start one now (paused, gone, broken, a connector session with no
// runs_as account, or starts paused on the repository) closes the check at
// once as ask_person: no start. The check counts against the connection's
// monthly checks, as a model's does (recoveryAsk); with the month's used
// up, a person is told with the rules' words, and nothing is started.
func (s *Server) recoveryAgentAsk(ctx context.Context, repo string, cfg config.Config, id int64, conn string, c recovery.Case, key string, tried []recovery.Candidate) error {
	why := s.recoveryAgentConnWhy(ctx, repo, conn, id)
	if why == "" && !s.recoveryCountConn(ctx, conn, cfg) {
		why = recoveryMonthUsed
	}
	cases, ok := s.Recovery.Store.(RecoveryCases)
	if why == "" && !ok {
		why = "this server can't keep the case for the agent"
	}
	if why == "" {
		if err := cases.SaveRecoveryCase(ctx, id, c.Render()); err != nil {
			s.Log.Warn("recovery: saving the agent's case", "repo", repo, "err", err)
			why = "the case couldn't be saved for the agent"
		}
	}
	if why != "" {
		return s.recoveryAgentPerson(ctx, repo, id, key, why, tried)
	}
	s.askRecoveryStart(repo, dispatch.RecoveryAsk{CheckID: id, Launcher: conn})
	s.Log.Info("recovery: asked for the agent's start", "repo", repo, "check", id)
	return nil
}

// recoveryMonthUsed is why a check isn't asked of a helper: the
// connection's checks for the month are used up (as recoveryAsk says).
const recoveryMonthUsed = "the month's checks are used up"

// recoveryCountConn counts one check against connection conn's monthly
// checks (the repository's recovery checks_a_month, counted per
// connection as recoveryAsk does for a model's), and says whether it fits.
// None allowed, or a count that can't be made, doesn't fit (fail closed).
func (s *Server) recoveryCountConn(ctx context.Context, conn string, cfg config.Config) bool {
	perMonth := cfg.RecoveryChecksAMonth()
	if perMonth <= 0 || conn == "" {
		return false
	}
	ok, err := s.Recovery.Store.CountModelCheck(ctx, conn, perMonth, s.Now())
	if err != nil {
		s.Log.Warn("recovery: counting the agent's check", "connection", conn, "err", err)
		return false
	}
	return ok
}

// recoveryAgentFollow follows up last, the open check of the
// organization's own agent, with fresh facts: its answer is checked
// against a case built from them (recovery.Check: a target no longer
// stuck is refused) and decided on like a model's; no answer within
// agenttoken.RecoveryLifetime, or its connection paused, gone or held,
// closes it as ask_person. Otherwise it keeps waiting.
func (s *Server) recoveryAgentFollow(ctx context.Context, repo string, cfg config.Config, last store.RecoveryCheck, facts recovery.Facts, refs recoveryRefs, findings []watchdog.Finding) error {
	now := facts.Now
	key := recovery.StuckKey(facts)
	// An answer saved after the run's key ended counts as none: it came
	// too late to be acted on.
	answered := !last.Answered.IsZero() && last.Answered.Sub(last.Opened) < agenttoken.RecoveryLifetime
	switch {
	case answered && key == "":
		s.recoveryAgentEnded(repo)
		return s.recoveryEnd(ctx, last.ID, store.RecoveryEnd{Answer: last.Answer, Decision: "none", Result: "nothing is stuck any more"})
	case answered:
		s.recoveryAgentEnded(repo)
		acts := s.recoveryHistory(ctx, repo, cfg, &facts)
		c := recovery.BuildCase(facts)
		return s.recoveryDecide(ctx, repo, cfg, recoveryOutcome{id: last.ID, helper: string(recovery.HelperAgent), name: s.recoveryAgentName(ctx, repo, last.Connection),
			key: key, raw: last.Answer, ans: recovery.Check(c, last.Answer), c: c, tried: recoveryAlreadyTried(facts)}, facts, refs, findings, acts)
	case now.Sub(last.Opened) >= agenttoken.RecoveryLifetime:
		return s.recoveryAgentPersonFresh(ctx, repo, cfg, last.ID, facts, "no answer in time")
	}
	if why := s.recoveryAgentConnWhy(ctx, repo, last.Connection, last.ID); why != "" {
		return s.recoveryAgentPersonFresh(ctx, repo, cfg, last.ID, facts, why)
	}
	return nil
}

// recoveryAgentPersonFresh closes agent check id as ask_person for why,
// with the tries read fresh.
func (s *Server) recoveryAgentPersonFresh(ctx context.Context, repo string, cfg config.Config, id int64, facts recovery.Facts, why string) error {
	s.recoveryHistory(ctx, repo, cfg, &facts)
	return s.recoveryAgentPerson(ctx, repo, id, recovery.StuckKey(facts), why, recoveryAlreadyTried(facts))
}

// recoveryAgentPerson closes agent check id as ask_person, saying why: the
// rules' own words tell people (the watchdog's Needs-you lines), with
// what was already tried when anything was.
func (s *Server) recoveryAgentPerson(ctx context.Context, repo string, id int64, key, why string, tried []recovery.Candidate) error {
	s.recoveryAgentEnded(repo)
	line := ""
	if len(tried) > 0 && key != "" {
		line = recoveryToldLine(recoveryRulesName, "", "", tried)
		s.recoveryRemember(repo, recoveryTold{key: key, line: line, at: s.Now()})
	}
	s.Log.Info("recovery: the agent check tells a person", "repo", repo, "check", id, "why", why)
	return s.recoveryEnd(ctx, id, store.RecoveryEnd{Action: string(recovery.AskPerson), Sure: string(recovery.SureLow), Decision: "tell", Result: why, Told: line})
}

// recoveryEnd closes check id; one closed already (another copy) is fine.
func (s *Server) recoveryEnd(ctx context.Context, id int64, end store.RecoveryEnd) error {
	err := s.Recovery.Store.CloseRecoveryCheck(ctx, id, end, s.Now())
	if errors.Is(err, store.ErrRecoveryNotOpen) {
		return nil
	}
	return err
}

// recoveryAgentConnWhy is why connection conn can't start check id's
// recovery start now, in Mergepace's own words; "" when nothing says so.
// From saved data only: starts paused on the repository, the connection
// gone, paused or broken, or the dispatcher's hold for this check's start
// (the day's starts used up, its hourly limit, quiet hours).
func (s *Server) recoveryAgentConnWhy(ctx context.Context, repo, conn string, id int64) string {
	if s.StartsPausedWhy(repo) != "" {
		return "starts are paused on " + repo
	}
	l, ok := s.recoveryLauncher(ctx, repo, conn)
	switch {
	case !ok:
		return "its connection is gone"
	case l.Paused:
		return "its connection is paused"
	case l.Broken != "":
		return "its connection is broken"
	case !launcher.SingleRoleKind(l.Kind) && strings.TrimSpace(l.RunsAs) == "":
		// Its run comes through a person's connector session, and only
		// the runs_as account's session gets the recovery key: with none,
		// nobody could answer (recoveryConnectorKey).
		return "its connection has no runs_as account, so its run can't answer"
	}
	if s.Launch.Held != nil {
		for _, h := range s.Launch.Held(repo) {
			if h.Code == dispatch.HoldRecoveryStart && h.Task == dispatch.RecoveryTask(id) {
				return h.Why
			}
		}
	}
	return ""
}

// recoveryAgentName is what people see the agent called: its
// connection's kind ("<kind> agent"), or "your agent".
func (s *Server) recoveryAgentName(ctx context.Context, repo, conn string) string {
	l, ok := s.recoveryLauncher(ctx, repo, conn)
	if !ok {
		return "your agent"
	}
	return cmpOr(s.kindTitle(l.Kind), l.Kind) + " agent"
}
