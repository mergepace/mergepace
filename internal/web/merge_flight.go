package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/access"
)

// rulesQuickWait is how long a page waits for the person's role on a
// repository before it draws from what is kept (rulesRoleReady).
const rulesQuickWait = 700 * time.Millisecond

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

// asSaveAnswer is r marked as the answer to a save of a setting
// (afterSaveAnswer); other actions, such as marking a check not run, show
// what they changed from a fresh read.
func asSaveAnswer(r *http.Request) *http.Request {
	if fresh, _ := r.Context().Value(rulesFreshKey{}).(bool); fresh {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), rulesPressKey{}, true))
}

// afterSaveAnswer says r is the answer to a save of a setting: the
// "Set for you" controls (renderSet), or the Rules page a save's redirect
// is read as (rulesBodyWriter).
func afterSaveAnswer(r *http.Request) bool {
	pressed, _ := r.Context().Value(rulesPressKey{}).(bool)
	return pressed
}

// rulesPressKey marks the Rules page a save's answer is drawn as.
type rulesPressKey struct{}

// rulesFreshKey marks an action whose answer shows the list of pull
// requests as it just changed it, so it is read again, not kept.
type rulesFreshKey struct{}

// freshListAnswer is r marked so a Rules answer reads the list again.
func freshListAnswer(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), rulesFreshKey{}, true))
}
