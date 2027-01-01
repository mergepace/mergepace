package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	sharedToken = "shared-secret-token"
	fakeURL     = "https://hooks.example.com/start/trig_SECRETPART?x=1"
)

// fakeLaunchers is a LauncherStore in memory, keeping what SaveLauncher
// gets.
type fakeLaunchers struct {
	mu     sync.Mutex
	saved  map[string]launcher.Launcher
	starts []launcher.Start
	down   bool
	// beforeRoles, when set, runs at the start of SetLauncherRoles;
	// beforeChange at the start of ChangeLauncher.
	beforeRoles  func()
	beforeChange func()
	// loads counts LoadLaunchers calls (the API must not read every
	// repository's launchers); asked are the repositories RepoLaunchers was
	// asked for.
	loads int
	asked []string
	// clashes is how many of the next AddLauncher calls report that the ID
	// is already used; tried are the IDs AddLauncher was given.
	clashes int
	tried   []string
	// beforeAdd, if set, runs at the start of AddLauncher: another add
	// landing between the API's count and its insert.
	beforeAdd func()
}

// AddLauncher adds l unless its ID is used or its repository is full (as
// the store does), or reports a clash while clashes lasts.
func (f *fakeLaunchers) AddLauncher(ctx context.Context, l launcher.Launcher) error {
	if f.beforeAdd != nil {
		f.beforeAdd()
	}
	f.mu.Lock()
	f.tried = append(f.tried, l.ID)
	_, used := f.saved[l.ID]
	clash := used || f.clashes > 0
	if f.clashes > 0 {
		f.clashes--
	}
	n := 0
	for _, x := range f.saved {
		if strings.EqualFold(x.Repo, l.Repo) {
			n++
		}
	}
	f.mu.Unlock()
	if clash {
		return store.ErrLauncherIDTaken
	}
	if n >= maxRepoLaunchers {
		return store.ErrRepoLaunchersFull
	}
	return f.SaveLauncher(ctx, l)
}

// LastStarts is store.DB.LastStarts in memory.
func (f *fakeLaunchers) LastStarts(_ context.Context, repo, launcherID string, n int) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, ErrNoDatabase
	}
	var ss []launcher.Start
	for _, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && (launcherID == "" || s.LauncherID == launcherID) &&
			(!s.CalledIn.IsZero() || s.Result == launcher.ResultSent || s.Result == launcher.ResultPending) {
			ss = append(ss, s)
		}
	}
	slices.SortStableFunc(ss, func(a, b launcher.Start) int { return b.At.Compare(a.At) })
	count := map[string]int{}
	var out []launcher.Start
	for _, s := range ss {
		if count[s.LauncherID] < n {
			count[s.LauncherID]++
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeLaunchers) SaveLauncher(_ context.Context, l launcher.Launcher) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrNoDatabase
	}
	if l.Secret != "" {
		return errors.New("a plain secret reached the store")
	}
	if err := secret.CheckSealed(l.Sealed); err != nil {
		return err
	}
	f.saved[l.ID] = l
	return nil
}

func (f *fakeLaunchers) DeleteLauncher(_ context.Context, repo, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.saved[id]
	if !ok || !strings.EqualFold(l.Repo, repo) {
		return false, nil
	}
	delete(f.saved, id)
	return true, nil
}

func (f *fakeLaunchers) LoadLaunchers(context.Context) ([]launcher.Launcher, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	if f.down {
		return nil, ErrNoDatabase
	}
	var out []launcher.Launcher
	for _, l := range f.saved {
		out = append(out, l)
	}
	return out, nil
}

func (f *fakeLaunchers) RecentStarts(_ context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []launcher.Start
	for _, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && !s.At.Before(since) {
			out = append(out, s)
		}
	}
	return out, nil
}

// StartsKeepOtherAccount is store.DB's (StartAccountChecker): every start
// is read, not a capped list.
func (f *fakeLaunchers) StartsKeepOtherAccount(_ context.Context, repo, launcherID string, accountID int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	l, ok := f.saved[launcherID]
	if !ok || !strings.EqualFold(l.Repo, repo) {
		return false, nil
	}
	for _, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && s.LauncherID == launcherID && strings.EqualFold(s.MCPLogin, l.RunsAs) && s.MCPID != 0 && s.MCPID != accountID {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeLaunchers) RepoLaunchers(_ context.Context, repo string) ([]launcher.Launcher, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, repo)
	if f.down {
		return nil, ErrNoDatabase
	}
	var out []launcher.Launcher
	for _, l := range f.saved {
		if strings.EqualFold(l.Repo, repo) {
			out = append(out, l)
		}
	}
	return out, nil
}

