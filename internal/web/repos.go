package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/store"
)

// All repositories: the pages list them so nobody has to type owner/name,
// and the last one used is remembered in a cookie.

const lastRepoCookie = "mp_repo"

// The last list of repositories kept for each person, so the page frame
// every page shares can be drawn at once on a cold load (#3639). With a
// RepoListStore (KeepRepoLists) each list is saved in the database too, so
// a new sign-in, a deploy or another server copy draws it at once from
// there, at most store.RepoListsKeep old, and reads it again behind it
// (#6276).
const (
	repoListKept = 1000             // people whose last list is kept; the oldest is dropped first
	repoListTTL  = 10 * time.Minute // how long a last list read by this copy may draw the frame
	frameWait    = 300 * time.Millisecond
	// elsewhereWait is the longest a list waits for other code hosts.
	elsewhereWait = 2 * time.Second
	// repoListSavedFor is how old a saved list may be and still draw a
	// page: an older one is never shown (the person waits for the read).
	repoListSavedFor = store.RepoListsKeep
)

// repoListEntry is one person's last known list and the refresh under way.
type repoListEntry struct {
	repos   []string
	at      time.Time
	reading chan struct{} // open while a refresh runs; at most one per person
	// late is the refresh (reading) a page has already waited frameWait for:
	// whoever asks while it still runs gets the last list at once, so a page
	// whose menu, pill and counts all ask waits once, not once each (#939).
	late chan struct{}
	// saved: repos is the list saved in the database (read by an earlier
	// visit or another copy at at), until this copy's own read replaces it.
	saved bool
	// savedLoad is closed when the read of the saved list ends; nil until
	// one starts. Each entry reads it once.
	savedLoad chan struct{}
	// changes counts the times somebody's access changed (repoListsUnsure):
	// a read that began before the last one confirms nothing.
	changes int
}

// usable reports whether e's list may draw a page at now: this copy's own
// read for repoListTTL, a saved one for repoListSavedFor.
func (e *repoListEntry) usable(now time.Time) bool {
	if e.at.IsZero() {
		return false
	}
	if e.saved {
		return now.Sub(e.at) < repoListSavedFor
	}
	return now.Sub(e.at) < repoListTTL
}

// RepoListStore keeps each person's last list of repositories by account
// key (store.DB's home_lists). A save never replaces a list read later.
type RepoListStore interface {
	SaveRepoList(ctx context.Context, key string, repos []string, readAt time.Time) error
	RepoList(ctx context.Context, key string) (repos []string, readAt time.Time, found bool, err error)
	DeleteRepoList(ctx context.Context, key string) error
}

// KeepRepoLists saves each person's last list in st as well as in memory.
// Set it before the server answers.
func (s *Server) KeepRepoLists(st RepoListStore) { s.orgLast.lists = st }

// repoListKey says whose list r asks for: the signed-in person's GitHub
// account ID, or, with only the GitHub App, the one list of every installed
// repository. False when neither is set (nothing is listed).
func (s *Server) repoListKey(r *http.Request) (string, bool) {
	switch {
	case s.Auth != nil:
		if _, id := s.userID(r); id != 0 {
			return "u" + strconv.FormatInt(id, 10), true
		}
		return "", false
	case s.App != nil:
		return "app", true
	}
	return "", false
}

// myReposNow lists the repositories the person on r can use, waiting for
// the git host (up to 5 seconds): with sign-in, the ones they can open
// where the app is installed; with only the GitHub App, every installed
// one. Without either it is empty (type the name). Anything that decides
// what a person may see uses this, never the last known list (myRepos).
func (s *Server) myReposNow(r *http.Request) []string {
	repos, err := s.listRepos(r.Context(), r)
	if err != nil {
		s.Log.Warn("listing repositories", "err", err)
		return nil
	}
	return repos
}

// listRepos reads the list from the git host, within 5 seconds.
func (s *Server) listRepos(ctx context.Context, r *http.Request) ([]string, error) {
	s.mu.Lock()
	fn := s.listReposFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, r)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch {
	case s.Auth != nil:
		repos, err := s.Auth.Repos(ctx, r)
		if err != nil {
			return repos, err
		}
		return append(slices.Clone(repos), reposElsewhere(ctx, s, r)...), nil
	case s.App != nil:
		return s.App.InstalledRepos(ctx)
	}
	return nil, nil
}

