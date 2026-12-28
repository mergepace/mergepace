package web

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// A repository page draws at once from a recent "may open" answer (#281,
// owner, 2026-12-20). The first paint of a repository page (Today, Work,
// Team, Rules, Report, a task's page) may use a yes this server copy's own
// live check gave for the same person and repository within accessSeenFor;
// the live check then runs behind the page, and a no (or a check that
// didn't answer, or crashed) drops the yes and is kept in its place, so
// the next first paint is refused unless a live check says yes in time,
// and every action refuses. With neither the page shows only its frame and
// "Checking you can still open this repository…" until the live check
// answers: the frame asks for the page again at once, and that request is
// held until the check ends (accessHold). Every action keeps its own live check
// (canSee), and parts, htmx requests and JSON always check live. The
// answers are in memory only: never saved, never read by another copy.

const (
	// accessSeenFor is how old a yes may be and still draw a page: the
	// same window as the person's list of repositories.
	accessSeenFor = repoListTTL
	// accessSeenKept caps the answers kept (person and repository); the
	// least recently used is dropped first, and a no dropped still stops
	// a yes asked before it (accessSeen.droppedNo).
	accessSeenKept = 10000
	// accessRunsMax caps the live checks running behind pages at once.
	accessRunsMax = 64
	// accessHold is how long the request of a page's frame (soonHeader)
	// waits for the check to end: a little over the 5 seconds a check may
	// take (access), so it nearly always answers with the page or the no.
	accessHold = 6 * time.Second
)

// accessSeen is this copy's answers, by person and repository.
type accessSeen struct {
	mu      sync.Mutex
	order   *list.List // of *accessEntry, most recently used first
	by      map[string]*list.Element
	running int // live checks running behind pages
	// droppedNo is the latest no dropped past the cap: a yes asked at or
	// before it is never kept, for any entry made after (fail closed).
	droppedNo time.Time
}

// accessEntry is one person's answer for one repository.
type accessEntry struct {
	key string
	yes time.Time // when the live check that last said yes was asked; zero: no yes kept
	no  time.Time // when the latest live check that said no (or didn't answer) was asked
	// notBefore is droppedNo when the entry was made: a yes asked at or
	// before it isn't kept (it may be older than a no dropped past the cap).
	notBefore time.Time
	run       *accessRun
}

// accessRun is a live check behind a page, running or ended; its answer
// is kept in the entry (noteAccess), not in the run.
type accessRun struct {
	done  chan struct{}
	asked time.Time // when the page that started it asked
	ok    bool      // set before done closes; false if the check crashed
}

// yesLocked reports whether run, ended, said yes and that yes still
// stands for e: asked after every no kept for e and after any no dropped
// past the cap. A yes that a later no overtook while it ran allows
// nothing. a.mu is held.
func (run *accessRun) yesLocked(e *accessEntry) bool {
	return run.ok && e != nil && run.asked.After(e.no) && run.asked.After(e.notBefore)
}

func (r *accessRun) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// hostCheck is one repository's answer in access: the person can open
// repo on the git host and, with withApp, the App is installed there. One on
// another code host answers for itself (canSeeElsewhere). Any
// panic in it (the person's check, the App's) answers an error, so it
// counts as no answer (fail closed), never a crash; only the panic's type
// is logged, never its value (it may hold a request or a token).
func (s *Server) hostCheck(ctx context.Context, r *http.Request, repo string, withApp bool) (ok bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			s.Log.Error("access check panicked", "panic", fmt.Sprintf("%T", v), "stack", string(debug.Stack()))
			ok, err = false, errors.New("access check panicked")
		}
	}()
	if ok, elsewhere, err := canSeeElsewhere(ctx, s, r, repo); elsewhere {
		return ok, err
	}
	ok, err = s.authCanSee(ctx, r, repo)
	if err != nil || !ok || !withApp || s.App == nil {
		return ok, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	_, err = s.App.Installation(ctx, owner, name)
	if errors.Is(err, ghapp.ErrNotInstalled) {
		return false, nil
	}
	return err == nil, err
}

// repoSeer is a reader that knows whether the person with a web session's hash
// can open its repository, with their own sign-in on its host
// (hostsource.Repo).
type repoSeer interface {
	CanSee(ctx context.Context, session string) (bool, error)
}

