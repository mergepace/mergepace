package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/github"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rulesQuickWait is how long a load of the Rules tab waits for the page
// before it answers the saved rules and asks again by itself (#3426, #4200):
// the page reads the code host in many places, and each read keeps going in
// the background, so the next load finds them kept.
const rulesQuickWait = 700 * time.Millisecond

// rulesRefreshWait is how long the page's own request for the rest waits
// for the build under way (#4200): one request, answered the moment the
// build is done, not a ladder of fixed delays.
const rulesRefreshWait = 25 * time.Second

// rulesRefreshMax is how many times the saved-rules page asks again (each
// time waiting up to rulesRefreshWait); after that it says to reload.
const rulesRefreshMax = 4

// rulesFlightRunMax bounds the builds running at once (#3926); past it a
// load answers "Checking…" and starts none: its refresh asks again later.
const rulesFlightRunMax = 8

// rulesFlightKeep is how long a finished build's answer is kept (#3926,
// #4200): a visit within it gets the full page at once. A save or an event
// that changes what Rules shows drops it sooner (dropRules).
const rulesFlightKeep = time.Minute

// rulesFlightMax bounds the builds kept, running or finished; past it the
// oldest finished one is dropped.
const rulesFlightMax = 500

// rulesFlight is one build of the Rules page for one viewer: the answer is
// kept as written (status, headers, body) once done closes.
type rulesFlight struct {
	done   chan struct{}
	status int
	header http.Header
	body   []byte
	// finished and at (under the set's lock): the build is over, and when.
	finished bool
	at       time.Time
	// canEdit is what the access answers kept for the viewer said when the
	// build ran (keptCanEdit): a kept build is used only while they still
	// say it, so a fresh answer that took a right away shows at once.
	canEdit bool
}

// rulesFlightSet keeps the builds of the Rules page by repository, viewer
// and address: those running, and for rulesFlightKeep those finished, so
// the refresh that comes after "Checking…" gets the answer at once.
type rulesFlightSet struct {
	mu      sync.Mutex
	m       map[string]*rulesFlight
	running int
	// keep is how long a finished build is kept; 0 is rulesFlightKeep, and
	// below 0 nothing finished is kept (tests that change what the page
	// reads without an event set it).
	keep time.Duration
	// soons are every page's builds behind their frame (soon.go).
	soons soonSet
}

// keepFor is how long a finished build is kept. Under set.mu.
func (set *rulesFlightSet) keepFor() time.Duration {
	if set.keep == 0 {
		return rulesFlightKeep
	}
	return set.keep
}

// isDone is whether fl's build is over (its answer can be read).
func (set *rulesFlightSet) isDone(fl *rulesFlight) bool {
	set.mu.Lock()
	defer set.mu.Unlock()
	return fl.finished
}

// forget drops fl, the build kept under key, when it is still the one there.
func (set *rulesFlightSet) forget(key string, fl *rulesFlight) {
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.m[key] == fl {
		delete(set.m, key)
	}
}

// join is the build for key, and whether the caller must start it. A
// running build is joined. A finished one is handed over to every load for
// rulesFlightKeep (#4200); an older one is forgotten and rebuilt. full: too
// many are running, and nothing is started.
func (set *rulesFlightSet) join(key string, now time.Time) (fl *rulesFlight, start, full bool) {
	set.mu.Lock()
	defer set.mu.Unlock()
	if fl, ok := set.m[key]; ok {
		switch {
		case !fl.finished:
			return fl, false, false
		case now.Sub(fl.at) < set.keepFor():
			return fl, false, false
		}
		delete(set.m, key)
	}
	if set.running >= rulesFlightRunMax {
		return nil, false, true
	}
	if set.m == nil {
		set.m = map[string]*rulesFlight{}
	}
	if len(set.m) >= rulesFlightMax {
		set.sweep(now)
	}
	fl = &rulesFlight{done: make(chan struct{})}
	set.m[key] = fl
	set.running++
	return fl, true, false
}