// set changes one field of repo's launcher id, as the store's update-only
// calls do.
func (f *fakeLaunchers) set(repo, id string, change func(*launcher.Launcher)) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	l, ok := f.saved[id]
	if !ok || !strings.EqualFold(l.Repo, repo) {
		return false, nil
	}
	change(&l)
	f.saved[id] = l
	return true, nil
}

// SetLauncherBroken reports true only when it changed the reason, as the
// store does.
func (f *fakeLaunchers) SetLauncherBroken(_ context.Context, repo, id, reason string) (bool, error) {
	f.mu.Lock()
	l, ok := f.saved[id]
	f.mu.Unlock()
	if ok && strings.EqualFold(l.Repo, repo) && l.Broken == reason {
		return false, nil
	}
	return f.set(repo, id, func(l *launcher.Launcher) { l.Broken = reason })
}

func (f *fakeLaunchers) SetLauncherPaused(_ context.Context, repo, id string, paused bool) (bool, error) {
	return f.set(repo, id, func(l *launcher.Launcher) { l.Paused = paused })
}

func (f *fakeLaunchers) SetLauncherTier(_ context.Context, repo, id, tier string) (bool, error) {
	return f.set(repo, id, func(l *launcher.Launcher) { l.Tier = tier })
}

// SetLauncherRunsAs changes only a launcher that runs as no one, as the
// store does (#2908).
func (f *fakeLaunchers) SetLauncherRunsAs(_ context.Context, repo, id, login string, accountID int64) (bool, error) {
	f.mu.Lock()
	l, ok := f.saved[id]
	f.mu.Unlock()
	if ok && l.RunsAs != "" {
		return false, nil
	}
	return f.set(repo, id, func(l *launcher.Launcher) {
		l.RunsAs, l.RunsAsID, l.CreatedBy, l.CreatedByID = login, accountID, login, accountID
	})
}

// SetLauncherRoles changes only the roles, while the launcher still serves
// from, as the store does. hook, when set, runs first (a change landing
// between "Your team"'s read and its save).
func (f *fakeLaunchers) SetLauncherRoles(_ context.Context, repo, id string, from, to []launcher.Role) (bool, error) {
	if f.beforeRoles != nil {
		f.beforeRoles()
	}
	f.mu.Lock()
	l, ok := f.saved[id]
	f.mu.Unlock()
	if !ok || !strings.EqualFold(l.Repo, repo) || !slices.Equal(l.Serves(), from) {
		return false, nil
	}
	return f.set(repo, id, func(l *launcher.Launcher) { l.Roles = slices.Clone(to) })
}

// ChangeLauncher saves to only while the launcher is still as from says
// (its roles, tier, runs_as, address and, with a new secret, its secret),
// as the store does; a new runs_as makes By its maker, and a new address
// without a new secret is refused. beforeChange, when set, runs first (a
// change landing between the form's read and its save).
func (f *fakeLaunchers) ChangeLauncher(_ context.Context, repo, id string, from launcher.Launcher, to store.LauncherChange) (bool, error) {
	if f.beforeChange != nil {
		f.beforeChange()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	l, ok := f.saved[id]
	if !ok || !strings.EqualFold(l.Repo, repo) || !slices.Equal(l.Serves(), from.Serves()) || launcher.TierOf(l) != launcher.TierOf(from) ||
		!strings.EqualFold(l.RunsAs, from.RunsAs) || (to.Sealed != nil && !slices.Equal(l.Sealed, from.Sealed)) || l.URL != from.URL {
		return false, nil
	}
	if to.URL != "" && to.URL != l.URL {
		if to.Sealed == nil {
			return false, store.ErrAddressNeedsSecret
		}
		l.URL = to.URL
	}
	l.Role, l.Roles, l.Tier = to.Roles[0], nil, to.Tier
	if len(to.Roles) > 1 {
		l.Roles = slices.Clone(to.Roles)
	}
	if !strings.EqualFold(l.RunsAs, to.RunsAs) {
		l.RunsAsID, l.CreatedBy, l.CreatedByID = to.RunsAsID, to.By, to.ByID
	}
	l.RunsAs = to.RunsAs
	if to.Sealed != nil {
		l.Sealed = slices.Clone(to.Sealed)
	}
	f.saved[id] = l
	return true, nil
}

func (f *fakeLaunchers) StartTier(_ context.Context, repo, startID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == startID {
			if l, ok := f.saved[st.LauncherID]; ok {
				return launcher.TierOf(l), true, nil
			}
		}
	}
	return "", false, nil
}