// reposElsewhere lists the repositories of other code hosts that the person on r
// can read, with their own sign-ins there in this browser. A host that can't
// answer now leaves out its own: the rest of the list never waits on it for
// longer than elsewhereWait.
func reposElsewhere(ctx context.Context, s *Server, r *http.Request) []string {
	src := s.MoreSignIns.Repos
	if src == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, elsewhereWait)
	defer cancel()
	names, err := src.Mine(ctx, s.Auth.SessionHash(r))
	if err != nil {
		s.Log.Warn("listing repositories on another code host", "err", err)
	}
	return names
}

// myRepos is the person's repositories for drawing a page (the menu, the
// header, the last repository). It never makes a page wait for a slow git
// host when it has the person's last list (this copy's, at most
// repoListTTL old, or the saved one): it answers that list and refreshes
// it in the background, one refresh per person at a time. With no last
// list it waits as myReposNow does. It is never for deciding access:
// opening a repository and every save check that themselves (canSee,
// mayEdit, myReposNow).
func (s *Server) myRepos(r *http.Request) []string {
	return s.repoListOf(r, false).repos
}

// repoList is a person's list as a page gets it.
type repoList struct {
	repos []string
	// saved: the list is the saved one, not yet confirmed by this copy's
	// own read (it may hold repositories the person lost access to).
	saved bool
	// rereading: saved, with this copy's read of the list running behind
	// it (the page asks again to swap the new list in).
	rereading bool
	// at is when the list shown was read (its age on the page).
	at time.Time
	// reading: no list is known yet and its read is still running (only
	// for a page that doesn't wait for it, quick).
	reading bool
}

