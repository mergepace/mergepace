package web

// "Stop this run" (#1020, trust design section 4): each running agent on the
// Agents page that is a run Mergepace started has it. Pressing it saves the
// stop on the start (StartStopper), so every later call of that run, through
// the API or the connector, is refused with "stopped by a person" on every
// server copy: a call under an agent name ending in the start's ID, in any
// repository the caller reaches (a connector session or the shared key may
// reach several; a key limited to one repository learns only of stops
// there, #4240, and a connector session only of stops in repositories its
// account reaches, #4282), and any call with the start's own start key,
// whatever name it gives (its start key is cancelled that way, at once).
// Only the claims held under that run's agent name are given back, never
// other claims of the same key or account, and the launcher's own stop is
// called where its kind has one (launcher.Stopper). Pausing an agent stops
// new starts; this stops the current one. Docs: docs/launchers/README.md.

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// StartStopper is a LauncherStore that saves and reads "Stop this run"
// (*store.DB is one, through the server's launcherDB): StopStart saves a
// person's stop on a start (the first stop stays) and returns its launcher
// and run ID; StartStopped says whether repo's start was stopped,
// StartStoppedAnywhere whether a start with that ID was stopped in any
// repository, and StartStoppedRepos which repositories it was stopped in
// (at most most of them, in name order). With a store that isn't one, the
// Agents page offers no stop and no call is refused as stopped.
type StartStopper interface {
	StopStart(ctx context.Context, repo, startID string, at time.Time, by string, byID int64) (store.StartStop, bool, error)
	StartStopped(ctx context.Context, repo, startID string) (bool, error)
	StartStoppedAnywhere(ctx context.Context, startID string) (bool, error)
	StartStoppedRepos(ctx context.Context, startID string, most int) ([]string, error)
}

// The answers about a stopped run.
const (
	// msgRunStopped refuses every call of a stopped run.
	msgRunStopped = "Stopped by a person: someone stopped this run on Agents in Mergepace, so Mergepace answers none of its calls. " +
		"End the run now; its claims were given back."
	// msgStopUnread refuses a call of a run whose stop can't be read: it
	// may have been stopped (fail closed, for that run's calls only).
	msgStopUnread = "Mergepace couldn't read whether this run was stopped, so it answers none of its calls. Try again in 1 minute."
)

// Limits of "Stop this run".
const (
	// stoppedMemoMax is how many stopped starts (all repositories) each
	// server copy remembers, so their calls are refused without reading the
	// database. Past it the memory starts over; the database still has
	// every stop.
	stoppedMemoMax = 10000
	// stoppedReposMax is how many repositories a start with one ID is read
	// as stopped in, for a connector session's call (runStoppedReached).
	// Start IDs are random, so one is the most there ever is; past it the
	// call is refused as one whose stop can't be read (fail closed).
	stoppedReposMax = 20
	// stopReadWait bounds reading whether a run was stopped, for one call.
	stopReadWait = 5 * time.Second
	// stopPlatformWait bounds the launcher's own stop (launcher.Stopper),
	// reading its launcher included.
	stopPlatformWait = 10 * time.Second
)

// stoppedMemo is the stopped starts a server copy remembers: by repository
// and start ID (for start keys), and by start ID alone (for agent names,
// whatever repository they call in). A stop never ends, so only stops are
// remembered; a start not stopped is read again on each call, so a stop
// made on another copy counts at once.
type stoppedMemo struct {
	mu   sync.Mutex
	keys map[string]bool // callInKey(repo, start ID)
	ids  map[string]bool // start ID
}

func (s *Server) stoppedMemo() *stoppedMemo {
	return s.per.stopped.get(func() *stoppedMemo { return &stoppedMemo{} })
}

func (m *stoppedMemo) has(repo, startID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[callInKey(repo, strings.ToLower(startID))]
}

func (m *stoppedMemo) hasID(startID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ids[strings.ToLower(startID)]
}