// canSeeElsewhere is whether the person on r can open repo when it isn't on the
// main host (Router.SourceOf); elsewhere is false for one that is. The main host
// is never asked in its place, as it can have another repository by that name.
func canSeeElsewhere(ctx context.Context, s *Server, r *http.Request, repo string) (ok, elsewhere bool, err error) {
	src := sourceElsewhere(s.Router, repo)
	if src == nil {
		return false, false, nil
	}
	if seer, is := src.(repoSeer); is && s.Auth != nil {
		if session := s.Auth.SessionHash(r); session != "" {
			ok, err = seer.CanSee(ctx, session)
		}
	}
	return ok && err == nil, true, err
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
		oe := old.Value.(*accessEntry)
		// Its no (or the floor it was made with) still stops older yeses.
		for _, at := range []time.Time{oe.no, oe.notBefore} {
			if at.After(a.droppedNo) {
				a.droppedNo = at
			}
		}
		a.order.Remove(old)
		delete(a.by, oe.key)
	}
	e := &accessEntry{key: key, notBefore: a.droppedNo}
	a.by[key] = a.order.PushFront(e)
	return e
}

// noteAccess keeps what a live check asked at asked answered for the
// person on r: a yes (the App asked too, or there is none) is kept with
// when it was asked, only if it was asked after every no and every yes
// kept so far (a tie keeps the no) and after any no dropped past the cap;
// anything else (a no, or no answer) drops a kept yes and is kept with
// when it was asked.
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
			if e := a.entryLocked(key, true); asked.After(e.no) && asked.After(e.yes) && asked.After(e.notBefore) {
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

// firstPaintAccess decides a repository page's first paint for the person
// on r: allowed, or checking (draw only the frame: the live check is still
// running). saved says the answer is a kept yes, not a live check's. A
// recent yes allows at once, with a live check behind the page. Otherwise
// the page waits for the live check as long as the frame waits for a read
// (frameWait), never longer; if it hasn't answered by then, a recent kept
// no (or a check that didn't answer) refuses, and with none the frame is
// drawn. An ended check's answer is never used up: it is kept in the entry
// (noteAccess), so a background request for the same page can't take a no
// that the next visit needs. The frame's own request (soonHeader) waits up to
// accessHold instead, so the page comes as soon as the check ends.
//
// The page also needs the person's list of repositories (repoListOf) and
// their role here (permissionWithID). Back after a few minutes all three are
// old, and one read after another held the page past soonWait (#981). None
// needs another one's answer, so the list starts before the wait for the
// access check, and the role once the person may open the repository. The
// page asks for each as before and joins the read under way: nothing is
// kept longer.
func (s *Server) firstPaintAccess(r *http.Request, repo string) (allowed, checking, saved bool) {
	key, ok := s.accessKey(r, repo)
	if !ok {
		return s.canSee(r, repo), false, false
	}
	repoListAhead(s, r)
	now := s.Now()
	recent := func(at time.Time) bool { return !at.IsZero() && !at.After(now) && now.Sub(at) < accessSeenFor }
	// The app removed or suspended there (a delivery this copy got):
	// no kept yes counts, the live check decides.
	_, removed := s.removedAt(repo)
	a := &s.accessSeen
	a.mu.Lock()
	e := a.entryLocked(key, true)
	if removed {
		e.yes = time.Time{}
	}
	if recent(e.yes) {
		if e.run == nil || e.run.ended() {
			if e.run = s.startAccessRun(r, repo, key, now); e.run == nil {
				// Too many checks running: this one is live, as before.
				e.yes = time.Time{}
				a.mu.Unlock()
				return s.canSee(r, repo), false, false
			}
		}
		a.mu.Unlock()
		roleAhead(s, r, repo)
		return true, false, true
	}
	refused := recent(e.no) // a recent no refuses if the live check is slow
	run := e.run
	if run == nil || run.ended() {
		if run = s.startAccessRun(r, repo, key, now); run == nil {
			a.mu.Unlock()
			return s.canSee(r, repo), false, false
		}
		e.run = run
	}
	a.mu.Unlock()

	if framed(r) && !refused {
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(accessHold))
		select {
		case <-run.done:
		case <-ctx.Done():
		}
		cancel()
	} else {
		select {
		case <-run.done:
		case <-s.frameAfter(pageWait(frameWait)):
		case <-r.Context().Done():
		}
	}
	if !run.ended() {
		return false, !refused, false
	}
	// A yes counts only if no no overtook it while it ran (a page that
	// joined a check started before an action's no). Look the entry up
	// again: it may have been dropped past the cap, and a later no made
	// a new one, while this page waited. No entry means no.
	a.mu.Lock()
	yes := run.yesLocked(a.entryLocked(key, false))
	a.mu.Unlock()
	if yes {
		roleAhead(s, r, repo)
	}
	return yes, false, false
}

