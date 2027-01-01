package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// makerWrites asks GitHub now (not the cache) whether c's maker still has
// write access to repo; a refusal, or a question GitHub didn't answer, is
// written to w.
func (s *Server) makerWrites(w http.ResponseWriter, r *http.Request, repo string, c agenttoken.Claims) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	ok, err := s.hasWrite(ctx, repo, c.By, c.ID)
	if err != nil {
		s.Log.Warn("approve: maker's access", "repo", repo, "err", err)
		writeErr(w, http.StatusBadGateway, "Couldn't check with GitHub whether this access key's maker still has write access. Try again in a minute.")
		return false
	}
	if !ok {
		writeErr(w, http.StatusForbidden, fmt.Sprintf("%s made this access key and no longer has write access to %s, so it can't approve. Ask someone with write access to make a new access key.", c.By, repo))
		return false
	}
	return true
}

// hasWrite asks GitHub now (not the cache) whether the account login, with
// account ID id, has write access to repo. A login now held by another
// account (renamed and taken) has none. Callers check first that the app
// is installed on repo (the API's token check does): this asks only about
// the account.
func (s *Server) hasWrite(ctx context.Context, repo, login string, id int64) (bool, error) {
	if strings.TrimSpace(login) == "" || id == 0 {
		return false, nil
	}
	if perm, elsewhere, err := roleElsewhere(ctx, s.Router, repo, id); elsewhere {
		return err == nil && (perm == "admin" || perm == "write"), err
	}
	owner, name, _ := strings.Cut(repo, "/")
	perm, got, err := s.GitHub.Permission(ctx, owner, name, login)
	if err != nil {
		return false, err
	}
	return got == id && (perm == "admin" || perm == "maintain" || perm == "write"), nil
}

// roleUse is what a call does, for its start's role.
type roleUse int

const (
	useTake    roleUse = iota // next_task, claim_task, renew_claim
	useApprove                // approve_pr
)

// errStartUnread: the start's role couldn't be read, so the call is
// refused (fail closed).
var errStartUnread = &approveError{"Mergepace couldn't read which role this run was started for, so it does nothing for it now. Try again in a minute."}

// Limits of the role lookups kept in memory.
const (
	// startRolesMax bounds the starts whose role is remembered (all
	// repositories); past it the least recently used of the biggest organization goes.
	startRolesMax = 10000
	// startMissTTL is how long a start ID Mergepace doesn't know is
	// remembered as unknown (it may be recorded a moment later).
	startMissTTL = time.Minute
	// startTTL is how long a known start is remembered before it is read
	// again: its role and launcher never change, but its result can (a
	// pending start that failed is no longer open).
	startTTL = time.Minute
	// multiRoleTTL is how long a repository's launchers with several roles
	// are remembered; multiRoleMax bounds the repositories remembered (evicted the same way).
	multiRoleTTL = time.Minute
	multiRoleMax = 1000
)

// startRole is what is remembered of one start.
type startRole struct {
	found    bool
	role     launcher.Role
	launcher string          // the launcher that made it
	made     time.Time       // launcher.Start.At
	pr       int             // launcher.Start.PR: the pull request it was started for, 0 when none
	result   launcher.Result // launcher.Start.Result
	kind     string          // launcher.Start.Kind: the kind of reviewer it was made for, "" for the general one
	at       time.Time       // when it was read
}

// open is launcher.Start.Open for the remembered start.
func (r startRole) open(now time.Time) bool {
	return launcher.Start{At: r.made, Result: r.result}.Open(now)
}

// multiRoleSet is one repository's launchers with several roles and whom
// their runs use (launcher.Launcher.RunsAs, RunsAsID), sorted by launcher
// ID. One account may run several (say, one per tier).
type multiRoleSet struct {
	launchers []multiRoleRun
	at        time.Time
}

// multiRoleRun is one launcher of a multiRoleSet.
type multiRoleRun struct {
	id    string // launcher ID
	login string // RunsAs, lower case
	accID int64  // RunsAsID, 0 when the launcher keeps none; runsAsUnread or runsAsDisputed while its account can't be told
	multi bool   // the launcher has several roles
}