// add remembers repo's start startID as stopped; repo "" remembers only
// that some start with that ID was.
func (m *stoppedMemo) add(repo, startID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil || len(m.keys)+len(m.ids) >= stoppedMemoMax {
		m.keys, m.ids = map[string]bool{}, map[string]bool{}
	}
	id := strings.ToLower(startID)
	m.ids[id] = true
	if repo != "" {
		m.keys[callInKey(repo, id)] = true
	}
}

// startStopper is the launcher store's StartStopper, nil when it has none.
func (s *Server) startStopper() StartStopper {
	if s.Launch.Store == nil {
		return nil
	}
	ss, _ := s.Launch.Store.(StartStopper)
	return ss
}

// runStopped reports whether a person stopped repo's start startID. An
// error means it can't be told: the caller refuses that run's call.
func (s *Server) runStopped(ctx context.Context, repo, startID string) (bool, error) {
	ss := s.startStopper()
	if ss == nil || repo == "" || startID == "" {
		return false, nil
	}
	m := s.stoppedMemo()
	if m.has(repo, startID) {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, stopReadWait)
	defer cancel()
	stopped, err := ss.StartStopped(ctx, repo, startID)
	if err != nil {
		s.Log.Warn("reading whether a run was stopped", "repo", repo, "start", startID, "err", err)
		return false, err
	}
	if stopped {
		m.add(repo, startID)
	}
	return stopped, nil
}

// runStoppedAnywhere reports whether a person stopped a start with ID
// startID in any repository: the run an agent name ending in startID
// belongs to, wherever it calls in. An error means it can't be told: the
// caller refuses that run's call.
func (s *Server) runStoppedAnywhere(ctx context.Context, startID string) (bool, error) {
	ss := s.startStopper()
	if ss == nil || startID == "" {
		return false, nil
	}
	m := s.stoppedMemo()
	if m.hasID(startID) {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, stopReadWait)
	defer cancel()
	stopped, err := ss.StartStoppedAnywhere(ctx, startID)
	if err != nil {
		s.Log.Warn("reading whether a run was stopped", "start", startID, "err", err)
		return false, err
	}
	if stopped {
		m.add("", startID)
	}
	return stopped, nil
}

// stoppedRefusal is the refusal of a call in repo under agent, or with a
// start key for repo's start keyStart ("" for any other caller): its HTTP
// status and words, or 0 when the call may go on. Only a name that ends in
// a start ID (launcher.StartIDFromAgent) or a start key can be a stopped
// run's. A name is refused when a start with its ID was stopped in a
// repository the caller reaches (nameStopped), so a stopped run can't go
// on in another one its key or connector session reaches; a start key,
// when its own start was stopped. A stop that can't be read refuses only
// that run's call.
func (s *Server) stoppedRefusal(ctx context.Context, repo, agent, keyStart string) (int, string) {
	checks := []func() (bool, error){}
	if keyStart != "" {
		checks = append(checks, func() (bool, error) { return s.runStopped(ctx, repo, keyStart) })
	}
	if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent)); ok {
		checks = append(checks, func() (bool, error) { return s.nameStopped(ctx, repo, id) })
	}
	for _, check := range checks {
		stopped, err := check()
		if err != nil {
			return http.StatusServiceUnavailable, msgStopUnread
		}
		if stopped {
			return http.StatusForbidden, msgRunStopped
		}
	}
	return 0, ""
}

// nameStopped reports whether a person stopped the run an agent name
// ending in startID belongs to, for a call in repo, in the repositories
// the caller reaches (#4240, #4282): an access key limited to one
// repository (its scope, every key but the server's shared one) is told
// only about a start stopped there, and a connector session only about a
// start stopped in a repository its account reaches (runStoppedReached),
// so a start stopped in a repository it can't reach answers like one
// never stopped. The server's shared key, which reaches every repository,
// is told about a start stopped in any of them (runStoppedAnywhere).
func (s *Server) nameStopped(ctx context.Context, repo, startID string) (bool, error) {
	if sc, _ := ctx.Value(scopeKey{}).(string); sc != "" {
		return s.runStopped(ctx, sc, startID)
	}
	if u := mcpUser(ctx); u != nil {
		return s.runStoppedReached(ctx, u, repo, startID)
	}
	return s.runStoppedAnywhere(ctx, startID)
}

