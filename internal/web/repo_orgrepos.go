// This file holds which organization owns a repository, and moving or dropping one.

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

// orgRepoRefused answers a repository's page with a refusal (its
// organization's cap of repositories, or what couldn't be checked).
func (s *Server) orgRepoRefused(w http.ResponseWriter, r *http.Request, repo string, code int, msg string) {
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	w.WriteHeader(code)
	s.render(w, "home", "layout.html", s.page(r, pageData{Title: repo, Repos: s.myRepos(r), Error: msg}))
}

// OrgRepoStore keeps the repositories Mergepace has taken on, counted
// against each organization's cap of repositories (org_limits
// repositories; launch design, "Limits per organization on a shared
// server"). *store.DB is one; the launcher store implements it when the
// server has a database. Without one, repositories aren't capped.
type OrgRepoStore interface {
	// TakeOnRepo records repo and reports whether it holds a place, or
	// refuses it with *orglimits.FullError when its organization is full;
	// a repository already recorded is never refused. delivered: a
	// delivery from the code host, which doesn't take back a place "Stop
	// using Mergepace" freed. Any other error: it couldn't be counted.
	TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error)
	// CheckRepoAt is TakeOnRepo reading only, at now: true when repo
	// holds a place, false when its organization has room for it.
	CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error)
	// FreeRepo gives repo's place back ("Stop using Mergepace").
	FreeRepo(ctx context.Context, repo string, now time.Time) error
	// DropRepos forgets repos (the app removed from them).
	DropRepos(ctx context.Context, repos []string) error
	// MoveRepo follows a rename or transfer.
	MoveRepo(ctx context.Context, from, to string) error
	// MoveRepoOwned is MoveRepo for a delivery that names the owner's
	// account ID (RepoOwnerMover). Every store has it, so a rename never
	// moves a repository without its ID because a store left it out.
	RepoOwnerMover
	// TakenRepos lists up to limit repositories holding a place.
	TakenRepos(ctx context.Context, limit int) ([]string, error)
}

// RepoOwnerStore records the owner's account ID of each repository taken
// on (#2052), so "Delete this organization's data" can tell the real
// owner from whoever takes a renamed owner's old login (mayDeleteOrg).
// *store.DB is one; the launcher store implements it when the server has
// a database. An ID is recorded only from a delivery that names it, never
// from a new call to the code host, and never replaces one recorded.
type RepoOwnerStore interface {
	// TakeOnRepoOwned is OrgRepoStore.TakeOnRepo that also records
	// ownerID (0: not known) on a repository taken as new.
	TakeOnRepoOwned(ctx context.Context, repo string, ownerID int64, now time.Time, delivered bool) (bool, error)
	// NoteRepoOwners records ownerID for repos the app was just added to.
	NoteRepoOwners(ctx context.Context, repos []string, ownerID int64) error
	// FillRepoOwner records ownerID on a repository that has none, from a
	// signed delivery that names its repository ID on host, and returns
	// the ID recorded (store.DB.FillRepoOwner).
	FillRepoOwner(ctx context.Context, repo, host, repoID string, ownerID int64) (int64, error)
	// OwnerIDOf reads the owner account IDs recorded for org's
	// repositories.
	OwnerIDOf(ctx context.Context, org string) (store.RepoOwners, error)
}

// RepoOwnerMover is OrgRepoStore.MoveRepo for a delivery that names the
// account ID of the repository's owner under its new name: moved to
// another organization, the ID recorded for it goes with it only when it
// is that ID (an owner rename, not a transfer to another account;
// store.DB.MoveRepoOwned). Part of OrgRepoStore.
type RepoOwnerMover interface {
	MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error
}

// repoOwners is the store of owners' account IDs, or nil.
func (s *Server) repoOwners() RepoOwnerStore {
	st, _ := s.Launch.Store.(RepoOwnerStore)
	return st
}

// orgRepos is the store of repositories taken on, or nil (not capped).
func (s *Server) orgRepos() OrgRepoStore {
	st, _ := s.Launch.Store.(OrgRepoStore)
	return st
}

// takenFor is how long a server copy trusts that a repository holds a
// place before it asks the database again; takenKept caps how many it
// remembers (bounded memory: the oldest are dropped, and asked about
// again). takenLoadEvery spaces its tries at loading them.
const (
	takenFor       = 10 * time.Minute
	takenKept      = 10000
	takenLoadEvery = time.Minute
)