func (f *fakeLaunchers) AddStart(_ context.Context, s launcher.Start) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return ErrNoDatabase
	}
	if err := s.Validate(); err != nil {
		return err
	}
	f.starts = append(f.starts, s)
	return nil
}

func (f *fakeLaunchers) SetStartOutcome(_ context.Context, repo, startID string, result launcher.Result, _, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && s.ID == startID {
			f.starts[i].Result = result
			return true, nil
		}
	}
	return false, nil
}

// MarkStartEnded keeps a start's first end, matching its ID in any case,
// as the store does.
func (f *fakeLaunchers) MarkStartEnded(_ context.Context, repo, startID string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	for i, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && strings.EqualFold(s.ID, startID) && s.Ended.IsZero() {
			f.starts[i].Ended = at
			return true, nil
		}
	}
	return false, nil
}

// MarkCalledInBy keeps the login only, as for a start saved before account
// IDs were kept (#796); idLaunchers keeps the ID too, as the store does.
func (f *fakeLaunchers) MarkCalledInBy(_ context.Context, repo, startID string, at time.Time, login string, _ int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	for i, s := range f.starts {
		if !strings.EqualFold(s.Repo, repo) || s.ID != startID {
			continue
		}
		// As the store: the first call-in sets CalledIn; the first login
		// sets MCPLogin, even after.
		changed := false
		if s.CalledIn.IsZero() {
			f.starts[i].CalledIn, changed = at, true
		}
		if s.MCPLogin == "" && login != "" {
			f.starts[i].MCPLogin, changed = login, true
		}
		return changed, nil
	}
	return false, nil
}

// launcherServer serves the API with the server-wide access key, access keys, a
// pasted-secret kind ("pasted") and a made-secret kind ("made").
func launcherServer(t *testing.T) (*Server, string, *fakeLaunchers) {
	t.Helper()
	return launcherServerOn(t, fakeHost(t))
}

// launcherServerOn is launcherServer on the git-host fake gh.
func launcherServerOn(t *testing.T, gh *httptest.Server) (*Server, string, *fakeLaunchers) {
	t.Helper()
	w := newWebTest(t, withGitHub(gh), withTokens(), withAPIToken(sharedToken))
	app, srv := w.App, w.Srv
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	kinds := new(launcher.Registry)
	kinds.Register(&launcher.Fake{KindName: "pasted", Pasted: true})
	kinds.Register(&launcher.Fake{KindName: "made"})
	kinds.Register(&launcher.Fake{KindName: "picky", Pasted: true, URLErr: errors.New("the address must be the task's Fire URL.")})
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds
	app.Settings = &settings.Store{Base: app.Config}
	return app, srv.URL + "/api/v1/launchers", db
}

func decodeJSON(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
}

func launcherEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) { // newest first
		if strings.HasPrefix(e.Kind, "launcher_") {
			out = append([]events.Event{e}, out...)
		}
	}
	return out // oldest first
}

// sealedLauncher is a saved launcher of kind "pasted" in repo.
func sealedLauncher(t *testing.T, app *Server, id, repo string) launcher.Launcher {
	t.Helper()
	return launcher.Launcher{ID: id, Repo: repo, Kind: "pasted", Role: launcher.RoleBuilder, URL: fakeURL,
		Sealed: app.Launch.Sealer.Seal(id, "tok-xyz"), Created: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), CreatedBy: launcherBy}
}

// hostKind is a start event kind: no address, no secret, and a check on
// the code host before it is added.
type hostKind struct {
	launcher.Fake
	files   map[string]bool
	checked []string
}

func (k *hostKind) CheckTarget(_ context.Context, repo, file string) error {
	k.checked = append(k.checked, repo+" "+file)
	if !k.files[file] {
		return errors.New("The workflow " + file + " isn't on " + repo + "'s default branch.")
	}
	return nil
}