// errReachUnread is runStoppedReached's error when it can't tell whether
// the connector session's account reaches a repository a start with that
// ID was stopped in: the call is refused as one whose stop can't be read
// (fail closed).
var errReachUnread = errors.New("can't read whether the account reaches the repository the start was stopped in")

// runStoppedReached reports whether a person stopped a start with ID
// startID in a repository the connector session's account u reaches: repo
// itself, the call's repository (its tool checked the account's access to
// it first), or another one the account may see, by the same access check
// as the connector's other tools (need), with its kept answers. The
// stopped repositories are read from the store (one read); the access
// check runs only for a start stopped in another repository, so a call of
// a run never stopped asks the code host nothing new. An error means it
// can't be told (the stop or the access can't be read, or there are more
// stopped repositories than stoppedReposMax): the caller refuses that
// run's call.
func (s *Server) runStoppedReached(ctx context.Context, u *oauth.User, repo, startID string) (bool, error) {
	ss := s.startStopper()
	if ss == nil || startID == "" {
		return false, nil
	}
	m := s.stoppedMemo()
	if repo != "" && m.has(repo, startID) {
		return true, nil
	}
	rctx, cancel := context.WithTimeout(ctx, stopReadWait)
	repos, err := ss.StartStoppedRepos(rctx, startID, stoppedReposMax+1)
	cancel()
	if err != nil {
		s.Log.Warn("reading whether a run was stopped", "start", startID, "err", err)
		return false, err
	}
	if len(repos) > stoppedReposMax {
		s.Log.Warn("reading whether a run was stopped: too many repositories", "start", startID, "repos", len(repos))
		return false, errReachUnread
	}
	others := repos[:0:0]
	for _, r := range repos {
		m.add(r, startID)
		if repo != "" && strings.EqualFold(r, repo) {
			return true, nil
		}
		others = append(others, r)
	}
	unread := false
	who := access.Who{Login: u.Login, AccountID: u.ID}
	for _, r := range others {
		ok, why := s.accessCheck().Can(ctx, who, access.See, access.Repo(r))
		if ok {
			return true, nil
		}
		if why.Reason == access.NotAnswered {
			s.Log.Warn("reading whether a run was stopped: access check", "repo", r, "start", startID, "err", why.Err)
			unread = true
		}
	}
	if unread {
		return false, errReachUnread
	}
	return false, nil
}

// mayAskStop reports whether an API call in repo under agent is one the
// request's key may make: repo is in its scope (inScope) and the name is
// one it may use (agentOwnerOK). Only such calls are checked for a stopped
// run (apiStopped); any other is refused by its handler with the scope or
// owner refusal, the same for a stopped run and one that isn't, so a key
// can't learn whether a run it can't reach was stopped (#2722). A start
// key's own start is checked for every call it makes (auth).
func mayAskStop(r *http.Request, repo, agent string) bool {
	if sc := scope(r); sc != "" && !strings.EqualFold(sc, strings.TrimSpace(repo)) {
		return false
	}
	return agentOwnerOK(r, strings.TrimSpace(agent))
}

// apiStopped answers an API call in repo under agent that is a stopped
// run's (stoppedRefusal) and reports false; true lets the call go on. A
// start key's own start is checked once for every call it makes (auth).
func (s *Server) apiStopped(w http.ResponseWriter, r *http.Request, repo, agent string) bool {
	return s.writeStopped(w, r, repo, agent, "")
}

// writeStopped answers a call stoppedRefusal refuses and reports false;
// otherwise it writes nothing and reports true.
func (s *Server) writeStopped(w http.ResponseWriter, r *http.Request, repo, agent, keyStart string) bool {
	code, msg := s.stoppedRefusal(r.Context(), repo, agent, keyStart)
	if code == 0 {
		return true
	}
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	writeErr(w, code, msg)
	return false
}