// find is the IDs (sorted) of the launchers whose runs use the connector
// session of login, account id (0 when unknown): by account when the
// launcher keeps one (#796), so a renamed login stays bound and whoever
// takes the old login isn't; by login for launchers saved before. A
// caller whose account ID isn't known matches by login, which is
// stricter (fail closed). A launcher whose account can't be read or is
// disputed (accID below 0) matches by login: matching only restricts
// the caller, so that is the stricter answer.
func (set multiRoleSet) find(login string, id int64) []string {
	return set.match(login, id, true)
}

// all is find over every launcher of the set, not only those with
// several roles: the launchers whose starts are that account's own (#4132).
// A launcher whose account can't be read or is disputed is nobody's
// until it is read: its starts would count as the caller's own, which
// is looser, so it matches no one (fail closed, #4613).
func (set multiRoleSet) all(login string, id int64) []string {
	return set.match(login, id, false)
}

// match is find (restrict, true: launchers with several roles only, an
// unread or disputed one by login) or all (false: every launcher, an
// unread or disputed one never).
func (set multiRoleSet) match(login string, id int64, restrict bool) []string {
	k := strings.ToLower(login)
	var ids []string
	for _, l := range set.launchers {
		if restrict && !l.multi {
			continue
		}
		acc := l.accID
		if acc < 0 {
			if !restrict {
				continue
			}
			acc = 0
		}
		if (id != 0 && acc == id) || (l.login == k && (id == 0 || acc == 0)) {
			ids = append(ids, l.id)
		}
	}
	return ids
}

// roleMemo is the remembered roles of one server.
// Each cache evicts per organization (listcache.LRU), so one organization
// filling it never makes another's entries be read again (#3508).
type roleMemo struct {
	mu     sync.Mutex
	starts *listcache.LRU[string, startRole]    // callInKey(repo, start ID); made on first use
	multi  *listcache.LRU[string, multiRoleSet] // lower-case repo; made on first use
}

// startCache is the remembered starts, made on first use.
func (m *roleMemo) startCache() *listcache.LRU[string, startRole] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.starts == nil {
		m.starts = listcache.NewLRU[string, startRole](startRolesMax, startRolesMax, roleMemoOwner)
	}
	return m.starts
}

// multiCache is the remembered launcher sets, made on first use.
func (m *roleMemo) multiCache() *listcache.LRU[string, multiRoleSet] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.multi == nil {
		m.multi = listcache.NewLRU[string, multiRoleSet](multiRoleMax, multiRoleMax, roleMemoOwner)
	}
	return m.multi
}

// roleMemoOwner is the group of a key (a lower-case repository, alone or
// followed by a space and a start ID): its owner, the part before "/".
func roleMemoOwner(k string) string {
	repo, _, _ := strings.Cut(k, " ")
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

func (s *Server) roleMemo() *roleMemo {
	return s.per.roleMemo.get(func() *roleMemo { return &roleMemo{} })
}

// StartReader is a LauncherStore that reads and binds single starts
// (*store.DB is one): Start reads one, StartsByID finds a start ID in any
// repository, BindStart binds a start to its first asker (start_info)
// while its worker key holder is still the one read (heldBy, #2203),
// StartClaimed says whether any agent name ending in a start ID ever took a
// claim in a repository (the saved event log).
// With a store that isn't, roles are read from the recent starts and
// start_info is off.
type StartReader interface {
	Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error)
	StartsByID(ctx context.Context, startID string, n int) ([]launcher.Start, error)
	BindStart(ctx context.Context, repo, startID, holder, heldBy string) (bool, error)
	StartClaimed(ctx context.Context, repo, startID string) (bool, error)
}