// takeOnWait caps the database calls takeOnRepo makes.
const takeOnWait = 5 * time.Second

// takenRepos is, per server copy, the repositories it knows hold a place
// (by lower-case name), with when the database last said so. Within
// takenFor a repository is served without reading the database; after
// that it is asked again, and while the database can't be read any
// repository here is still served: it was recorded, and only "Stop using
// Mergepace" or removing the app frees it, which take it out of here.
// It is loaded from the database once (up to takenKept), so a restarted
// copy knows them too. It is kept in Server.removed (removedRepos.taken).
type takenRepos struct {
	mu     sync.Mutex
	at     map[string]time.Time
	owned  map[string]int64     // by the same names: the owner recorded for it (fillOwner)
	named  map[string]time.Time // by the same names: when nameOwner asks again
	loaded bool
	tried  time.Time
	// fullOn is the UTC day whose operators this copy told that no more new
	// workspaces fit (tellNewOrgsFull).
	fullOn string
}

// tellNewOrgsFull tells the server's operators, once a UTC day, that the
// day's cap on new organizations is reached. refused is the cap somebody
// was just turned away by; 0 asks the database whether the repository just
// taken on was of the last organization to fit. A failure is logged and the
// next one tries again: it changes nothing for who asked.
func (s *Server) tellNewOrgsFull(ctx context.Context, refused int, now time.Time) {
	people, _ := s.Launch.Store.(operatorNow)
	most := refused
	if most == 0 {
		most = s.orgCaps().NewOrgsPerDay()
	}
	if people == nil || s.Notify == nil || most <= 0 || len(s.ServerAdmins) == 0 {
		return
	}
	t, day := &s.removedRepos().taken, now.UTC().Format(time.DateOnly)
	t.mu.Lock()
	told := t.fullOn == day
	t.mu.Unlock()
	if told {
		return
	}
	fail := func(err error) {
		s.Log.Warn("couldn't tell the operators that no more new workspaces fit today", "err", err)
	}
	if refused == 0 {
		db := s.orgListStore()
		if db == nil {
			return
		}
		if n, err := db.NewOrgsOn(ctx, now); err != nil || n < most {
			if err != nil {
				fail(err)
			}
			return
		}
	}
	ids, err := people.OperatorPeople(ctx, s.ServerAdmins, now)
	if err != nil {
		fail(err)
		return
	}
	base := ""
	if s.Auth != nil {
		base = s.Auth.PublicURL()
	}
	if _, err := notify.DeliverToOperators(ctx, s.Notify, notify.NewOrgsFullDraft(most, now, base), ids, 0, now); err != nil {
		fail(err)
		return
	}
	t.mu.Lock()
	t.fullOn = day
	t.mu.Unlock()
}

// newOrgsFull tells the operators when full is the refusal of a new
// organization for the day.
func (s *Server) newOrgsFull(ctx context.Context, full *orglimits.FullError, now time.Time) {
	if full.Kind == orglimits.NewOrgsPerDay {
		s.tellNewOrgsFull(ctx, full.Cap, now)
	}
}

// knownTaken says whether this copy knows key holds a place: fresh when
// the database said so within takenFor.
func (s *Server) knownTaken(key string, now time.Time) (known, fresh bool) {
	t := &s.removedRepos().taken
	t.mu.Lock()
	defer t.mu.Unlock()
	at, ok := t.at[key]
	return ok, ok && now.Sub(at) < takenFor && !now.Before(at)
}

// loadTaken loads the repositories holding a place into this copy's
// memory, once (tried at most every takenLoadEvery until it works).
func (s *Server) loadTaken(ctx context.Context, st OrgRepoStore, now time.Time) {
	t := &s.removedRepos().taken
	t.mu.Lock()
	if t.loaded || !t.tried.IsZero() && now.Sub(t.tried) < takenLoadEvery {
		t.mu.Unlock()
		return
	}
	t.tried = now
	t.mu.Unlock()
	repos, err := st.TakenRepos(ctx, takenKept)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.at == nil {
		t.at = map[string]time.Time{}
	}
	for _, r := range repos {
		if len(t.at) >= takenKept {
			break
		}
		if _, ok := t.at[r]; !ok {
			t.at[r] = time.Time{} // known, not fresh: asked again when served
		}
	}
	t.loaded = true
}

