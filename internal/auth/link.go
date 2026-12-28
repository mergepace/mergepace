package auth

// Linking sign-in methods (#5331, part 6 of #982; docs/design/access,
// "1. Who are you?", "Linking" and "Sessions"). A second identity is
// linked only with proof from both sides:
//   - the person presses "Link another" on the account page, a
//     same-origin POST (the web side checks it and their fresh sign-in),
//     which starts the link with a one-time state bound to this browser's
//     session (StartLink for GitHub; the web side's company sign-in keeps
//     its own, through SetPending);
//   - they sign in with the second method, which comes back to the
//     ordinary callback. Only a return carrying that state, to the same
//     browser and session, is taken as the link's (linkCallback): it
//     signs nobody in and makes no account, and leaves the identity it
//     proved in a signed proof bound to the session (SetLinkProof);
//   - the confirmation page shows it and links it on a same-origin POST
//     (LinkProofOf, then EndLinkProof).
// A return without that state is an ordinary sign-in, or fails, and one
// for another session or too late stops: neither ever links. Nothing is
// matched by an email.

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"
)

// Where linking goes.
const (
	// LinkPath is the confirmation page a proven second sign-in comes
	// back to.
	LinkPath = "/account/link"
	// NoticePath is where a sign-in goes first when the account's
	// sign-in methods changed since its last sign-in (landing): the
	// account page, which shows what changed.
	NoticePath = "/account"
)

// The kinds the link cookies are signed under (setBound), so neither can
// be taken for a pending sign-in, a state or each other.
const (
	linkStateKind = "mergepace link state\x00"
	linkProofKind = "mergepace link proof\x00"
)

func (s *Sessions) linkName() string      { return s.prefix() + "mp_link" }
func (s *Sessions) linkProofName() string { return s.prefix() + "mp_link_proof" }

// Linking's messages. Each says what to do next.
const (
	MsgLinkEnded     = "Linking stopped: you're no longer signed in here. Sign in, then press Link another on your account page again."
	MsgLinkCancelled = "Linking was cancelled on GitHub. Nothing was linked. Press Link another on your account page to try again."
	msgLinkLate      = "Linking stopped: it took too long, or this browser signed in again meanwhile. Nothing was linked. Press Link another on your account page to try again."
)

// nothingLinked ends a sentence that doesn't say so itself.
const nothingLinked = " Nothing was linked."

// maxProofDisplay bounds the name shown a proof keeps, in characters.
const maxProofDisplay = 200

// StartLink starts linking a GitHub identity to the account signed in on
// r: it keeps a one-time state bound to this browser's session and
// returns GitHub's sign-in address (asking which GitHub account to use),
// where the caller sends the browser. The caller checks first that the
// person may change sign-in methods now (a fresh sign-in, a same-origin
// POST). It fails, setting nothing, without a session.
func (s *Sessions) StartLink(w http.ResponseWriter, r *http.Request) (string, error) {
	if s.anySession(r) == nil {
		return "", errors.New(MsgLinkEnded)
	}
	id := randomID()
	if err := s.setBound(w, r, s.linkName(), linkStateKind, []byte(id), stateKept); err != nil {
		return "", err
	}
	q := url.Values{"client_id": {s.cfg.ClientID}, "state": {id}, "redirect_uri": {s.cfg.PublicURL + callbackPath},
		"prompt": {"select_account"}}
	return s.cfg.GitHubURL + "/login/oauth/authorize?" + q.Encode(), nil
}

// linkCallback answers GitHub's return when it is to a link this
// browser started: it reports false, answering nothing, for any other
// return (no link cookie, or another state), which Callback then takes as
// an ordinary sign-in. One that took over stateTTL, or comes back to
// another session, stops with nothing linked (LinkProblem). A link's
// return never signs in: it proves the GitHub identity, keeps it in the
// link proof and sends the browser to the confirmation page. The GitHub
// token it reads the identity with is dropped.
func (s *Sessions) linkCallback(w http.ResponseWriter, r *http.Request) bool {
	if _, err := r.Cookie(s.linkName()); err != nil {
		return false
	}
	raw, started, here, ok := s.openBound(r, s.linkName(), linkStateKind)
	s.clearCookie(w, s.linkName()) // single use, whatever happens next
	state := r.URL.Query().Get("state")
	if !ok || !ValidID(state) || !hmac.Equal(raw, []byte(state)) {
		return false
	}
	fail := func(code int, problem string) {
		if s.LinkProblem == nil {
			http.Error(w, problem, code)
			return
		}
		s.LinkProblem(w, r, code, problem)
	}
	if s.anySession(r) == nil {
		fail(http.StatusBadRequest, MsgLinkEnded+nothingLinked)
		return true
	}
	if !here || s.cfg.Now().Sub(started) >= stateTTL {
		fail(http.StatusBadRequest, msgLinkLate)
		return true
	}
	if r.URL.Query().Get("error") != "" {
		fail(http.StatusForbidden, MsgLinkCancelled)
		return true
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "GitHub didn't send a sign-in code. Nothing was linked. Press Link another on your account page to try again.")
		return true
	}
	tok, _, err := s.exchange(r.Context(), code)
	if err != nil {
		s.cfg.Log.Warn("link: code exchange failed (check the client ID, secret and callback URL)", "err", err)
		fail(http.StatusBadGateway, "Couldn't finish signing in with GitHub. Nothing was linked. Try again.")
		return true
	}
	user, err := s.fetchUser(r.Context(), tok)
	if err != nil {
		s.cfg.Log.Warn("link: reading the account failed", "err", err)
		fail(http.StatusBadGateway, "Couldn't read your GitHub account. Nothing was linked. Try again.")
		return true
	}
	if err := s.SetLinkProof(w, r, s.identity(user)); err != nil {
		fail(http.StatusInternalServerError, MsgCantSignIn+nothingLinked)
		return true
	}
	http.Redirect(w, r, LinkPath, http.StatusSeeOther)
	return true
}