// drop forgets every build of the repositories matching scope, a repository
// ("owner/name") or every repository of an owner ("owner/"), finished or
// running: a running one still answers those already waiting for it, but
// nobody after the change gets it (it isn't kept when it finishes).
func (set *rulesFlightSet) drop(scope string) {
	scope = strings.ToLower(scope)
	prefix := scope + "|"
	if strings.HasSuffix(scope, "/") {
		prefix = scope
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	for k := range set.m {
		if strings.HasPrefix(k, prefix) {
			delete(set.m, k)
		}
	}
}

// dropRules forgets the kept Rules builds of scope (see rulesFlightSet.drop):
// something that Rules shows changed, so no page may show a build from
// before it.
func (s *Server) dropRules(scope string) { s.rulesFlights.drop(scope) }

// sweep drops finished builds kept too long and, if still too many, the
// oldest finished one. Under set.mu.
func (set *rulesFlightSet) sweep(now time.Time) {
	oldKey, old := "", time.Time{}
	for k, fl := range set.m {
		if !fl.finished {
			continue
		}
		if now.Sub(fl.at) >= set.keepFor() {
			delete(set.m, k)
			continue
		}
		if oldKey == "" || fl.at.Before(old) {
			oldKey, old = k, fl.at
		}
	}
	if len(set.m) >= rulesFlightMax && oldKey != "" {
		delete(set.m, oldKey)
	}
}

// finish marks fl, the build under key, over at now: kept for the refresh.
func (set *rulesFlightSet) finish(key string, fl *rulesFlight, now time.Time) {
	set.mu.Lock()
	defer set.mu.Unlock()
	fl.finished, fl.at = true, now
	set.running--
	if set.m[key] != fl {
		return // dropped meanwhile
	}
	if fl.status != http.StatusOK {
		delete(set.m, key) // an error page is never kept
		return
	}
	set.sweep(now)
}

// flightWriter takes a handler's answer, to be sent later.
type flightWriter struct {
	h      http.Header
	status int
	b      bytes.Buffer
}

func (w *flightWriter) Header() http.Header { return w.h }

func (w *flightWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *flightWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.b.Write(p)
}

// rulesFlightKey is the build r asks for: the repository, who is looking
// (what they may change is part of the page) and the address, without the
// refresh count.
func (s *Server) rulesFlightKey(r *http.Request, repo string) string {
	who := ""
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			who = strconv.FormatInt(u.ID, 10)
		}
	}
	q := r.URL.Query()
	q.Del("refreshed")
	// A refresh asks for the body alone: not the same answer.
	return strings.ToLower(repo) + "|" + who + "|" + r.Header.Get("HX-Target") + "|" + q.Encode()
}

// rulesPageQuick is GET of the Rules tab (#3426). The page reads the code
// host in many places (who may change it, the check's state, the approvers,
// the open pull requests): on a cold load it builds in the background
// (rulesPage, as it always did) and waits a moment for it. If it is done,
// that is the page. If not, the person gets the "Checking…" page at once,
// which shows no rule and no state (never a looser one) and asks again by
// itself; each read the build finishes is kept, so the next load is quick
// and the refresh picks up the same build. Saves and what they re-read are
// not changed: rulesPage is still read fresh there.
func (s *Server) rulesPageQuick(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) || r.Header.Get("HX-Boosted") != "" {
		// Rules is Merging, Knowledge, Work and Agents now. A page of the
		// old Rules that is still open asks for its body with script, and
		// gets it below, until that page is deleted.
		http.Redirect(w, r, rulesMoved(r, repo), http.StatusSeeOther)
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("refreshed"))
	if n == 0 && plainRulesLoad(r) {
		// The last saved list answers at once, however old (rulessnap.go);
		// with none saved, or no role to be had, the build below runs. The
		// page's own request for the rest waits for that build: answered
		// with the same list, it would use up its tries (rulesRefreshMax)
		// before the new one is there.
		if rulesSnap.known(s, repo) {
			if v := s.rulesSnapFor(r, repo); v.Has {
				rulesRoleReady(s, r, repo)
				if s.rulesFromSavedWith(w, r, repo, n, v) {
					return
				}
			}
		}
	}
	key := s.rulesFlightKey(r, repo)
	fl, start, full := s.rulesFlights.join(key, s.Now())
	if fl != nil && !start && s.rulesFlights.isDone(fl) && fl.canEdit != s.keptCanEdit(r, repo) {
		// The viewer's access answer changed since this was built.
		s.rulesFlights.forget(key, fl)
		fl, start, full = s.rulesFlights.join(key, s.Now())
	}
	if full {
		// Too many builds running: start none, the refresh asks again.
		if !s.rulesFromSaved(w, r, repo, n) {
			s.rulesReading(w, r, repo, n)
		}
		return
	}
	if start {
		go s.buildRules(fl, key, repo, r)
	}
	wait := s.rulesWait
	if wait == 0 {
		wait = pageWait(rulesQuickWait)
		if n > 0 {
			wait = pageWait(rulesRefreshWait)
		}
	}
	var timeUp <-chan time.Time // nil with noWait: the wait is over at once
	if wait != noWait {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeUp = t.C
	}
	select {
	case <-fl.done:
		// A build that is already done answers, even when the wait has
		// also run out: select picks at random when both are ready.
	default:
		if wait == noWait {
			if !s.rulesFromSaved(w, r, repo, n) {
				s.rulesReading(w, r, repo, n)
			}
			return
		}
		select {
		case <-fl.done:
		case <-timeUp:
			if !s.rulesFromSaved(w, r, repo, n) {
				s.rulesReading(w, r, repo, n)
			}
			return
		case <-r.Context().Done():
			return
		}
	}
	for k, v := range fl.header {
		w.Header()[k] = v
	}
	w.WriteHeader(fl.status)
	_, _ = w.Write(fl.body)
}

