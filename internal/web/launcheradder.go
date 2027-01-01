package web

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/notify"
)

// agentStopped is why nothing starts on the agent named name, in words that
// follow "stopped: ", "" while it may start: whoever runs the server turned
// it off for everyone (internal/agentswitch).
func agentStopped(ctx context.Context, s *Server, name string) string {
	title := name
	if a, ok := agentpkg.For(name); ok {
		title = a.Spec().Title
	}
	return s.Launch.Agents.Stopped(ctx, name, title)
}

// kindAgent is the agent every launcher of kind starts, "" when it isn't
// always the same one.
func kindAgent(s *Server, kind string) string {
	if k, ok := s.Launch.kindFor(kind); ok {
		if a, ok := k.(launcher.AgentKind); ok {
			return a.Agent()
		}
	}
	return ""
}

// agentsStopped adds to gone (may be nil) each of launchers that isn't in it
// and whose agent is turned off, with the hold's words.
func agentsStopped(ctx context.Context, s *Server, launchers []launcher.Launcher, gone map[string]string) map[string]string {
	for _, l := range launchers {
		if gone[l.ID] != "" {
			continue
		}
		if why := agentStopped(ctx, s, kindAgent(s, string(l.Kind))); why != "" {
			if gone == nil {
				gone = map[string]string{}
			}
			gone[l.ID] = "stopped: " + why
		}
	}
	return gone
}

// LaunchersStopped is dispatch.Runner.AddersGone for s: the launchers that
// start nothing because their adder is gone (AddersGone) or their agent is
// turned off on this server.
func LaunchersStopped(s *Server) func(context.Context, string, []launcher.Launcher) map[string]string {
	return func(ctx context.Context, repo string, launchers []launcher.Launcher) map[string]string {
		return agentsStopped(ctx, s, launchers, s.AddersGone(ctx, repo, launchers))
	}
}

// AddersGone is dispatch.Runner.AddersGone (#5313, trust design §9 "A
// person leaving"): each of repo's launchers whose adder
// (launcher.Launcher.CreatedBy, by account ID in CreatedByID) no longer has
// write access to repo, with the hold's words; one whose adder's access
// can't be read now starts nothing either (fail closed), and the next run
// asks again. A launcher with no person recorded as its adder (CreatedBy
// empty, or a name that isn't a login: the server-wide access key, a
// worker that waited, someone on the pages without sign-in) isn't named:
// it keeps working as before. A launcher saved before adders' IDs were
// kept (CreatedByID 0) is checked by its login once: the account that
// answer names, when it may write, is kept as its adder (keepAdderID,
// #5342), and from then on only that ID counts.
//
// The access is the permission answer Mergepace already keeps (in memory,
// and saved in the database until the code host's member, membership, team
// or organization webhook drops it, accessEvent), so while nothing changes
// a run makes no GitHub call; the launchers of one adder make one read. The
// launchers' sealed secrets are never opened here.
func (s *Server) AddersGone(ctx context.Context, repo string, launchers []launcher.Launcher) map[string]string {
	type adder struct {
		login string
		id    int64
	}
	answers := map[adder]adderCheck{}
	// The accounts already kept for each login on these launchers: a login
	// read now as another account changed hands meanwhile.
	known := map[string][]int64{}
	for _, l := range launchers {
		login := strings.ToLower(strings.TrimSpace(l.CreatedBy))
		if l.CreatedByID > 0 {
			known[login] = append(known[login], l.CreatedByID)
		}
		if runsAs := strings.ToLower(strings.TrimSpace(l.RunsAs)); runsAs != "" && l.RunsAsID > 0 {
			known[runsAs] = append(known[runsAs], l.RunsAsID)
		}
	}
	var out map[string]string
	for _, l := range launchers {
		login := strings.TrimSpace(l.CreatedBy)
		if !validOwner(login) {
			continue
		}
		id := l.CreatedByID
		if id == 0 {
			id = s.keptAdderID(l.ID, login)
		}
		a := adder{strings.ToLower(login), id}
		ans, asked := answers[a]
		if !asked {
			ans = s.adderAccess(ctx, repo, login, id)
			if ans.err != nil {
				s.Log.Warn("dispatch: couldn't check whether a connection's adder still has write access; it starts nothing this run", "repo", repo, "launcher", l.ID, "err", ans.err)
			}
			answers[a] = ans
		}
		writes := ans.writes
		if id == 0 && writes {
			if slices.ContainsFunc(known[a.login], func(k int64) bool { return k != ans.account }) {
				// Another launcher keeps another account for this login:
				// it changed hands (fail closed, nothing kept).
				s.Log.Warn("dispatch: a connection's adder login belongs to another account than one kept for it; it starts nothing", "repo", repo, "launcher", l.ID)
				writes = false
			} else {
				// Read by login: from now on this launcher's adder is
				// that account, checked by its ID alone.
				writes = s.keepAdderID(ctx, l, login, ans.account)
			}
		}
		why := ""
		switch {
		case ans.err != nil:
			why = "stopped: couldn't check whether " + login + ", who added it, still has write access"
		case !writes:
			why = "stopped: " + login + ", who added it, no longer has write access to " + repo
		}
		if why != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[l.ID] = why
		}
	}
	return out
}

// adderCheck is adderAccess's answer: whether the adder may write, the
// account the answer is about (for an adder with no ID kept) and the error
// that kept it from being read.
type adderCheck struct {
	writes  bool
	account int64
	err     error
}

