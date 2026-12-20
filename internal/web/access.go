package web

import (
	"container/list"
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A repository page draws at once from a recent "may open" answer (#281,
// owner, 2026-12-20). The first paint of a repository page (Today, Work,
// Team, Rules, Report, a task's page) may use a yes this server copy's own
// live check gave for the same person and repository within accessSeenFor;
// the live check then runs behind the page, and a no drops the answer, so
// the next request and every action refuse. With no such answer the page
// shows only its frame and "Checking you can still open this repository…"
// until the live check answers. Every action keeps its own live check
// (canSee), and parts, htmx requests and JSON always check live. The
// answers are in memory only: never saved, never read by another copy.

const (
	// accessSeenFor is how old a yes may be and still draw a page: the
	// same window as the person's list of repositories.
	accessSeenFor = repoListTTL
	// accessSeenKept caps the answers kept (person and repository); the
	// least recently used is dropped first.
	accessSeenKept = 10000
	// accessRunsMax caps the live checks running behind pages at once.
	accessRunsMax = 64
)

// accessSeen is this copy's answers, by person and repository.
type accessSeen struct {
	mu      sync.Mutex
	order   *list.List // of *accessEntry, most recently used first
	by      map[string]*list.Element
	running int // live checks running behind pages
}

// accessEntry is one person's answer for one repository.
type accessEntry struct {
	key string
	yes time.Time // when the live check that last said yes was asked; zero: no yes kept
	no  time.Time // when the latest live check that said no (or didn't answer) was asked
	run *accessRun
}

// accessRun is a live check behind a page: running, or ended and its
// answer not yet used by a page.
type accessRun struct {
	done chan struct{}
	ok   bool      // set before done closes
	at   time.Time // when it ended; set before done closes
}

func (r *accessRun) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// authCanSee asks the git host whether the person on r can open repo
// (Auth.CanSee; tests may stand in for it).
func (s *Server) authCanSee(ctx context.Context, r *http.Request, repo string) (bool, error) {
	if s.canSeeFn != nil {
		return s.canSeeFn(ctx, r, repo)
	}
	return s.Auth.CanSee(ctx, r, repo)
}

// accessKey is whose answer r asks about repo: the signed-in person's
// account and the repository's lower-case name. False without a signed-in
// person (nothing is kept).
func (s *Server) accessKey(r *http.Request, repo string) (string, bool) {
	if s.Auth == nil {
		return "", false
	}
	_, id := s.userID(r)
	if id == 0 {
		return "", false
	}
	key, ok := s.repoListKey(r)
	if !ok {
		return "", false
	}
	return key + " " + strings.ToLower(repo), true
}

// entryLocked is key's entry, made (and the oldest dropped past the cap)
// when make is true; nil otherwise when there is none. a.mu is held.
func (a *accessSeen) entryLocked(key string, make bool) *accessEntry {
	if a.by == nil {
		a.by = map[string]*list.Element{}
		a.order = list.New()
	}
	if el, ok := a.by[key]; ok {
		a.order.MoveToFront(el)
		return el.Value.(*accessEntry)
	}
	if !make {
		return nil
	}
	for a.order.Len() >= accessSeenKept {
		old := a.order.Back()
		a.order.Remove(old)
		delete(a.by, old.Value.(*accessEntry).key)
	}
	e := &accessEntry{key: key}
	a.by[key] = a.order.PushFront(e)
	return e
}

// noteAccess keeps what a live check asked at asked answered for the
// person on r: a yes (the App asked too, or there is none) is kept with
// when it was asked, unless a check asked at the same time or later said no; anything else (a
// no, or no answer) drops a kept yes. Only a yes is ever kept.
func (s *Server) noteAccess(r *http.Request, out map[string]bool, withApp bool, asked time.Time) {
	if s.Auth == nil {
		return
	}
	// The person's session is looked up before the lock is taken.
	keys := make(map[string]bool, len(out))
	for repo, ok := range out {
		key, has := s.accessKey(r, repo)
		if !has {
			return
		}
		keys[key] = ok
	}
	a := &s.accessSeen
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, ok := range keys {
		switch {
		case ok && (withApp || s.App == nil):
			// A tie with a no keeps the no (fail closed).
			if e := a.entryLocked(key, true); asked.After(e.no) && asked.After(e.yes) {
				e.yes = asked
			}
		case !ok:
			e := a.entryLocked(key, true) // a no is kept too, so a yes asked before it can't win
			e.yes = time.Time{}
			if asked.After(e.no) {
				e.no = asked
			}
		}
	}
}

// firstPaintAccess decides a repository page's first paint for the person on r:
// allowed, or checking (draw only the frame: the live check is still
// running). A recent yes allows at once and starts a live check behind
// the page; without one the page waits for the live check as long as the
// frame waits for a read (frameWait), never longer. A live check's answer
// is used by one page, so a no reached after the frame is refused at once.
func (s *Server) firstPaintAccess(r *http.Request, repo string) (allowed, checking, saved bool) {
	key, ok := s.accessKey(r, repo)
	if !ok {
		return s.canSee(r, repo), false, false
	}
	now := s.Now()
	// The app removed or suspended there (a delivery this copy got):
	// no kept yes counts, the live check decides.
	_, removed := s.removedAt(repo)
	a := &s.accessSeen
	a.mu.Lock()
	e := a.entryLocked(key, true)
	if removed {
		e.yes = time.Time{}
	}
	if !e.yes.IsZero() && !e.yes.After(now) && now.Sub(e.yes) < accessSeenFor {
		if e.run == nil || e.run.ended() {
			if e.run = s.startAccessRun(r, repo); e.run == nil {
				// Too many checks running: this one is live, as before.
				e.yes = time.Time{}
				a.mu.Unlock()
				return s.canSee(r, repo), false, false
			}
		}
		a.mu.Unlock()
		return true, false, true
	}
	run := e.run
	if run != nil && run.ended() {
		// An ended check's no refuses once, if recent; its yes counts
		// only as the kept yes above (a later no may have dropped it).
		e.run = nil
		if !run.ok && !run.at.After(now) && now.Sub(run.at) < accessSeenFor {
			a.mu.Unlock()
			return false, false, false
		}
		run = nil
	}
	if run == nil {
		if run = s.startAccessRun(r, repo); run == nil {
			a.mu.Unlock()
			return s.canSee(r, repo), false, false
		}
		e.run = run
	}
	a.mu.Unlock()

	select {
	case <-run.done:
	case <-s.frameAfter(pageWait(frameWait)):
	case <-r.Context().Done():
	}
	if !run.ended() {
		return false, true, false
	}
	a.mu.Lock()
	if e.run == run {
		e.run = nil
	}
	a.mu.Unlock()
	return run.ok, false, false
}

// startAccessRun starts the live check of repo for the person on r behind
// the page; canSee keeps its answer (noteAccess). A live yes on Today then
// kicks the repository's dispatcher and sets its pace, as opening Today
// does. nil when accessRunsMax checks already run (the caller checks
// live instead). a.mu is held.
func (s *Server) startAccessRun(r *http.Request, repo string) *accessRun {
	a := &s.accessSeen
	if a.running >= accessRunsMax {
		return nil
	}
	a.running++
	run := &accessRun{done: make(chan struct{})}
	req := r.Clone(context.WithoutCancel(r.Context()))
	s.goBackground("access check", func() {
		ok := s.canSee(req, repo)
		run.ok, run.at = ok, s.Now()
		a.mu.Lock()
		a.running--
		a.mu.Unlock()
		close(run.done)
		if ok && req.Pattern == "GET /r/{owner}/{name}/today" {
			s.Launch.kickIfLaunchers(repo)
			s.noteRepoActive(repo)
		}
	})
	return run
}

// accessChecking reports whether a live check of repo for the person on r
// is still running behind a page's frame.
func (s *Server) accessChecking(r *http.Request, repo string) bool {
	key, ok := s.accessKey(r, repo)
	if !ok {
		return false
	}
	a := &s.accessSeen
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entryLocked(key, false)
	return e != nil && e.run != nil && !e.run.ended()
}

// firstPaintTabs are the repository pages whose first paint may use a
// recent answer, by route, with the tab each draws in its frame.
var firstPaintTabs = map[string]string{
	"GET /r/{owner}/{name}/today":     tabToday,
	"GET /r/{owner}/{name}/tasks":     "tasks",
	"GET /r/{owner}/{name}/team":      tabAgents,
	"GET /r/{owner}/{name}/rules":     tabRules,
	"GET /r/{owner}/{name}/report":    tabReport,
	"GET /r/{owner}/{name}/task/{id}": tabToday,
}

// firstPaint is the tab of r when it is a repository page's first paint
// (a plain GET of one of firstPaintTabs, not htmx, a part or JSON).
func firstPaint(r *http.Request) (string, bool) {
	if r.Method != http.MethodGet || isHX(r) || isPartRoute(r) || isJSONRoute(r) {
		return "", false
	}
	tab, ok := firstPaintTabs[r.Pattern]
	return tab, ok
}

// checkingPath is where a page's frame asks whether the check has ended.
func checkingPath(repo string) string { return repoPath(repo) + "/checking" }

// renderChecking draws repo's page frame with the checking line and no
// repository data: the frame's own parts read nothing about repo.
func (s *Server) renderChecking(w http.ResponseWriter, r *http.Request, repo, tab string) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: repo, Repos: s.repoListOf(r, true).repos, Error: "checking"})
	d.Error, d.SSO, d.SSOURL = "", false, ""
	d.Repo, d.Tab, d.Checking = repo, tab, checkingPath(repo)
	s.render(w, "checking", "layout.html", d)
}

// accessCheckPart answers a frame's question: while the check runs, the
// same question again; once it has ended, a reload, so the page draws
// from its answer (or refuses). It starts no check and tells nothing
// about the repository.
func (s *Server) accessCheckPart(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	if !validRepo(repo) {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !isHX(r) {
		http.Redirect(w, r, todayPath(repo), http.StatusSeeOther)
		return
	}
	if s.accessChecking(r, repo) {
		s.render(w, "checking", "checking-ask", checkingPath(repo))
		return
	}
	w.Header().Set("HX-Refresh", "true")
}