// startOf reads repo's start id, remembering its role.
func (s *Server) startOf(ctx context.Context, repo, id string) (startRole, error) {
	m, k, now := s.roleMemo(), callInKey(repo, id), s.Now()
	cache := m.startCache()
	got, ok := cache.Get(k)
	ttl := startMissTTL
	if got.found {
		ttl = startTTL
	}
	if ok && now.Sub(got.at) < ttl && !now.Before(got.at) {
		return got, nil
	}
	// At any age, as a call-in reads it (callInStart, #1841).
	st, found, err := s.callInStart(ctx, repo, id, now)
	if err != nil {
		return startRole{}, err
	}
	got = startRole{found: found, role: st.Role, launcher: st.LauncherID, made: st.At, pr: st.PR, result: st.Result, kind: st.Kind, at: now}
	cache.Put(k, got)
	return got, nil
}

// multiRoleLaunchers are the IDs (sorted) of repo's launchers with
// several roles whose runs use the connector sessions of login, account
// id (0 when unknown; multiRoleSet.find); none when there are none.
func (s *Server) multiRoleLaunchers(ctx context.Context, repo, login string, id int64) ([]string, error) {
	set, err := s.launcherSet(ctx, repo, login, id)
	return set.find(login, id), err
}

// accountLaunchers are the IDs (sorted) of all repo's launchers, of one
// role or several, whose runs use the connector sessions of login,
// account id: a start made by any of them is that connector's own (#4132).
func (s *Server) accountLaunchers(ctx context.Context, repo, login string, id int64) ([]string, error) {
	set, err := s.launcherSet(ctx, repo, login, id)
	return set.all(login, id), err
}

// launcherSet is repo's launchers that run as an account, remembered for
// multiRoleTTL.
func (s *Server) launcherSet(ctx context.Context, repo, login string, id int64) (multiRoleSet, error) {
	if login == "" && id == 0 {
		return multiRoleSet{}, nil
	}
	m, k, now := s.roleMemo(), strings.ToLower(repo), s.Now()
	cache := m.multiCache()
	set, ok := cache.Get(k)
	if !ok || now.Sub(set.at) >= multiRoleTTL || now.Before(set.at) {
		ls, err := s.startLaunchers(ctx, repo)
		if err != nil {
			return multiRoleSet{}, err
		}
		set = multiRoleSet{at: now}
		for _, l := range ls {
			if l.RunsAs != "" {
				// Saved without an account ID: read it (#909). While it
				// can't be read, or is disputed, it stays below 0:
				// find matches it by login, all never (match).
				set.launchers = append(set.launchers, multiRoleRun{id: l.ID, login: strings.ToLower(l.RunsAs), accID: s.launcherAccount(ctx, l), multi: l.MultiRole()})
			}
		}
		slices.SortFunc(set.launchers, func(a, b multiRoleRun) int { return strings.Compare(a.id, b.id) })
		cache.Put(k, set)
	}
	return set, nil
}

// LevelLaunchersReader is a LauncherStore that knows the launchers in
// force for a repository, those set at its organization or project
// included (store.DB.LaunchersInForce): the ones the dispatcher starts
// agents through. *store.DB is one. With a store that isn't, only the
// repository's own launchers are read.
type LevelLaunchersReader interface {
	LaunchersInForce(ctx context.Context, r store.LauncherRepo) ([]launcher.Launcher, error)
}

// startLaunchers is the launchers whose starts the start check
// (multiRoleStartRefusal) knows for repo: the repository's own, and those
// set at its organization or project that are in force for it, which the
// dispatcher starts agents through (#4558). Without the latter, a start
// made by an organization's launcher that runs as the caller looked like
// another account's whenever the caller also ran a launcher with several
// roles in the repository, and every tool that checks a start refused it.
// The levels' list is first asked for without the repository's IDs, and
// with them only when the store needs them; an error (the IDs can't be
// read, so which launchers serve the repository can't be told) refuses
// the call (fail closed, errStartUnread).
func (s *Server) startLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	return s.launchersOf(ctx, repo, true)
}