// repoListOf is myRepos; quick: with no last list, wait no longer than the
// page frame does (frameWait) and answer reading while the read goes on.
// One read is waited for that long once, whoever asks after that.
func (s *Server) repoListOf(r *http.Request, quick bool) repoList {
	key, ok := s.repoListKey(r)
	if !ok {
		return repoList{repos: s.myReposNow(r)}
	}
	e := repoListEntryFor(s, key)
	if e == nil {
		return repoList{repos: s.myReposNow(r)}
	}
	has, late, done := readRepoList(s, key, e, r)

	switch {
	case (has || quick) && late:
	case has || quick:
		select {
		case <-done:
		case <-s.frameAfter(pageWait(frameWait)):
			s.mu.Lock()
			e.late = done
			s.mu.Unlock()
		case <-r.Context().Done():
		}
	default:
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !e.usable(s.Now()) {
		return repoList{reading: quick && e.reading != nil}
	}
	return repoList{repos: slices.Clone(e.repos), saved: e.saved, rereading: e.saved && e.reading != nil, at: e.at}
}

// repoListRead is list, saved and being read again, once that read ends, or
// as it was after wait. A read that confirms nothing because
// somebody's access changed meanwhile (changes) says rereading, so the page
// asks again; one that failed doesn't.
func repoListRead(s *Server, r *http.Request, list repoList, wait time.Duration) repoList {
	key, ok := s.repoListKey(r)
	if !ok {
		return list
	}
	s.mu.Lock()
	e := s.repoLists[key]
	var done chan struct{}
	if e != nil {
		done = e.reading
	}
	s.mu.Unlock()
	if e == nil {
		return list
	}
	if done != nil {
		select {
		case <-done:
		case <-s.frameAfter(pageWait(accessHold)):
		case <-r.Context().Done():
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !e.usable(s.Now()) {
		return list
	}
	again := e.reading != nil || e.at.After(list.at)
	return repoList{repos: slices.Clone(e.repos), saved: e.saved, rereading: e.saved && again, at: e.at}
}

// repoListEntryFor is key's entry, made when there is none; nil when no more
// lists can be kept.
func repoListEntryFor(s *Server, key string) *repoListEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repoLists == nil {
		s.repoLists = map[string]*repoListEntry{}
	}
	e := s.repoLists[key]
	if e == nil {
		e = &repoListEntry{}
		if !s.keepRepoListLocked(key, e) {
			return nil
		}
	}
	return e
}

// repoListAhead starts the read of the list of the person on r, which the
// menu of the page being drawn asks for (repoListOf joins it).
func repoListAhead(s *Server, r *http.Request) {
	if key, ok := s.repoListKey(r); ok {
		if e := repoListEntryFor(s, key); e != nil {
			readRepoList(s, key, e, r)
		}
	}
}

// repoListsUnsure marks the lists with a repository of owner as unconfirmed,
// as a saved one is: the code host said that somebody's access there changed.
// They draw names until this copy has read them again, and nothing that is
// inside a repository (bellFor, findbox.go).
func repoListsUnsure(s *Server, owner string) {
	if owner == "" {
		return
	}
	if s.Auth != nil {
		s.Auth.ReposChanged(owner)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.repoLists {
		if e.reading != nil || slices.ContainsFunc(e.repos, func(repo string) bool { return strings.EqualFold(ownerOf(repo), owner) }) {
			e.changes++
			e.saved = !e.at.IsZero()
		}
	}
}

// repoListNow is the list of the person on r without waiting for one: this
// copy's own while it is fresh, with no read started; else, with a read
// behind it, the last one known. Only with none at all it waits as the page
// frame does (repoListOf).
func repoListNow(s *Server, r *http.Request) repoList {
	key, ok := s.repoListKey(r)
	if !ok {
		return s.repoListOf(r, true)
	}
	e := repoListEntryFor(s, key)
	if e == nil {
		return repoList{}
	}
	kept := func() (l repoList, ok bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return repoList{repos: slices.Clone(e.repos), saved: e.saved, at: e.at}, e.usable(s.Now())
	}
	if l, ok := kept(); ok && !l.saved {
		return l
	}
	readRepoList(s, key, e, r)
	if l, ok := kept(); ok {
		return l
	}
	return s.repoListOf(r, true)
}

// readRepoList starts a read of e, key's list, for the person on r unless
// one runs, and doesn't wait for it: done closes when it ends. has says e
// holds a list that may draw a page, late that a page waited frameWait for
// this read already.
func readRepoList(s *Server, key string, e *repoListEntry, r *http.Request) (has, late bool, done chan struct{}) {
	s.loadSavedRepoList(key, e)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orgLast.lists != nil && !e.at.IsZero() && !e.usable(s.Now()) {
		// Too old to draw a page as this copy's own, but it is also the
		// list saved in the database: it shows as a new copy shows that
		// one, names only until it is read again (#1650).
		e.saved = true
	}
	if e.reading == nil {
		started := make(chan struct{})
		e.reading = started
		req := r.Clone(context.WithoutCancel(r.Context()))
		s.goBackground("repository list", func() { s.refreshRepoList(key, e, req, started) })
	}
	return e.usable(s.Now()), e.late == e.reading, e.reading
}

// loadSavedRepoList fills e, when it has no list yet, with key's saved
// list, once per entry: the first request reads it from the database and
// those that come meanwhile wait for that read (at most snapSavedTimeout).
// A list that can't be read is skipped (logged): the visit answers as with
// none saved.
func (s *Server) loadSavedRepoList(key string, e *repoListEntry) {
	st := s.orgLast.lists
	if st == nil {
		return
	}
	s.mu.Lock()
	if !e.at.IsZero() {
		s.mu.Unlock()
		return
	}
	if wait := e.savedLoad; wait != nil {
		s.mu.Unlock()
		t := time.NewTimer(snapSavedTimeout)
		defer t.Stop()
		select {
		case <-wait:
		case <-t.C:
		}
		return
	}
	loaded := make(chan struct{})
	e.savedLoad = loaded
	s.mu.Unlock()
	defer close(loaded)

	ctx, cancel := context.WithTimeout(context.Background(), snapSavedTimeout)
	defer cancel()
	repos, at, found, err := st.RepoList(ctx, key)
	if err != nil {
		s.Log.Warn("reading the saved list of repositories", "err", err)
		return
	}
	if !found || at.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.at.IsZero() {
		e.repos, e.at, e.saved = slices.Clone(repos), at, true
	}
}

// refreshRepoList reads the person's list and keeps it, in memory and
// saved, then closes done.
func (s *Server) refreshRepoList(key string, e *repoListEntry, r *http.Request, done chan struct{}) {
	defer close(done)
	s.mu.Lock()
	changes := e.changes
	s.mu.Unlock()
	repos, err := s.listRepos(r.Context(), r)
	s.mu.Lock()
	if e.reading == done {
		e.reading = nil
	}
	if err != nil {
		s.Log.Warn("listing repositories", "err", err)
		if e.at.IsZero() && s.repoLists[key] == e {
			delete(s.repoLists, key) // nothing learned: keep no empty entry
		}
		s.mu.Unlock()
		return
	}
	at := s.Now()
	e.repos, e.at, e.saved = slices.Clone(repos), at, e.changes != changes
	kept := s.repoLists[key] == e // not dropped meanwhile (signed out)
	s.mu.Unlock()
	if st := s.orgLast.lists; st != nil && kept {
		if len(repos) > store.RepoListMost {
			repos = repos[:store.RepoListMost] // fewer shown, never more
		}
		ctx, cancel := context.WithTimeout(context.Background(), snapSaveTimeout)
		defer cancel()
		if err := st.SaveRepoList(ctx, key, repos, at); err != nil {
			s.Log.Warn("saving the list of repositories", "err", err)
		}
	}
}

// keepRepoListLocked adds e for key; when repoListKept lists are kept it
// first drops the oldest one that isn't being read. False when none can go.
// s.mu must be held.
func (s *Server) keepRepoListLocked(key string, e *repoListEntry) bool {
	if len(s.repoLists) >= repoListKept {
		oldest, found := "", false
		for k, v := range s.repoLists {
			if v.reading != nil {
				continue
			}
			if !found || v.at.Before(s.repoLists[oldest].at) {
				oldest, found = k, true
			}
		}
		if !found {
			return false
		}
		delete(s.repoLists, oldest)
	}
	s.repoLists[key] = e
	return true
}

// forgetRepoList drops the last list of the person on r (signing out), the
// saved one too. Only with GitHub sign-in: the App-only list is shared by
// everyone.
func (s *Server) forgetRepoList(r *http.Request) {
	if key, ok := s.repoListKey(r); ok && s.Auth != nil {
		s.mu.Lock()
		delete(s.repoLists, key)
		s.mu.Unlock()
		if st := s.orgLast.lists; st != nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), snapSavedTimeout)
			defer cancel()
			if err := st.DeleteRepoList(ctx, key); err != nil {
				s.Log.Warn("deleting the saved list of repositories", "err", err)
			}
		}
	}
}