// stoppedAfterSave looks again after a claim was saved for a call that had
// passed its stop check before: a stop saved in between has already read
// the run's claims (releaseRunClaims) and would leave this one until it
// ran out, as the stopped run can't renew or give it back. When the run
// was stopped (or that can't be read: fail closed), the claim is given
// back and the refusal is returned (code 0 when the call may go on).
func (s *Server) stoppedAfterSave(ctx context.Context, repo, agent string, res route.Result) (int, string) {
	if res.Status != route.Assigned || res.Lease == nil || s.Router == nil || s.Router.Leases == nil {
		return 0, ""
	}
	if _, _, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent)); !ok {
		return 0, ""
	}
	code, msg := s.stoppedRefusal(ctx, repo, agent, "")
	if code == 0 {
		return 0, ""
	}
	if err := s.Router.Leases.Release(res.Lease.ID); err != nil && !errors.Is(err, lease.ErrNotFound) {
		s.Log.Warn("giving back a claim saved as its run was stopped", "repo", repo, "err", err)
	}
	s.afterRelease(repo)
	return code, msg
}

// stoppedAfterSaveAPI is stoppedAfterSave for an API call: it answers the
// refusal and reports false, or writes nothing and reports true.
func (s *Server) stoppedAfterSaveAPI(w http.ResponseWriter, r *http.Request, repo, agent string, res route.Result) bool {
	code, msg := s.stoppedAfterSave(r.Context(), repo, agent, res)
	if code == 0 {
		return true
	}
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	writeErr(w, code, msg)
	return false
}

// mcpStopped is the connector's refusal of a stopped run's call
// (stoppedRefusal), nil when the call may go on.
func (s *Server) mcpStopped(ctx context.Context, repo, agent string) error {
	if code, msg := s.stoppedRefusal(ctx, repo, agent, ""); code != 0 {
		return &mcp.UserError{Msg: msg}
	}
	return nil
}

// stopRunRoutes adds "Stop this run" on the Agents page.
func (s *Server) stopRunRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/agents/stop-run", s.ui(s.stopRunPage))
}

// stoppedNotice is the Agents page's note after "Stop this run".
const stoppedNotice = "The run was stopped: Mergepace refuses its next call, and its task is back on the list. Its connection can still start new runs; pause the agent to stop those."

// stopRunPage is POST /r/{owner}/{name}/agents/stop-run, with the form
// field "start" (the run's start ID): people with write access to the
// repository (asked fresh from GitHub, as pausing an agent is) stop that
// run (stopRun), then go back to the Agents page. Read-only people get 403
// and nothing changes. Keys can't: this is a page form.
func (s *Server) stopRunPage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Stop a run on Agents.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	startID := strings.ToLower(strings.TrimSpace(r.PostFormValue("start")))
	if !validStartID(startID) {
		http.Error(w, "Pick the run to stop from the list on Agents, then try again.", http.StatusUnprocessableEntity)
		return
	}
	// The row the run is on, found before the stop takes the run off it.
	name := ""
	if isHX(r) {
		if sl, ok := s.agentSlotData(r, repo, func(a agentRow) bool { return a.StopStart == startID || slices.Contains(a.MoreStarts, startID) }); ok {
			name = sl.Row.Name
		}
	}
	match := func(a agentRow) bool { return name != "" && a.Name == name }
	may, login, problem := s.pageAccess(r.Context(), r, repo, true)
	switch {
	case problem != "":
		s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.rowFail(w, r, repo, match, "Only people with write access to "+repo+" can stop its agents' runs. Ask someone who has it.", http.StatusForbidden)
		return
	}
	var byID int64
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			byID = u.ID
		}
	}
	if err := s.stopRun(r.Context(), repo, startID, login, byID); err != nil {
		s.rowPauseErr(w, r, repo, match, err)
		return
	}
	if s.rowDone(w, r, repo, match, stoppedNotice, "stopped=1") {
		return
	}
	if p, ok := taskBackPath(r, repo); ok { // pressed on the task's page
		http.Redirect(w, r, p+"?stopped=1", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, repoPath(repo)+"/agents?stopped=1", http.StatusSeeOther)
}