// launchersOf is startLaunchers; with readID false it never asks the code
// host for the repository's ID, so levels that can't be told from saved
// data are an error (ErrLauncherLevelsUnknown).
func (s *Server) launchersOf(ctx context.Context, repo string, readID bool) ([]launcher.Launcher, error) {
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return nil, err
	}
	lr, ok := s.Launch.Store.(LevelLaunchersReader)
	if !ok {
		return ls, nil
	}
	r := store.LauncherRepo{Name: repo}
	inForce, err := lr.LaunchersInForce(ctx, r)
	if readID && errors.Is(err, store.ErrLauncherLevelsUnknown) {
		if r.Host, r.RepoID = s.CurrentRepoID(ctx, repo); r.RepoID != "" {
			inForce, err = lr.LaunchersInForce(ctx, r)
		}
	}
	if err != nil {
		return nil, err
	}
	for _, l := range inForce {
		// The repository's own are read above, in force or not: a start
		// of its own launcher stays its account's.
		if l.Shared() && !slices.ContainsFunc(ls, func(o launcher.Launcher) bool { return o.ID == l.ID }) {
			ls = append(ls, l)
		}
	}
	return ls, nil
}

// multiRoleNames is "launcher l-1", or "launchers l-1 and l-2" for several.
func multiRoleNames(ids []string) string {
	if len(ids) == 1 {
		return "launcher " + ids[0]
	}
	return "launchers " + strings.Join(ids[:len(ids)-1], ", ") + " and " + ids[len(ids)-1]
}

// roleRefusal says why agent may not do use in repo, or "" when it may.
// startID is the start the request's key was made for ("" for other
// keys and the connector); otherwise the start ID at the end of agent
// counts. login is the connector session's login ("" through the API);
// its account ID is the session's own (mcpUser) when the logins agree,
// else unknown, which matches launchers by login (stricter). A
// start or launchers that can't be read refuse (errStartUnread). Without
// the launcher store there are no starts, and nothing is refused.
func (s *Server) roleRefusal(ctx context.Context, repo, agent, startID, login string, use roleUse) (string, error) {
	if s.Launch.Store == nil {
		return "", nil
	}
	var accountID int64
	if u := mcpUser(ctx); u != nil && login != "" && strings.EqualFold(u.Login, login) {
		accountID = u.ID
	}
	id := startID
	if id == "" {
		_, id, _ = launcher.StartIDFromAgent(strings.TrimSpace(agent))
	}
	if id != "" {
		st, err := s.startOf(ctx, repo, id)
		if err != nil {
			s.Log.Warn("reading a start's role", "repo", repo, "start", id, "err", err)
			return "", errStartUnread
		}
		if st.found {
			switch {
			case use == useTake && st.role != launcher.RoleBuilder:
				return fmt.Sprintf("This run was started as %s (start %s), so it can't take tasks: only builder runs do. Do the work its start asked for, or stop.", aRole(st.role), id), nil
			case use == useApprove && st.role != launcher.RoleReviewer:
				return fmt.Sprintf("This run was started as %s (start %s), so it can't approve pull requests: only reviewer runs do. Stop; Mergepace starts a reviewer.", aRole(st.role), id), nil
			case use == useApprove && st.kind != "":
				// One kind of reviewer (#1234): only a needed kind still in
				// force approves; an advice-only one comments.
				if msg, err := s.kindApproveRefusal(ctx, repo, st.kind, id); msg != "" || err != nil {
					return msg, err
				}
			}
			return s.multiRoleStartRefusal(ctx, repo, id, login, accountID, st, use)
		}
	}
	lids, err := s.multiRoleLaunchers(ctx, repo, login, accountID)
	if err != nil {
		s.Log.Warn("reading launchers for a role check", "repo", repo, "err", err)
		return "", errStartUnread
	}
	if len(lids) == 0 {
		return "", nil
	}
	what := "take tasks"
	if use == useApprove {
		what = "approve pull requests"
	}
	which := "which starts"
	if len(lids) > 1 {
		which = "which start"
	}
	msg := fmt.Sprintf("%s's connector runs %s, %s several roles, so a call from it can %s only with its start's ID at the end of the agent name (e.g. builder-1-s-7f3c01a9b2). Use the start ID from the message that started the run; with none, stop.", login, multiRoleNames(lids), which, what)
	if use == useApprove {
		// A hand-guided session never approves (#5719).
		return msg, nil
	}
	return s.handGuidedRefusal(ctx, repo, agent, login, accountID, msg), nil
}