// budgetEvents is acme/app's budget and pause-all events, oldest first.
func budgetEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) { // newest first
		if strings.HasPrefix(e.Kind, "launch_") {
			out = append([]events.Event{e}, out...)
		}
	}
	return out
}

// pausedRunStore is the launcher fake as the dispatcher's store.
type pausedRunStore struct{ *fakeLaunchers }

type noLock struct{}

func (noLock) Held() bool { return true }

func (noLock) Unlock() {}

func (pausedRunStore) TryLockRepo(context.Context, string) (dispatch.RepoLock, bool, error) {
	return noLock{}, true, nil
}

func (pausedRunStore) HeadStarts(context.Context, string, []string) ([]launcher.Start, error) {
	return nil, nil
}

func agentToken(t *testing.T, app *Server, repo string) string {
	t.Helper()
	tok, _, err := listed(t, app)(app.Tokens.Make(repo, "octo", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// idStartsDB is startsDB that keeps the connector session's account ID
// with a start's call-in, as the store does.
type idStartsDB struct{ *startsDB }

func (f idStartsDB) MarkCalledInBy(ctx context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error) {
	return idLaunchers{f.fakeLaunchers}.MarkCalledInBy(ctx, repo, startID, at, login, id)
}

// plainLaunchers is a launcher store that can't check every start's
// account (not a StartAccountChecker).
type plainLaunchers struct{ LauncherStore }

// forgetLauncherStore forgets the kept reviewer-hold answer while
// RepoLaunchers reads, as a resume landing during a Setup page's read.
type forgetLauncherStore struct {
	*fakeLaunchers
	forget func()
}

func (f forgetLauncherStore) RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	if f.forget != nil {
		f.forget()
	}
	return f.fakeLaunchers.RepoLaunchers(ctx, repo)
}

// keepHold keeps held as repo's heldReviewers answer, read now with the
// reviewer keys live now, as the Setup page's read keeps it.
func keepHold(app *Server, repo string, held map[string]dispatch.CantApprove) {
	keys := app.reviewKeysMark(repo)
	m := &app.sameAccount
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	m.reads.Put(strings.ToLower(repo), sameAccountRead{held: held, keys: keys, at: app.Now()})
}

// holdKept says whether repo has a kept heldReviewers answer.
func holdKept(app *Server, repo string) bool {
	m := &app.sameAccount
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	_, ok := m.reads.Get(strings.ToLower(repo))
	return ok
}

// keyStartsDB is startsDB that records which reviewer starts' runs got
// their approval key (StartKeyStore, #2383): Bound from its BindStart,
// KeyGiven from MarkStartKeyGiven, AskedAgain from MarkStartKeyAskedAgain
// (#3202). err fails all three; againErr only MarkStartKeyAskedAgain.
type keyStartsDB struct {
	*startsDB
	given    map[string]bool // callInKey → key given
	again    map[string]bool // callInKey → asked again after it was given
	err      error
	againErr error
}

func withKeyStates(db *startsDB) *keyStartsDB {
	return &keyStartsDB{startsDB: db, given: map[string]bool{}, again: map[string]bool{}}
}

func (f *keyStartsDB) MarkStartKeyAskedAgain(_ context.Context, repo, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := cmp.Or(f.err, f.againErr); err != nil {
		return false, err
	}
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == id {
			f.again[callInKey(repo, id)] = true
			return true, nil
		}
	}
	return false, nil
}

func (f *keyStartsDB) MarkStartKeyGiven(_ context.Context, repo, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == id {
			f.given[callInKey(repo, id)] = true
			return true, nil
		}
	}
	return false, nil
}

func (f *keyStartsDB) StartKeyStates(_ context.Context, repo string, ids []string) (map[string]store.StartKeyState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]store.StartKeyState{}
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && slices.Contains(ids, st.ID) {
			k := callInKey(repo, st.ID)
			out[st.ID] = store.StartKeyState{Bound: f.bound[k] != "", KeyGiven: f.given[k], AskedAgain: f.again[k]}
		}
	}
	return out, nil
}

// addStart records st in the fake database.
func (f *keyStartsDB) addStart(st launcher.Start) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, st)
}