// stopRun stops repo's run startID for the person login (byID their
// account ID; "" and 0 without sign-in). In this order:
//  1. the stop is saved on the start (StartStopper.StopStart), and from
//     then on every call of the run is refused (stoppedRefusal); the run
//     no longer counts as running;
//  2. the claims held under that run's agent name (ending in startID) are
//     given back, and only those (when they can't be, the answer says to
//     press it again; the rest goes on);
//  3. the stop is recorded (run_stopped) once, by its first press;
//  4. the launcher's own stop is called where its kind has one
//     (launcher.Stopper), once; its failure is only logged, as the run's
//     calls are already refused.
//
// Pressing it again on a stopped run gives back any claim still held
// under its name (one a call took just before the stop) and changes
// nothing else. Its errors are pauseErr, in words for the page.
func (s *Server) stopRun(ctx context.Context, repo, startID, login string, byID int64) error {
	startID = strings.ToLower(strings.TrimSpace(startID))
	ss := s.startStopper()
	if ss == nil {
		return &pauseErr{http.StatusServiceUnavailable, "This server keeps no record of the runs it starts, so it can't stop one. Whoever runs it sets up the database."}
	}
	now := s.Now().UTC()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callInTimeout)
	defer cancel()
	stop, found, err := ss.StopStart(sctx, repo, startID, now, login, byID)
	if err != nil {
		s.Log.Warn("stopping a run", "repo", repo, "start", startID, "err", err)
		return &pauseErr{http.StatusServiceUnavailable, tryAgainText("Couldn't save the stop", "Nothing was stopped")}
	}
	if !found {
		return &pauseErr{http.StatusNotFound, "Mergepace has no run with that start ID in " + repo + ". Reload Agents and pick the run again."}
	}
	s.stoppedMemo().add(repo, startID)
	released := s.releaseRunClaims(repo, startID, now)
	if released != nil {
		s.Log.Warn("giving back a stopped run's claims", "repo", repo, "start", startID, "err", released)
	}
	if stop.First {
		s.Events.Add(events.Event{Repo: repo, Kind: events.RunStopped, Agent: pagePauseBy(login), Detail: startID, Launcher: stop.LauncherID})
		// The platform's own stop runs behind the answer: the person
		// waits on no other service, and the run is already refused.
		bg := context.WithoutCancel(ctx)
		s.goBackground("stop a run on its platform", func() { s.stopOnPlatform(bg, repo, startID, stop) })
	}
	// The run no longer counts as running: the dispatcher may start
	// another for its work.
	s.Launch.kick(repo)
	if released != nil {
		return &pauseErr{http.StatusServiceUnavailable, "Couldn't give back the run's files. The run is stopped: Mergepace refuses its next call. Press Stop this run again in 1 minute."}
	}
	return nil
}

// releaseRunClaims gives back repo's claims held under an agent name that
// ends in startID, read fresh, and only those: other claims of the same
// key or account stay.
func (s *Server) releaseRunClaims(repo, startID string, now time.Time) error {
	if s.Router == nil || s.Router.Leases == nil {
		return nil
	}
	active, err := s.Router.Leases.ReadActive(repo, now)
	if err != nil {
		return err
	}
	released := false
	for _, l := range active {
		if _, id, ok := launcher.StartIDFromAgent(l.Agent); !ok || !strings.EqualFold(id, startID) {
			continue
		}
		err := s.Router.Leases.Release(l.ID)
		if err != nil && !errors.Is(err, lease.ErrNotFound) {
			return err
		}
		released = true
	}
	if released {
		s.afterRelease(repo)
	}
	return nil
}