// namesCookie says that this browser needs no word about the pages' new names:
// it showed the notice once, or it never saw the old ones.
const namesCookie = "mp_names"

// namesMoved reports whether r's page tells the person the new names: this
// browser opened a repository before they changed, and wasn't told yet.
func namesMoved(r *http.Request) bool {
	_, before := r.Cookie(lastRepoCookie)
	_, told := r.Cookie(namesCookie)
	return r.Method == http.MethodGet && !isHX(r) && before == nil && told != nil
}

func namesSeen(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: namesCookie, Value: "1", Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}

// rememberRepo keeps repo as the person's last one.
func (s *Server) rememberRepo(w http.ResponseWriter, r *http.Request, repo string) {
	if !validRepo(repo) {
		return
	}
	s.Launch.visited(repo) // starts a quiet repository's stopped backstop again
	if _, err := r.Cookie(lastRepoCookie); err != nil {
		namesSeen(w, s.cookieSecure(r)) // new here: there is no old name to explain
	}
	http.SetCookie(w, &http.Cookie{Name: lastRepoCookie, Value: repo, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteLaxMode})
}

// lastRepo is the person's last repository, if they can still see it.
func (s *Server) lastRepo(r *http.Request, mine []string) string {
	c, err := r.Cookie(lastRepoCookie)
	if err != nil || !validRepo(c.Value) {
		if len(mine) == 1 {
			return mine[0]
		}
		return ""
	}
	if s.Auth == nil {
		return c.Value
	}
	for _, m := range mine {
		if strings.EqualFold(m, c.Value) {
			return m
		}
	}
	return ""
}

// setListRepos replaces how the list is read (tests).
func (s *Server) setListRepos(fn func(context.Context, *http.Request) ([]string, error)) {
	s.mu.Lock()
	s.listReposFn = fn
	s.mu.Unlock()
}

// finishHostSignIn is h.Finish that first forgets the "no" answers kept for
// the person on the request: a no given before they signed in with the host
// is out of date the moment they have, so the first page after the sign-in
// asks the host again instead of being refused by it.
func finishHostSignIn(s *Server, h *hostsignin.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key, ok := s.repoListKey(r); ok {
			s.accessSeen.forgetNos(key + " ")
		}
		h.Finish(w, r)
		if key, ok := s.repoListKey(r); ok {
			s.accessSeen.forgetNos(key + " ") // a check that ended during Finish
		}
	}
}

// forgetNos drops the no kept for every entry whose key starts with prefix (a
// person's), and with it the run behind it, so a later page starts its own.
// The time of the no goes on as a floor (notBefore): a check asked before it
// that ends with a yes later still allows nothing.
func (a *accessSeen) forgetNos(prefix string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, el := range a.by {
		if strings.HasPrefix(key, prefix) {
			e := el.Value.(*accessEntry)
			if e.no.After(e.notBefore) {
				e.notBefore = e.no // nothing asked before the forgotten no counts
			}
			e.no, e.run = time.Time{}, nil
		}
	}
}