// memOrgKeys is an in-memory secret.OrgKeys; with fail set every call
// fails, as when the database doesn't answer; with deleting set no key is
// added, as while the organization's data is being deleted.
type memOrgKeys struct {
	mu       sync.Mutex
	byOrg    map[string]string
	wrapped  map[string][]byte
	fail     bool
	deleting bool
}

func (m *memOrgKeys) OrgKey(_ context.Context, org string) (string, []byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return "", nil, false, ErrNoDatabase
	}
	id, ok := m.byOrg[org]
	return id, m.wrapped[id], ok, nil
}

func (m *memOrgKeys) OrgKeyByID(_ context.Context, id string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, false, ErrNoDatabase
	}
	w, ok := m.wrapped[id]
	return w, ok, nil
}

func (m *memOrgKeys) AddOrgKey(_ context.Context, org, id string, wrapped []byte) (string, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return "", nil, ErrNoDatabase
	}
	if m.deleting {
		return "", nil, secret.ErrOrgDeleting
	}
	if m.byOrg == nil {
		m.byOrg, m.wrapped = map[string]string{}, map[string][]byte{}
	}
	if have, ok := m.byOrg[org]; ok {
		return have, m.wrapped[have], nil
	}
	m.byOrg[org], m.wrapped[id] = id, wrapped
	return id, wrapped, nil
}

// heldNoRetry is ReviewersCantApprove without the retry after
// holdRetryAfter (#3144), as the Setup page reads it: for the tests of how
// a hold forms, whose starts are older than that.
func (s *Server) heldNoRetry(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) map[string]dispatch.CantApprove {
	return s.reviewersHeld(ctx, repo, launchers, starts, false)
}

// #4496: a roles change's event says the roles it had and whether it
// makes reviewer approvals count, with the Change form's own check; when
// the launchers can't be read it may (fail closed). Needs you reads back
// what it says.
func TestRolesDetail(t *testing.T) {
	t.Parallel()
	b := launcher.Launcher{ID: "l-b", Kind: "pasted", Role: launcher.RoleBuilder, RunsAs: "mallory"}
	r := launcher.Launcher{ID: "l-r", Kind: "pasted", Role: launcher.RoleReviewer, RunsAs: "mallory"}
	p := launcher.Launcher{ID: "l-p", Kind: "pasted", Role: launcher.RolePlanner, RunsAs: "alice"}
	with := func(l launcher.Launcher, roles ...launcher.Role) launcher.Launcher {
		l.Role, l.Roles = roles[0], nil
		if len(roles) > 1 {
			l.Roles = roles
		}
		return l
	}
	all := []launcher.Launcher{b, r, p}
	for name, c := range map[string]struct {
		was, now launcher.Launcher
		read     bool
		want     string
		looser   bool
	}{
		"the builder stops building: the reviewer on its account counts": {b, with(b, launcher.RolePlanner), true,
			"l-b (pasted planner, ): was builder" + rolesCountsOther, true},
		"a planner on its own account starts reviewers: it counts": {p, with(p, launcher.RolePlanner, launcher.RoleReviewer), true,
			"l-p (pasted planner+reviewer, ): was planner" + rolesCountsSelf, true},
		"the reviewer starts builders too: nothing counts": {r, with(r, launcher.RoleBuilder, launcher.RoleReviewer), true,
			"l-r (pasted builder+reviewer, ): was reviewer", false},
		"the reviewer stops reviewing: nothing counts": {r, with(r, launcher.RolePlanner), true,
			"l-r (pasted planner, ): was reviewer", false},
		"launchers not read": {r, with(r, launcher.RolePlanner), false,
			"l-r (pasted planner, ): was reviewer" + rolesCountsMaybe, true},
	} {
		got := rolesDetail(c.was, c.now, all, c.read)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if back := rolesChangeOf(events.Event{Kind: events.LauncherRolesChanged, Detail: got}); back.Looser != c.looser {
			t.Errorf("%s: read back looser %v, want %v", name, back.Looser, c.looser)
		}
	}
}