// roleAheadFor bounds the read of the role started ahead of the page.
const roleAheadFor = 10 * time.Second

// roleAhead starts the read of the role on repo of the person on r, who may
// open it. It is read as for any page: an answer up to permTTL old is used,
// and the page joins a read under way (sharedAccountCtx). Its answer is only
// kept: whoever needs it asks, and handles a failure.
func roleAhead(s *Server, r *http.Request, repo string) {
	if s.Auth == nil || s.App == nil {
		return
	}
	u := s.Auth.Current(r)
	if u == nil {
		return
	}
	base := context.WithoutCancel(r.Context())
	s.goBackground("role ahead of the page", func() {
		ctx, cancel := context.WithTimeout(base, roleAheadFor)
		defer cancel()
		_, _ = s.permission(ctx, u.Login, u.ID, repo, false)
	})
}

// startAccessRun starts the live check of repo for the person on r (whose
// answers are kept under key) behind the page, asked at asked; canSee keeps
// its answer (noteAccess), and runAccessCheck ends the run however the
// check ends. A live yes on Today then kicks the repository's dispatcher
// and sets its pace, as opening Today does. nil when accessRunsMax checks
// already run (the caller checks live instead). a.mu is held.
func (s *Server) startAccessRun(r *http.Request, repo, key string, asked time.Time) *accessRun {
	a := &s.accessSeen
	if a.running >= accessRunsMax {
		return nil
	}
	a.running++
	run := &accessRun{done: make(chan struct{}), asked: asked}
	req := r.Clone(context.WithoutCancel(r.Context()))
	s.goBackground("access check", func() {
		if ok := s.runAccessCheck(req, repo, key, asked, run); ok && req.Pattern == "GET /r/{owner}/{name}/today" {
			s.Launch.kickIfLaunchers(repo)
			s.noteRepoActive(repo)
		}
	})
	return run
}

// runAccessCheck is run's live check; true only for a yes no later no
// overtook (yesLocked), so a stale yes kicks nothing. Its deferred end runs
// however the check ends, a panic included: the run is counted out, marked
// ended, and a check that didn't finish drops the kept yes and keeps a no
// asked at asked.
func (s *Server) runAccessCheck(req *http.Request, repo, key string, asked time.Time, run *accessRun) (ok bool) {
	a := &s.accessSeen
	finished := false
	defer func() {
		a.mu.Lock()
		a.running--
		if !finished {
			if e := a.entryLocked(key, false); e != nil {
				e.yes = time.Time{}
				if asked.After(e.no) {
					e.no = asked
				}
			}
		}
		run.ok = ok && finished
		ok = run.yesLocked(a.entryLocked(key, false))
		a.mu.Unlock()
		close(run.done)
	}()
	ok = s.canSee(req, repo)
	finished = true
	return ok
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
	"GET /r/{owner}/{name}/agents":    tabAgents,
	"GET /r/{owner}/{name}/merging":   tabRules,
	"GET /r/{owner}/{name}/knowledge": tabKnowledge,
	"GET /r/{owner}/{name}/report":    tabReport,
	"GET /r/{owner}/{name}/task/{id}": tabToday,
	// The old addresses of Agents and Merging lead on once access is known.
	"GET /r/{owner}/{name}/team":  tabAgents,
	"GET /r/{owner}/{name}/rules": tabRules,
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

// framed says r is sent by a page's frame, asking for the page itself.
func framed(r *http.Request) bool { return r.Header.Get(soonHeader) != "" }

// checkingPath is where a page's frame asks whether the check has ended, once
// its held request has run out.
func checkingPath(repo string) string { return repoPath(repo) + "/checking" }

// renderChecking draws repo's page frame with the checking line and no
// repository data: the frame's own parts read nothing about repo. The frame
// asks for the page itself (d.CheckingSoon); one drawn for that request, whose check
// outlasted accessHold, asks every second whether it has ended instead.
func (s *Server) renderChecking(w http.ResponseWriter, r *http.Request, repo, tab string) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: repo, Repos: s.repoListOf(r, true).repos, Error: "checking"})
	d.Error, d.SSO, d.SSOURL = "", false, ""
	d.Repo, d.Tab, d.Checking = repo, tab, checkingPath(repo)
	if !framed(r) {
		d.CheckingSoon, d.Checking = true, r.URL.RequestURI()
	}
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