// adderAccess says whether login (account id; 0 when no ID is kept for a
// launcher saved before adders' IDs were kept) may write to repo, from the
// kept permission answer (permissionWithID, not fresh). With an ID, an
// answer about another account (the login renamed and taken) is no access.
// Without one, the answer is about whichever account holds login now,
// named in account; an answer that names no account is no access (fail
// closed). That answer is saved under the account's ID, so the next run,
// which checks by that ID (keepAdderID), reads nothing new.
func (s *Server) adderAccess(ctx context.Context, repo, login string, id int64) adderCheck {
	if s.App == nil {
		// No App: the code host's answer, kept for permTTL (as writeAccess).
		perm, got, err := s.hostAccount(ctx, repo, login)
		if err != nil {
			return adderCheck{err: err}
		}
		return adderCheck{writes: notify.Writes(perm) && got > 0 && (id == 0 || got == id), account: got}
	}
	if id > 0 {
		perm, _, err := s.permissionWithID(ctx, login, id, repo, false, false)
		return adderCheck{writes: err == nil && notify.Writes(perm), account: id, err: err}
	}
	at := s.Now()
	perm, got, err := s.permissionWithID(ctx, login, 0, repo, false, true)
	if err != nil {
		return adderCheck{err: err}
	}
	if got <= 0 {
		return adderCheck{}
	}
	// The answer is about account got: kept under its ID, read before any
	// drop that follows (at), so a webhook after it still wins.
	s.saveAccessFact(ctx, factPerm, repo, permKey(login, got, repo, false), perm+"|"+strconv.FormatInt(got, 10), at)
	return adderCheck{writes: notify.Writes(perm), account: got}
}

// AdderIDSetter is a LauncherStore that keeps the account ID of the person
// who added a launcher saved before adders' IDs were kept
// (store.DB.SetLauncherAdderID, #5342): only while it has none and was
// still added by that login, and, when runsAsToo, as its runs_as account
// too while it runs as that login with none kept. *store.DB is one.
// Without it, the ID is kept in this server copy's memory only.
type AdderIDSetter interface {
	SetLauncherAdderID(ctx context.Context, id, login string, accountID int64, runsAsToo bool) (bool, error)
}

// adderIDMemo is the adders' account IDs one server copy kept
// (keepAdderID), by launcher ID and login, for a store that couldn't save
// them: at most adderIDMax, the one used longest ago going first (#3508).
type adderIDMemo struct {
	mu  sync.Mutex
	ids *listcache.LRU[string, int64]
}

// newAdderIDMemo is a memo of at most max IDs; the keys are logins, so
// there is one group.
func newAdderIDMemo(max int) *adderIDMemo {
	return &adderIDMemo{ids: listcache.NewLRU[string, int64](max, max, nil)}
}

// get is the ID kept under key, or 0; it counts as a use.
func (m *adderIDMemo) get(key string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, _ := m.ids.Get(key)
	return id
}

// keep keeps account under key unless one is kept already (a read counts
// as a use); when full, the one used longest ago goes.
func (m *adderIDMemo) keep(key string, account int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, _ := m.ids.Get(key); id == 0 {
		m.ids.Put(key, account)
	}
}

const adderIDMax = 10000

func adderIDMemoKey(launcherID, login string) string {
	return launcherID + "\x00" + strings.ToLower(login)
}

// keptAdderID is the account ID this server copy kept for launcher
// launcherID's adder login (keepAdderID), or 0.
func (s *Server) keptAdderID(launcherID, login string) int64 {
	m := s.per.adderIDs.peek()
	if m == nil {
		return 0
	}
	return m.get(adderIDMemoKey(launcherID, login))
}

// keepAdderID makes account, which holds login now and may write, the
// adder of launcher l, saved before adders' IDs were kept: on the launcher
// (AdderIDSetter), and as its runs_as account too when it runs as the same
// login with none kept yet, so from then on the adder is checked by that
// ID alone and the login passing to someone else stops the launcher. It
// reports whether the launcher may go on: not when the login has already
// changed hands (the launcher's runs_as account for the same login, or an
// account its runs called in as, is another one), and then nothing is
// kept (fail closed).
func (s *Server) keepAdderID(ctx context.Context, l launcher.Launcher, login string, account int64) bool {
	runsAsToo := false
	if strings.EqualFold(strings.TrimSpace(l.RunsAs), login) {
		switch other, err := s.startsKeepOtherAccount(ctx, l, account); {
		case l.RunsAsID > 0 && l.RunsAsID != account, err == nil && other:
			s.Log.Warn("dispatch: a connection's adder login belongs to another account than the one it runs as; it starts nothing", "repo", l.Repo, "launcher", l.ID)
			return false
		case err == nil:
			runsAsToo = l.RunsAsID == 0
		}
		// Starts that can't be checked: only the adder's ID is kept; the
		// runs_as account keeps its own check (launcherAccount).
	}
	if st, ok := s.Launch.Store.(AdderIDSetter); ok {
		if _, err := st.SetLauncherAdderID(ctx, l.ID, login, account, runsAsToo); err != nil && !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("dispatch: saving a connection's adder account", "repo", l.Repo, "launcher", l.ID, "err", err)
		}
	}
	s.per.adderIDs.get(func() *adderIDMemo { return newAdderIDMemo(adderIDMax) }).keep(adderIDMemoKey(l.ID, login), account)
	return true
}