// releaseCancelledClaims gives back the claims held by a cancelled access
// key (any repository when repo is "", else only repo's), and, when
// accountID is more than 0, by that person's own connector sessions (a
// deleted account). It reads the claims fresh, leaves every other claim
// alone, and reports how many it gave back, so a cancelled key or a deleted
// account doesn't keep files busy until its claims run out (#3065). It
// goes through the same release as releaseRunClaims.
func (s *Server) releaseCancelledClaims(repo string, accountID int64) (int, error) {
	if s.Router == nil || s.Router.Leases == nil {
		return 0, nil
	}
	now := s.Now()
	var active []lease.Lease
	var err error
	if repo == "" {
		active, err = s.Router.Leases.ReadAll(now)
	} else {
		active, err = s.Router.Leases.ReadActive(repo, now)
	}
	if err != nil {
		return 0, err
	}
	n := 0
	repos := map[string]bool{}
	var first error
	for _, l := range active {
		if !s.holderCancelled(l.Holder, accountID) {
			continue
		}
		if err := s.Router.Leases.Release(l.ID); err != nil && !errors.Is(err, lease.ErrNotFound) {
			first = cmp.Or(first, err)
			continue
		}
		n++
		repos[l.Repo] = true
	}
	for r := range repos {
		s.afterRelease(r)
		s.Launch.kick(r)
	}
	return n, first
}

// giveBackClaims is releaseCancelledClaims for a page's notice: the
// sentence saying how many claims were given back ("" for none). When they
// couldn't be read or given back it logs, and says to try again, as claims
// left would keep files busy.
func (s *Server) giveBackClaims(repo string, accountID int64, doing string) string {
	text, _ := s.giveBackClaimsOK(repo, accountID, doing)
	return text
}

// giveBackClaimsOK is giveBackClaims that also says whether it worked.
func (s *Server) giveBackClaimsOK(repo string, accountID int64, doing string) (string, bool) {
	n, err := s.releaseCancelledClaims(repo, accountID)
	if err != nil {
		s.Log.Warn("giving back claims after "+doing, "err", err)
		return " Its files couldn't be given back: they are freed by themselves, or press Cancel again in 1 minute.", false
	}
	return claimsText(n), true
}

// holderCancelled reports whether h is a key that is cancelled, or the
// connector sessions of accountID (when more than 0). A key this server
// doesn't know counts as working: its claims stay.
func (s *Server) holderCancelled(h string, accountID int64) bool {
	if accountID > 0 && h == lease.AccountHolder(accountID) {
		return true
	}
	nonce, ok := strings.CutPrefix(h, "token:")
	if !ok || nonce == "" || s.Issued == nil {
		return false
	}
	t, found := s.Issued.Get(nonce)
	return found && !t.Cancelled.IsZero()
}

// claimsText is the sentence part saying how many claims were given back:
// "" for none.
func claimsText(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return " Its 1 claim on files was given back."
	}
	return " " + strconv.Itoa(n) + " claims on files were given back."
}

// stopOnPlatform calls the launcher's own stop for a stopped run, when its
// kind has one (launcher.Stopper). Its failure is logged, never shown with
// the launcher's secret or the platform's answer.
func (s *Server) stopOnPlatform(ctx context.Context, repo, startID string, stop store.StartStop) {
	if stop.LauncherID == "" || s.Launch.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, stopPlatformWait)
	defer cancel()
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("stopping a run: reading its launcher", "repo", repo, "start", startID, "err", err)
		return
	}
	for _, l := range ls {
		if l.ID != stop.LauncherID {
			continue
		}
		kind, ok := s.Launch.kindFor(l.Kind)
		if !ok {
			return
		}
		stopper, ok := kind.(launcher.Stopper)
		if !ok {
			return // the platform has no stop: the refused calls are the stop
		}
		var secret string
		if s.Launch.Sealer != nil && len(l.Sealed) > 0 {
			secret, err = s.Launch.Sealer.OpenContext(ctx, l.ID, l.Sealed)
			if err != nil {
				s.Log.Warn("stopping a run: opening its launcher's secret", "repo", repo, "launcher", l.ID, "start", startID)
				return
			}
		}
		if err := stopper.Stop(ctx, l, secret, startID, stop.RunID); err != nil {
			s.Log.Warn("stopping a run on its platform", "repo", repo, "launcher", l.ID, "start", startID, "err", err)
		}
		return
	}
}