// handGuidedRefusal answers a call with no start ID from login's
// connector, which runs a launcher with several roles, that takes tasks
// or reports checks (#5719): "" when agent is login/person, or
// login/person- and a label (a person's own chat working by hand,
// route.HandGuided), and the account (accountID, 0 when the session's
// isn't known) has write access to repo, asked of GitHub now (hasWrite);
// otherwise refusal, the multi-role refusal, with the next step. Access
// that can't be read refuses (fail closed). It never allows an approval:
// callers check that first.
func (s *Server) handGuidedRefusal(ctx context.Context, repo, agent, login string, accountID int64, refusal string) string {
	if login == "" {
		return refusal // through the API: only the connector has a person's own chat
	}
	if of, _, _ := strings.Cut(strings.TrimSpace(agent), "/"); !strings.EqualFold(of, login) || !route.HandGuided(agent) {
		return refusal + " If you are a person working from your own chat (no run started it), use the agent name " + route.PersonAgent + " instead, or " + route.PersonAgent + "- and a short label of letters, digits and hyphens (" + route.PersonAgent + "-task-1)."
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ok, err := s.hasWrite(ctx, repo, login, accountID)
	if err != nil {
		s.Log.Warn("hand-guided session: access check", "repo", repo, "err", err)
		return fmt.Sprintf("Mergepace couldn't check %s's access to %s with GitHub, so this chat can't work here as %s now. Try again in a minute, ask someone with write access, or start a run from Agents.", login, repo, route.PersonAgent)
	}
	if !ok {
		return fmt.Sprintf("%s has no write access to %s, so this chat can't work here as %s. Ask someone with write access, or start a run from Agents.", login, repo, route.PersonAgent)
	}
	return ""
}

// aRole is role with its article, e.g. "a builder", "an improver", "a QA
// tester", "a security reviewer", "a triage agent".
func aRole(role launcher.Role) string {
	switch role {
	case launcher.RoleQA:
		return "a QA tester"
	case launcher.RoleSecurity:
		return "a security reviewer"
	case launcher.RoleTriage:
		return "a triage agent"
	}
	if role != "" && strings.ContainsRune("aeiouAEIOU", rune(role[0])) {
		return "an " + string(role)
	}
	return "a " + string(role)
}

// multiRoleStartRefusal is roleRefusal for a call with a known start ID
// (st, already of the right role) from login, account accountID: when
// that account's connector runs
// a launcher with several roles, the start must be one of that launcher's,
// still open, and for an approval its run must never have taken a claim
// under any name. Otherwise any start ID listed in repo_status would do
// (#662).
func (s *Server) multiRoleStartRefusal(ctx context.Context, repo, id, login string, accountID int64, st startRole, use roleUse) (string, error) {
	lids, err := s.multiRoleLaunchers(ctx, repo, login, accountID)
	if err != nil {
		s.Log.Warn("reading launchers for a role check", "repo", repo, "err", err)
		return "", errStartUnread
	}
	if len(lids) == 0 {
		return "", nil
	}
	// The start may come from any launcher this account runs, of one role
	// or several: a single-role reviewer or builder launcher beside a
	// multi-role one is the same connector (#4132).
	own, err := s.accountLaunchers(ctx, repo, login, accountID)
	if err != nil {
		s.Log.Warn("reading launchers for a role check", "repo", repo, "err", err)
		return "", errStartUnread
	}
	if !slices.ContainsFunc(own, func(lid string) bool { return strings.EqualFold(st.launcher, lid) }) {
		return startNotOwnText(id, own, login), nil
	}
	if !st.open(s.Now()) {
		return fmt.Sprintf("Start %s is over (it failed, or was made more than %s ago), so it can't be used any more. Stop.", id, launcher.StartInfoWindow), nil
	}
	if use != useApprove {
		return "", nil
	}
	claimed, err := s.startClaimed(ctx, repo, id)
	if err != nil {
		s.Log.Warn("reading a start's claims", "repo", repo, "start", id, "err", err)
		return "", errStartUnread
	}
	if claimed {
		return fmt.Sprintf("A run with start %s took a task, so it can't approve pull requests. Stop; Mergepace starts a reviewer.", id), nil
	}
	return "", nil
}

// startNotOwnText is the refusal for start id, made by none of own, the
// launchers login's connector runs. Every tool that checks a start's
// launcher (next_task, claim_task, add_files, renew_claim, report_checks,
// approve_pr) answers with it (#4180). A run that did send the start ID
// from its message is told why and what to do: its launcher no longer
// runs as login, so it gives back its claim and stops, and a person fixes
// the launcher. With own empty (login's launchers are all ones whose
// account can't be read now or is disputed, #4613) it says no launcher
// is tied to login's account now.
func startNotOwnText(id string, own []string, login string) string {
	if len(own) == 0 {
		return fmt.Sprintf("Start %s wasn't made by a launcher that Mergepace can tie to %s's account now, so this run can't use it. "+
			"Mergepace can't read the account that launcher runs as from GitHub right now, or the login belonged to another account before: "+
			"give back any claim you hold (release_claim), stop, and ask an admin to check that launcher on Agents › Connections.",
			id, login)
	}
	return fmt.Sprintf("Start %s wasn't made by %s, which %s's connector runs, so this run can't use it. "+
		"Your agent name must end with the start ID from the message that started this run; with none, stop. "+
		"If it already does, the launcher that started this run doesn't run as %s now (it was removed or changed on Agents › Connections): "+
		"give back any claim you hold (release_claim), stop, and ask an admin to check that launcher.",
		id, multiRoleNames(own), login, login)
}

// startClaimed says whether any agent name ending in start ID id took a
// claim in repo: claims held now, recent events, and the saved event log
// (StartReader.StartClaimed). Without the saved log the answer is an
// error, never "no" (fail closed).
func (s *Server) startClaimed(ctx context.Context, repo, id string) (bool, error) {
	if s.startClaimedRecently(repo, id) {
		return true, nil
	}
	r, ok := s.Launch.Store.(StartReader)
	if !ok {
		return false, errNoHistory
	}
	return r.StartClaimed(ctx, repo, id)
}

// startClaimedRecently is startClaimed without the saved event log: claims
// held now and recent events.
func (s *Server) startClaimedRecently(repo, id string) bool {
	carries := func(agent string) bool {
		_, got, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent))
		return ok && strings.EqualFold(got, id)
	}
	if s.Router != nil {
		for _, l := range s.Router.Leases.Active(repo, s.Now()) {
			if carries(l.Agent) {
				return true
			}
		}
	}
	for _, e := range s.Events.Recent(repo, 2000) {
		if e.Kind == events.ClaimGranted && carries(e.Agent) {
			return true
		}
	}
	return false
}