// anySession is the session on r, also one signed in only through a
// company (session gives GitHub ones only).
func (s *Sessions) anySession(r *http.Request) *session {
	return s.lookup(r, !safeMethod(r.Method))
}

// linkProof is a proven identity as its cookie keeps it.
type linkProof struct {
	Provider string `json:"p"`
	Issuer   string `json:"i"`
	Subject  string `json:"s"`
	Display  string `json:"d"`
}

// SetLinkProof keeps id, an identity a second sign-in in link mode just
// proved, for the confirmation page: signed, bound to this browser's
// session, for 10 minutes. The name shown is cut to maxProofDisplay
// characters.
func (s *Sessions) SetLinkProof(w http.ResponseWriter, r *http.Request, id Identity) error {
	if id.Provider == "" || id.Issuer == "" || id.Subject == "" {
		return errors.New("auth: a link proof needs the identity's provider, issuer and subject")
	}
	d := id.Display
	if utf8.RuneCountInString(d) > maxProofDisplay {
		d = string([]rune(d)[:maxProofDisplay])
	}
	b, err := json.Marshal(linkProof{Provider: id.Provider, Issuer: id.Issuer, Subject: id.Subject, Display: d})
	if err != nil {
		return err
	}
	return s.setBound(w, r, s.linkProofName(), linkProofKind, b, boundTTL)
}

// LinkProofOf gives back the identity SetLinkProof kept, leaving it: ok
// is false when there is none, or it is older than 10 minutes, for
// another session or signed with another secret.
func (s *Sessions) LinkProofOf(r *http.Request) (Identity, bool) {
	raw, _, ok := s.readBound(r, s.linkProofName(), linkProofKind)
	if !ok {
		return Identity{}, false
	}
	var p linkProof
	if json.Unmarshal(raw, &p) != nil || p.Provider == "" || p.Issuer == "" || p.Subject == "" {
		return Identity{}, false
	}
	return Identity{Provider: p.Provider, Issuer: p.Issuer, Subject: p.Subject, Display: p.Display}, true
}

// EndLinkProof removes the link proof (linked, refused or cancelled).
func (s *Sessions) EndLinkProof(w http.ResponseWriter) { s.clearCookie(w, s.linkProofName()) }

// Fresh says how the session asking signed in lately: changing sign-in
// methods, deleting the account and "Sign out everywhere" need a sign-in
// less than FreshSignIn old in this session, through a code host
// (docs/design/access: the company-only exceptions need FreshCompany).
type Fresh int

const (
	// NotFresh: no session, or its sign-in is FreshSignIn old or older.
	NotFresh Fresh = iota
	// FreshCompany: signed in, only through an organization's own
	// provider, less than FreshSignIn ago.
	FreshCompany
	// FreshCodeHost: signed in with GitHub less than FreshSignIn ago.
	FreshCodeHost
)

// Freshness says how the session on r signed in, if less than
// FreshSignIn ago.
func (s *Sessions) Freshness(r *http.Request) Fresh {
	sess := s.anySession(r)
	switch {
	case sess == nil || s.cfg.Now().Sub(sess.created) >= FreshSignIn:
		return NotFresh
	case sess.gitHub():
		return FreshCodeHost
	}
	return FreshCompany
}

// SignedIn says when the session on r signed in (zero without one), and
// the GitHub identity it acts with (ok false for a session signed in only
// through a company).
func (s *Sessions) SignedIn(r *http.Request) (at time.Time, id Identity, ok bool) {
	sess := s.anySession(r)
	if sess == nil {
		return time.Time{}, Identity{}, false
	}
	if !sess.gitHub() {
		return sess.created, Identity{}, false
	}
	return sess.created, s.identity(sess.user), true
}

// Recheck makes this copy read each session of account it keeps from the
// database again at its next request, after a change there ended some
// (an unlinked or moved sign-in method): those are refused from then on
// here, and on other copies at their next check (recheckAfter).
func (s *Sessions) Recheck(account int64) {
	if account <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.sessions {
		if x.user.AccountID == account {
			x.checked = time.Time{}
		}
	}
}

// ChangeNotices is a Backend that keeps the changes of an account's
// sign-in methods (store.DB): a sign-in after one goes to the account
// page first, which shows it.
type ChangeNotices interface {
	// HasAccountChanges reports whether account has a change made before
	// before whose notice wasn't shown yet.
	HasAccountChanges(ctx context.Context, account int64, before time.Time) (bool, error)
}

// landing is where a sign-in that made sess goes: next, or the account
// page first (keeping next) when the account's sign-in methods changed
// since its last sign-in. A database that can't answer sends it to next:
// the notice is kept for the next sign-in.
func (s *Sessions) landing(ctx context.Context, sess *session, next string) string {
	db := s.backend()
	n, ok := db.(ChangeNotices)
	if !ok || sess.user.AccountID == 0 {
		return next
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	has, err := n.HasAccountChanges(ctx, sess.user.AccountID, sess.created)
	if err != nil {
		s.cfg.Log.Warn("sign-in: couldn't read whether the account's sign-in methods changed; the notice waits for the next sign-in", "err", err)
		return next
	}
	if !has {
		return next
	}
	if next == "" || next == "/" || !SafeNext(next) {
		return NoticePath
	}
	return NoticePath + "?next=" + url.QueryEscape(next)
}