// checkOrgRepo checks repo against its organization's cap of repositories
// before anything is read from the code host for it, recording nothing
// (one database read, none for a repository this copy knows holds a
// place). It returns 0 to go on, or the status and the words to refuse
// it with: 403 and the design's words when its organization is full
// (naming only that organization), 503 when the repositories can't be
// counted just now and this copy doesn't know repo holds a place (fail
// closed). takeOnRepo then takes it on once its access is known.
func (s *Server) checkOrgRepo(ctx context.Context, repo string) (int, string) {
	st := s.orgRepos()
	if st == nil || !validRepo(repo) {
		return 0, ""
	}
	key, now := strings.ToLower(repo), s.Now()
	known, fresh := s.knownTaken(key, now)
	if fresh {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	s.loadTaken(ctx, st, now)
	held, err := st.CheckRepoAt(ctx, repo, now)
	var full *orglimits.FullError
	switch {
	case errors.As(err, &full):
		s.newOrgsFull(ctx, full, now)
		return http.StatusForbidden, full.Error()
	case err != nil:
		s.Log.Warn("counting the organization's repositories", "repo", repo, "err", err)
		if known || s.knownAfterLoad(key) {
			return 0, ""
		}
		return http.StatusServiceUnavailable, orgReposUnread(repo)
	case held:
		s.noteTaken(key, now)
	}
	return 0, ""
}

// knownAfterLoad says whether key is in this copy's memory (loadTaken
// may just have added it).
func (s *Server) knownAfterLoad(key string) bool {
	known, _ := s.knownTaken(key, time.Time{})
	return known
}

// takeOnRepo takes repo on before Mergepace serves it (a page, an API
// call, a connector call), once its access is known: a repository
// holding a place is served; a new one is recorded against its
// organization's cap of repositories. It returns 0 to serve repo, or the
// status and words to refuse it with, as checkOrgRepo.
func (s *Server) takeOnRepo(ctx context.Context, repo string) (int, string) {
	return s.orgRepoTake(ctx, repo, false, 0)
}

// fillOwner records the account ID of r's owner, from the signed delivery
// that names r, on a repository taken on without one (#325), so its real
// owner can use the Stop page. This copy asks the database until the
// repository has one, then no more. A failure is logged and the delivery
// goes on: the next one tries again, and until then the page refuses.
func fillOwner(ctx context.Context, s *Server, r *webhookRepo) {
	st, ownerID := s.repoOwners(), repoOwnerID(r)
	if st == nil || ownerID <= 0 || r.ID <= 0 || s.GitHub == nil || !validRepo(r.FullName) {
		return
	}
	key, t := strings.ToLower(r.FullName), &s.removedRepos().taken
	t.mu.Lock()
	got := t.owned[key]
	t.mu.Unlock()
	if got == ownerID {
		return
	}
	if got == 0 {
		ctx, cancel := context.WithTimeout(ctx, takeOnWait)
		defer cancel()
		var err error
		if got, err = st.FillRepoOwner(ctx, r.FullName, s.GitHub.Host(), strconv.FormatInt(r.ID, 10), ownerID); err != nil {
			s.Log.Warn("webhook: couldn't record the repository's owner", "repo", r.FullName, "err", err)
			return
		}
	}
	if got != ownerID {
		s.Log.Warn("webhook: the delivery names another owner than the one recorded, or the name may be another repository's now; nothing recorded", "repo", r.FullName, "named", ownerID, "recorded", got)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, held := t.at[key]; held { // bounded with it: forgotten and evicted together
		if t.owned == nil {
			t.owned = map[string]int64{}
		}
		t.owned[key] = ownerID
	}
}

// nameOwnerAgain is how long a copy waits to ask again about the owner of a
// repository that has no name saved (one in no workspace yet), and
// nameOwnerKnown about one that has.
const (
	nameOwnerAgain = 10 * time.Minute
	nameOwnerKnown = 24 * time.Hour
)

// nameOwner saves the login of r's owner, as a signed delivery names it, for
// an account in a workspace that has none (store.NameHostOwner, #1506). Only
// after fillOwner found that r is recorded as this owner's. A failure is
// logged and the delivery goes on: a later one tries again.
func nameOwner(ctx context.Context, s *Server, r *webhookRepo) {
	db, ownerID := s.hostLevels(), repoOwnerID(r)
	if db == nil || ownerID <= 0 || s.GitHub == nil {
		return
	}
	key, t, now := strings.ToLower(r.FullName), &s.removedRepos().taken, s.Now()
	t.mu.Lock()
	due := t.owned[key] == ownerID && !now.Before(t.named[key])
	if due { // before asking, so deliveries at once ask once
		if t.named == nil {
			t.named = map[string]time.Time{}
		}
		t.named[key] = now.Add(nameOwnerAgain)
	}
	t.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	known, err := db.NameHostOwner(ctx, s.GitHub.Host(), strconv.FormatInt(ownerID, 10), r.Owner.Login, store.OrgKind(r.Owner.Type))
	if err != nil {
		s.Log.Warn("webhook: couldn't save the name of the repository's owner", "repo", r.FullName, "err", err)
		return
	}
	if known {
		t.mu.Lock()
		defer t.mu.Unlock()
		if _, held := t.owned[key]; held {
			t.named[key] = now.Add(nameOwnerKnown)
		}
	}
}

// deliveryTakeOn is takeOnRepo for a delivery from the code host: a
// repository "Stop using Mergepace" freed isn't taken back. While the
// repositories can't be counted, a delivery is let through only for a
// repository this copy knows holds a place; any other is refused (fail
// closed), as a page or a call is. ownerID is the account ID of repo's
// owner when the delivery names it (0 when it doesn't): recorded on a
// repository taken as new (RepoOwnerStore).
func (s *Server) deliveryTakeOn(ctx context.Context, repo string, ownerID int64) (int, string) {
	return s.orgRepoTake(ctx, repo, true, ownerID)
}

func (s *Server) orgRepoTake(ctx context.Context, repo string, delivered bool, ownerID int64) (int, string) {
	st := s.orgRepos()
	if st == nil || !validRepo(repo) {
		return 0, ""
	}
	key, now := strings.ToLower(repo), s.Now()
	known, fresh := s.knownTaken(key, now)
	if fresh {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	s.loadTaken(ctx, st, now)
	var taken bool
	var err error
	if ow := s.repoOwners(); ow != nil && ownerID > 0 {
		taken, err = ow.TakeOnRepoOwned(ctx, repo, ownerID, now, delivered)
	} else {
		taken, err = st.TakeOnRepo(ctx, repo, now, delivered)
	}
	var full *orglimits.FullError
	switch {
	case errors.As(err, &full):
		s.newOrgsFull(ctx, full, now)
		return http.StatusForbidden, full.Error()
	case err != nil:
		s.Log.Warn("counting the organization's repositories", "repo", repo, "err", err)
		if known || s.knownAfterLoad(key) {
			return 0, ""
		}
		return http.StatusServiceUnavailable, orgReposUnread(repo)
	case taken:
		s.noteTaken(key, now)
		if !known {
			s.tellNewOrgsFull(ctx, 0, now)
		}
	}
	return 0, ""
}

// orgReposUnread refuses repo when its organization's repositories can't
// be counted: it may be over the cap, so it isn't served (fail closed).
func orgReposUnread(repo string) string {
	return "Mergepace couldn't read its database to count " + orglimits.OrgOf(repo) + "'s repositories just now, so it can't start on " + repo + " yet. Try again in a minute."
}

// noteTaken remembers that the database said key holds a place at now.
func (s *Server) noteTaken(key string, now time.Time) {
	t := &s.removedRepos().taken
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.at == nil {
		t.at = map[string]time.Time{}
	}
	if _, ok := t.at[key]; !ok && len(t.at) >= takenKept {
		// Evict the oldest tenth in one pass, so a full memory scans
		// once per takenKept/10 new repositories, not once for each.
		type entry struct {
			key string
			at  time.Time
		}
		all := make([]entry, 0, len(t.at))
		for k, at := range t.at {
			all = append(all, entry{k, at})
		}
		slices.SortFunc(all, func(a, b entry) int { return a.at.Compare(b.at) })
		for _, e := range all[:max(1, len(all)/10)] {
			delete(t.at, e.key)
			delete(t.owned, e.key)
			delete(t.named, e.key)
		}
	}
	t.at[key] = now
}

// forgetTaken drops repos from this copy's memory of places held.
func (s *Server) forgetTaken(repos ...string) {
	t := &s.removedRepos().taken
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range repos {
		delete(t.at, strings.ToLower(r))
		delete(t.owned, strings.ToLower(r))
		delete(t.named, strings.ToLower(r))
	}
}

// freeRepo gives repo's place back ("Stop using Mergepace"): it is taken
// on again, against the cap, the next time someone uses Mergepace there
// (deliveries don't take it back).
func (s *Server) freeRepo(ctx context.Context, repo string) error {
	s.forgetTaken(repo)
	st := s.orgRepos()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	return st.FreeRepo(ctx, repo, s.Now())
}

// dropRepos forgets repos, the app removed from them: they hold no place
// until Mergepace serves them again.
func (s *Server) dropRepos(ctx context.Context, repos []string) error {
	s.forgetTaken(repos...)
	for _, repo := range repos {
		livePage(s).Hide(ctx, repo)
	}
	st := s.orgRepos()
	if st == nil || len(repos) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	return st.DropRepos(ctx, repos)
}

// DroppedRepoStore says, across server copies, which repositories the app
// was removed from (OrgRepoStore.DropRepos keeps a mark), so a removal
// redelivered to any copy needn't be confirmed with the code host again
// (#1850). *store.DB is one; without it each copy trusts only its own
// marks (removedBy).
type DroppedRepoStore interface {
	// ReposDropped says which of repos are marked dropped: their names
	// in lower case.
	ReposDropped(ctx context.Context, repos []string) (map[string]bool, error)
	// UndropRepos clears the mark of repos, the app added back to them.
	UndropRepos(ctx context.Context, repos []string) error
}

// errDroppedUnavailable: the database that keeps dropped marks is set up
// but not reachable now.
var errDroppedUnavailable = errors.New("the database that keeps which repositories the app was removed from isn't available")

// droppedStore is the store of dropped marks, or nil when there is none.
// The launcher store comes first (it answers an error itself while the
// database isn't connected); then the sign-in database. When that is set
// up but not connected now, err says so: a mark that may be in the
// database must never be taken as absent (fail closed).
func (s *Server) droppedStore() (DroppedRepoStore, error) {
	if d, ok := s.Launch.Store.(DroppedRepoStore); ok {
		return d, nil
	}
	if s.SignIns == nil || s.Launch.Sealer == nil {
		return nil, nil
	}
	db := s.SignIns()
	if db == nil {
		return nil, errDroppedUnavailable
	}
	d, _ := db.(DroppedRepoStore)
	return d, nil
}

// reposDropped asks the database which of repos the app was removed from
// (lower-case names); ok is false when there is no such store or the read
// failed: then nothing can be told from it, and hookConfirmed goes by
// this copy's own marks, as before #1850.
func (s *Server) reposDropped(ctx context.Context, repos []string) (dropped map[string]bool, ok bool) {
	if len(repos) == 0 {
		return nil, false
	}
	st, err := s.droppedStore()
	if st == nil && err == nil {
		return nil, false
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, takeOnWait)
		defer cancel()
		dropped, err = st.ReposDropped(ctx, repos)
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't read which repositories the app was removed from; only this copy's own marks count", "repos", len(repos), "err", err)
		return nil, false
	}
	return dropped, true
}

// undropRepos clears the dropped mark of repos, the app added back to
// them, so a removal from before that, redelivered to any copy, is
// confirmed with the code host again. When the store of marks is set up
// but not reachable, it fails, so the add-back is retried rather than
// leaving a mark that would be trusted later.
func (s *Server) undropRepos(ctx context.Context, repos []string) error {
	if len(repos) == 0 {
		return nil
	}
	st, err := s.droppedStore()
	if err != nil || st == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	return st.UndropRepos(ctx, repos)
}

// moveRepo follows a rename or transfer of a repository from one name to
// another (OrgRepoStore.MoveRepo). ownerID is the account ID of its owner
// under the new name, as the delivery names it (0 when it doesn't): the
// recorded ID follows it to another organization only when it is that ID
// (OrgRepoStore.MoveRepoOwned).
func (s *Server) moveRepo(ctx context.Context, from, to string, ownerID int64) error {
	s.forgetTaken(from)
	st := s.orgRepos()
	if st == nil || !validRepo(from) || !validRepo(to) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	if ownerID > 0 {
		return st.MoveRepoOwned(ctx, from, to, ownerID)
	}
	return st.MoveRepo(ctx, from, to)
}