// roleOK is roleRefusal for the API: it answers 403 (or 503 when the role
// can't be read) and reports false when the request may not do use.
func (s *Server) roleOK(w http.ResponseWriter, r *http.Request, repo, agent string, use roleUse) bool {
	startID := ""
	if c, ok := keyClaims(r); ok && c.Kind == agenttoken.KindStart {
		startID = c.Start
	}
	msg, err := s.roleRefusal(r.Context(), repo, agent, startID, "", use)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, errStartUnread.msg)
		return false
	}
	if msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return false
	}
	return true
}

// mcpRoleCheck is roleRefusal for the connector.
func (s *Server) mcpRoleCheck(ctx context.Context, repo, agent string, use roleUse) error {
	login := ""
	if u := mcpUser(ctx); u != nil {
		login = u.Login
	}
	msg, err := s.roleRefusal(ctx, repo, agent, "", login, use)
	if err != nil {
		return &mcp.UserError{Msg: errStartUnread.msg}
	}
	if msg != "" {
		return &mcp.UserError{Msg: msg}
	}
	return nil
}

// KindCantApprove is approve_pr's refusal to a reviewer started for an
// advice-only kind (docs/design/kinds/README.md, "Approving"): its answer
// goes through request_changes (#1514).
func KindCantApprove(kind, startID string) string {
	return fmt.Sprintf("This run reviews for %s only (start %s), and that review is advice only here: it can't approve. Send your findings with request_changes, then stop; the general reviewer approves.", kind, startID)
}

