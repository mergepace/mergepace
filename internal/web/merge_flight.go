package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/access"
)

// rulesQuickWait is how long a load of the Rules tab waits for the page
// before it answers the saved rules and asks again by itself (#3426, #4200):
// the page reads the code host in many places, and each read keeps going in
// the background, so the next load finds them kept.
const rulesQuickWait = 700 * time.Millisecond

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