// #5001: a launcher Mergepace holds back after a failed start shows as
// Failing, not Connected, with when it failed and when it is tried again;
// a start that was sent (a passing Test) clears it at once.
func TestTeamRowShowsLauncherHeldAfterFailedStart(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC().Truncate(time.Minute)
	db.saved["l-held"] = launcher.Launcher{ID: "l-held", Repo: repo, Kind: "made", Role: launcher.RoleReviewer}
	tested := now.Add(-3 * time.Hour)
	db.starts = []launcher.Start{
		{Repo: repo, ID: "s-ok", LauncherID: "l-held", Rule: testRule, At: tested, Result: launcher.ResultSent, CalledIn: tested.Add(time.Minute)},
		{Repo: repo, ID: "s-f1", LauncherID: "l-held", Rule: "new_work", At: now.Add(-time.Minute), Result: launcher.ResultFailed},
	}
	row := func() agentStatus {
		t.Helper()
		rows, err := app.agentStatuses(repo, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == "l-held" {
				return r
			}
		}
		t.Fatal("no row for l-held")
		return agentStatus{}
	}
	r := row()
	if r.Status != statusFailing {
		t.Fatalf("status %q, want %q", r.Status, statusFailing)
	}
	for _, want := range []string{"failed at " + pastClock(now.Add(-time.Minute), now), "tries it again at " + pastClock(now.Add(dispatch.FailWait(1)-time.Minute), now), "Press Test"} {
		if !strings.Contains(r.Detail, want) {
			t.Errorf("detail %q lacks %q", r.Detail, want)
		}
	}
	if statusClass(r.Status) != "bad" {
		t.Errorf("Failing class %q, want bad", statusClass(r.Status))
	}

	// A passing Test (a sent start after the failure) lifts it.
	db.starts = append(db.starts, launcher.Start{Repo: repo, ID: "s-t", LauncherID: "l-held", Rule: testRule, At: now, Result: launcher.ResultSent, CalledIn: now.Add(time.Second), Ended: now.Add(time.Minute)})
	if r := row(); r.Status != statusConnected {
		t.Errorf("after a passing test: %q, want %q", r.Status, statusConnected)
	}
}

// A 429 shows as Limited.
func TestTeamRowShowsLimitedLauncher(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC().Truncate(time.Minute)
	db.saved["l-lim"] = launcher.Launcher{ID: "l-lim", Repo: repo, Kind: "made", Role: launcher.RoleBuilder}
	db.starts = []launcher.Start{{Repo: repo, ID: "s-l", LauncherID: "l-lim", Rule: "new_work", At: now.Add(-time.Minute), Result: launcher.ResultLimited}}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name == "l-lim" && r.Status != statusLimited {
			t.Errorf("status %q, want %q", r.Status, statusLimited)
		}
	}
}

// waitingKind is a launcher kind that waits for work (launcher.Availability).
type waitingKind struct{ launcher.Fake }

func (*waitingKind) Available(string, launcher.Role, string) bool { return true }

// The run holds no failed answer of a waiting worker back (#470), so Team
// doesn't say Failing and the plan still counts it, while a launcher of an
// ordinary kind with the same starts is Failing.
func TestWaitingWorkerWithFailedStartsIsNotFailing(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	app.Launch.Kinds.Register(&waitingKind{launcher.Fake{KindName: "waiter"}})
	const repo = "acme/app"
	now := time.Now().UTC().Truncate(time.Minute)
	for _, id := range []string{"l-wait", "l-plain"} {
		kind := "made"
		if id == "l-wait" {
			kind = "waiter"
		}
		db.saved[id] = launcher.Launcher{ID: id, Repo: repo, Kind: kind, Role: launcher.RoleReviewer}
		db.starts = append(db.starts, launcher.Start{Repo: repo, ID: "s-" + id, LauncherID: id, Rule: "new_work", At: now.Add(-time.Minute), Result: launcher.ResultFailed})
	}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		switch r.Name {
		case "l-wait":
			if r.Status == statusFailing {
				t.Errorf("a waiting worker shows %q, but the run doesn't hold it back", r.Status)
			}
		case "l-plain":
			if r.Status != statusFailing {
				t.Errorf("an ordinary launcher shows %q, want %q", r.Status, statusFailing)
			}
		}
	}
	agents, _ := app.launchersAndTiers(context.Background(), repo)
	if n := failingCount(agents); n != 1 {
		t.Errorf("%d launchers Failing in the plan, want only the ordinary one", n)
	}
}

func failingCount(agents []agentplan.Agent) (n int) {
	for _, a := range agents {
		if a.Failing {
			n++
		}
	}
	return n
}