// buildRules is rulesPage for fl, on its own time limit (the person may
// have left), kept as written.
func (s *Server) buildRules(fl *rulesFlight, key, repo string, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	fw := &flightWriter{h: http.Header{}}
	defer func() {
		if p := recover(); p != nil {
			s.Log.Error("rules page", "panic", p)
			fw = &flightWriter{h: http.Header{}, status: http.StatusInternalServerError}
			fw.b.WriteString("Something went wrong on this page. Reload it.")
		}
		fl.status, fl.header, fl.body = fw.status, fw.h, fw.b.Bytes()
		if fl.status == 0 {
			fl.status = http.StatusOK
		}
		s.rulesFlights.finish(key, fl, s.Now())
		close(fl.done)
	}()
	s.rulesPage(fw, r.WithContext(ctx))
	fl.canEdit = s.keptCanEdit(r.WithContext(ctx), repo)
}

// keptHostKey marks a context whose reads never go to the code host: the
// Rules page drawn from what Mergepace keeps (#5658).
type keptHostKey struct{}

// withKeptHost is ctx for a page built from kept state alone: access from
// the answers already kept (keptRoles), the check's state from the saved
// fact, and no list of pull requests.
func withKeptHost(ctx context.Context) context.Context {
	return context.WithValue(ctx, keptHostKey{}, true)
}

// keptHost says whether ctx is withKeptHost's.
func keptHost(ctx context.Context) bool {
	on, _ := ctx.Value(keptHostKey{}).(bool)
	return on
}

// rulesFromSaved answers a load that couldn't wait with the whole page
// drawn from what Mergepace keeps (#5658): the saved rules and settings,
// the kept access answer and the saved state of the check. Only the open
// pull requests, which need the code host, say they are being read, and the
// page asks again by itself for the real one. It reports false (and writes
// nothing) when the saved rules or the person's access aren't kept yet:
// the short page answers then.
func (s *Server) rulesFromSaved(w http.ResponseWriter, r *http.Request, repo string, n int) bool {
	return s.rulesFromSavedWith(w, r, repo, n, nil)
}

// rulesFromSavedWith is rulesFromSaved; with facts (the saved list of the
// open pull requests, rulessnap.go) it also shows that list, and asks again
// only while a read runs behind it.
func (s *Server) rulesFromSavedWith(w http.ResponseWriter, r *http.Request, repo string, n int, facts *rulesSnapView) bool {
	if s.Settings == nil {
		return false
	}
	ctx := withKeptHost(r.Context())
	if facts != nil {
		ctx = context.WithValue(ctx, rulesSnapKey{}, facts)
	}
	if _, err := s.repoConfigSaved(ctx, repo); settingsStop(err) || !s.settingsReady() {
		return false
	}
	if s.Auth != nil && !s.keptAccessKnown(r, repo) {
		return false
	}
	href := ""
	if n >= 0 && n < rulesRefreshMax && (facts == nil || facts.Updating) {
		q := r.URL.Query()
		q.Set("refreshed", strconv.Itoa(n+1))
		href = repoPath(repo) + "/rules?" + q.Encode()
	}
	fw := &flightWriter{h: http.Header{}}
	s.rulesPageWith(fw, r.WithContext(ctx), href)
	if fw.status != 0 && fw.status != http.StatusOK {
		return false
	}
	for k, v := range fw.h {
		w.Header()[k] = v
	}
	_, _ = w.Write(fw.b.Bytes())
	return true
}

// rulesRoleReady waits, at most rulesQuickWait, for the role on repo of the
// person on r when none is kept: the saved list is drawn for a known role,
// and after a pause the role's read, started with the page (roleAhead), is
// still under way. A read that fails or takes longer is the build's to say.
func rulesRoleReady(s *Server, r *http.Request, repo string) {
	if s.Auth == nil || s.App == nil || s.keptAccessKnown(r, repo) {
		return
	}
	u := s.Auth.Current(r)
	if u == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(rulesQuickWait))
	defer cancel()
	_, _ = s.permission(ctx, u.Login, u.ID, repo, false)
}