// KindGoneCantApprove is approve_pr's refusal to a reviewer started for a
// kind that is no longer on for repo.
func KindGoneCantApprove(kind, repo string) string {
	return fmt.Sprintf("This run was started for the %s reviewer, which is no longer on for %s, so it can't approve. Stop: there is nothing to review.", kind, repo)
}

// kindApproveRefusal says why a reviewer run started for kind (start id)
// can't approve in repo, or "" when it may: only a needed kind in force
// now approves (#1234). Kinds that can't be read refuse until they can
// (errStartUnread: try again), as an advice-only kind's approval would
// otherwise count. A Try the app run never approves (#1726), however its
// kind was saved: it is refused from the start's own kind, before the
// kinds are read, so a kind saved as needed or kinds that can't be read
// change nothing.
func (s *Server) kindApproveRefusal(ctx context.Context, repo, kind, id string) (string, error) {
	if reviewkinds.IsTryIt(kind) {
		return KindCantApprove(reviewkinds.TryItName, id), nil
	}
	kinds, err := kindReadsOf(ctx, s, repo).kinds(repo)
	if err != nil {
		s.Log.Warn("reading the kinds of reviewers for an approval", "repo", repo, "start", id, "err", err)
		return "", errStartUnread
	}
	k, ok := kindNamed(kinds, kind)
	switch {
	case !ok:
		return KindGoneCantApprove(kind, repo), nil
	case !k.Needed():
		return KindCantApprove(k.Name, id), nil
	}
	return "", nil
}

// kindNamed is the kind called name in kinds (case and spaces ignored), if
// it reviews.
func kindNamed(kinds []reviewkinds.Kind, name string) (reviewkinds.Kind, bool) {
	for _, k := range kinds {
		if approvals.SameKind(k.Name, name) && !k.NoReview {
			return k, true
		}
	}
	return reviewkinds.Kind{}, false
}

// approvalKind is the kind of reviewer an approval through b is given as
// (#1234): the kind of its run's own start, never what the agent sent. The
// start is a start key's own (b.start), else the one the agent name ends
// with (ns), which startNameRefusal has already held to the binding's
// account. A name with no start, or a start that isn't a reviewer's, gives
// the general reviewer (""). A start that can't be read refuses (fail
// closed: a kind's approval must never count as the general one's).
func (s *Server) approvalKind(ctx context.Context, repo string, b binding, ns *namedStart) (string, error) {
	var (
		st    launcher.Start
		found bool
		err   error
		id    string
	)
	switch {
	case !b.connector && b.start != "":
		id = b.start
		if ns != nil && strings.EqualFold(ns.id, id) {
			st, found, err = ns.read(ctx, s, repo)
		} else {
			st, found, err = s.readStart(ctx, repo, id)
		}
	case ns != nil && ns.id != "":
		id = ns.id
		st, found, err = ns.read(ctx, s, repo)
	default:
		return "", nil
	}
	if err != nil {
		return "", &approveError{fmt.Sprintf("Mergepace can't read start %s just now, so it can't tell which kind of reviewer this approval is. Try again in a minute.", id)}
	}
	if !found || st.Role != launcher.RoleReviewer {
		return "", nil
	}
	return strings.TrimSpace(st.Kind), nil
}