// keptAccessKnown is whether the person's access to repo is answered from
// what is already kept.
func (s *Server) keptAccessKnown(r *http.Request, repo string) bool {
	u := s.Auth.Current(r)
	if u == nil {
		return false
	}
	_, err := keptRoles{s}.Role(r.Context(), access.Who{Login: u.Login, AccountID: u.ID}, access.Repo(repo), false)
	return err == nil
}

// rulesReading answers a load that couldn't wait: the page's frame with the
// saved rules (readingFromSaved) and a link that asks again; with htmx, it
// asks by itself at once, and that request waits for the build (#4200).
// Nothing is read from the code host beyond what every page's frame uses.
func (s *Server) rulesReading(w http.ResponseWriter, r *http.Request, repo string, n int) {
	href := ""
	if n >= 0 && n < rulesRefreshMax {
		q := r.URL.Query()
		q.Set("refreshed", strconv.Itoa(n+1))
		href = repoPath(repo) + "/rules?" + q.Encode()
	}
	f := &mergeForm{Repo: repo, Reading: true, RefreshHref: href}
	s.readingFromSaved(r, repo, f)
	f.Top = s.rulesTopFor(r.Context(), repo, f)
	d := s.page(r, pageData{Title: "Merging for " + repo, Repo: repo, Repos: s.myRepos(r), Tab: tabRules, Merge: f})
	s.rememberRepo(w, r, repo)
	if r.Header.Get("HX-Target") == rulesBodyID && s.renderHX(w, r, "rules", "rules-body", d) {
		return
	}
	s.render(w, "rules", "layout.html", d)
}

// readingFromSaved fills the "Checking…" page with what needs no code host
// answer (#3929): the merge stop with Resume merging, and the saved merge
// rules, both from the database; and, when the host's limit is used up,
// why the rest waits. Whether the person may resume comes from an access
// answer already kept (never a new call): without one, the button waits
// for the page to load.
func (s *Server) readingFromSaved(r *http.Request, repo string, f *mergeForm) {
	if cfg, err := s.repoConfigSaved(r.Context(), repo); !settingsStop(err) {
		f.SavedLines, f.SavedKnown = ruleSentences(cfg.Merge, false), true
		f.Stop = s.stopViewFor(repo, cfg.Merge, s.keptCanEdit(r, repo))
	}
	if s.GitHub != nil {
		owner, name, _ := strings.Cut(repo, "/")
		var until time.Time
		var rl *github.RateLimitError
		var bd *github.BudgetError
		switch err := s.GitHub.Limited(owner, name); {
		case errors.As(err, &rl) && !rl.Secondary:
			until = rl.Until
		case errors.As(err, &bd):
			until = bd.Until
		}
		if !until.IsZero() {
			f.Limit = fmt.Sprintf("GitHub's limit for this hour is nearly used up (resets at %s UTC). Showing what Mergepace saw last.", until.UTC().Format("15:04"))
		}
	}
}

// keptCanEdit is whether the person may change this repository's rules,
// from an access answer already kept (permTTL): false when there is none,
// so a button waits rather than showing on a guess. It never calls the
// code host. The save itself still asks afresh.
func (s *Server) keptCanEdit(r *http.Request, repo string) bool {
	if s.Settings == nil {
		return false
	}
	if s.Auth == nil {
		return true
	}
	u := s.Auth.Current(r)
	if u == nil {
		return false
	}
	ok, _ := (access.Checker{Roles: keptRoles{s}}).Shown(r.Context(), access.Who{Login: u.Login, AccountID: u.ID}, access.EditSettings, access.Repo(repo))
	return ok
}

// keptRoles answers from the access answers codeHostRoles already kept,
// and says it can't answer otherwise.
type keptRoles struct{ s *Server }

var errNoKeptRole = errors.New("no kept access answer")

func (k keptRoles) Role(_ context.Context, who access.Who, level access.Level, _ bool) (access.Role, error) {
	k.s.permMu.Lock()
	e, ok := k.s.permsCache().Get(permKey(who.Login, who.AccountID, level.Name, false))
	k.s.permMu.Unlock()
	if !ok || k.s.Now().Sub(e.at) >= permTTL {
		return access.None, errNoKeptRole
	}
	return access.FromCodeHost(e.perm), nil
}
