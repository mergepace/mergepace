package auth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DeviceOf names the browser and system a User-Agent header names, coarsely
// ("Firefox on Linux", "Safari on iPhone"), for the account page: never the
// header itself, which can be long and identifying. "" when it names
// neither.
func DeviceOf(ua string) string {
	has := func(s string) bool { return strings.Contains(ua, s) }
	browser := ""
	switch {
	case has("Edg/"):
		browser = "Edge"
	case has("OPR/"):
		browser = "Opera"
	case has("Firefox/") || has("FxiOS/"):
		browser = "Firefox"
	case has("Chrome/") || has("CriOS/"):
		browser = "Chrome"
	case has("Safari/"):
		browser = "Safari"
	}
	system := ""
	switch {
	case has("iPhone"):
		system = "iPhone"
	case has("iPad"):
		system = "iPad"
	case has("Android"):
		system = "Android"
	case has("CrOS"):
		system = "ChromeOS"
	case has("Windows"):
		system = "Windows"
	case has("Macintosh") || has("Mac OS X"):
		system = "Mac"
	case has("Linux"):
		system = "Linux"
	}
	switch {
	case browser != "" && system != "":
		return browser + " on " + system
	case browser != "":
		return browser
	case system != "":
		return "A browser on " + system
	}
	return ""
}

// sameAccount reports whether a and b are the same person: the same
// account, or the same GitHub account (sessions without an account ID:
// without a database, or saved before accounts). Sessions with no GitHub
// sign-in are matched by their account only.
func sameAccount(a, b User) bool {
	return (a.ID != 0 && a.ID == b.ID) || (a.AccountID != 0 && a.AccountID == b.AccountID)
}

// idleEnd is when a session used at now ends without another request:
// idleTTL later, but never past its end.
func idleEnd(now, expires time.Time) time.Time {
	if end := now.Add(idleTTL); end.Before(expires) {
		return end
	}
	return expires
}

// MsgCantSignIn is the answer when signing in can't finish because the
// database, where sessions are kept, can't save the new session or end the
// browser's earlier one now. It says what to do next, also when the database stays down.
const MsgCantSignIn = "Couldn't finish signing in: Mergepace can't reach its database right now. Try again in a minute. If it keeps happening, tell whoever runs this server."

// MsgSignedOutSince is the answer when a new session is refused because
// its account signed out everywhere at the same moment (ErrSignedOutSince).
const MsgSignedOutSince = "You were signed out everywhere while this sign-in was in progress, so it was stopped. Sign in again in a minute."

// MsgLeftCompany is said to someone whose company turned their sign-in off
// (ErrLeftCompany).
const MsgLeftCompany = "Your company turned off your sign-in to Mergepace. Ask whoever runs your company's sign-in, or sign in another way."

// msgCantEnd is the answer when a session kept in the database can't be
// ended there now.
const msgCantEnd = "Couldn't sign you out. Try again in a moment."

// endSaved ends session id in the database, when sessions are kept there.
// It reports false, logging why, when they are but the database isn't
// connected or the delete failed: the session would go on working, so the
// caller mustn't report it ended.
func (s *Sessions) endSaved(ctx context.Context, id, msg string) bool {
	if s.db == nil {
		return true
	}
	db := s.backend()
	if db == nil {
		s.cfg.Log.Warn(msg, "err", "the database isn't connected")
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	if err := db.DeleteSignIn(ctx, hashID(id)); err != nil {
		s.cfg.Log.Warn(msg, "err", err)
		return false
	}
	return true
}

// Logout ends the session. When it can't be ended in the database, it
// answers 503 and keeps the cookie, so the person knows to try again. A
// form with everywhere=1 (the account page's "Sign out everywhere") ends
// every session of the person instead: signOutEverywhere.
func (s *Sessions) Logout(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if r.PostFormValue("everywhere") == "1" {
			s.signOutEverywhere(w, r)
			return
		}
	}
	// A cookie that isn't a session ID Mergepace makes is ignored: it can't
	// be a session, and nothing about it is kept.
	if c, err := r.Cookie(s.sessionName()); err == nil && ValidID(c.Value) {
		if !s.endSaved(r.Context(), c.Value, "sign-out: couldn't end the session in the database") {
			http.Error(w, msgCantEnd, http.StatusServiceUnavailable)
			return
		}
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.ended.Add(c.Value, s.cfg.Now())
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: s.sessionName(), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}

// Where "Sign out everywhere" sends the browser: once done, the Sign in
// page saying what ended; with a sign-in too old, the account page
// saying to sign in again first (#2102).
const (
	SignedOutEverywherePath = "/signed-out?everywhere=1"
	SignInAgainPath         = "/account?again=1"
)

// identity is u's GitHub identity on this server: its issuer is the
// configured GitHub address (github.com, or a GitHub Enterprise server).
func (s *Sessions) identity(u User) Identity {
	return Identity{Provider: ProviderGitHub, Issuer: s.cfg.GitHubURL, Subject: strconv.FormatInt(u.ID, 10), Display: u.Login}
}

// FreshSignIn is how recent a sign-in must be, in this session, to sign
// out everywhere (docs/design/access, "Accounts and identities": account
// changes need a sign-in less than 10 minutes old).
const FreshSignIn = 10 * time.Minute

// Messages of "Sign out everywhere".
const (
	MsgEverywhereNeedsDB = "Signing out everywhere needs Mergepace's database, and this server has none. Sign out here, and ask whoever runs it to restart the server, which signs everyone out."
	// MsgEverywhereNeedsGitHub: a session signed in only with a company
	// can't sign out everywhere.
	MsgEverywhereNeedsGitHub = "Signing out everywhere needs a sign-in with GitHub. Sign in with GitHub, then sign out everywhere from your account page."
	msgCantEndEverywhere     = "Couldn't sign you out everywhere: Mergepace can't reach its database right now. Nothing was ended. Try again in a minute."
)

// CanSignOutEverywhere reports whether sessions are kept in a database,
// which "Sign out everywhere" needs: without one, a connector's sign-ins
// live in another part of this server's memory.
func (s *Sessions) CanSignOutEverywhere() bool { return s.db != nil }

// RecentSignIn reports whether the person signed in on r did so, in this
// session, less than FreshSignIn ago.
func (s *Sessions) RecentSignIn(r *http.Request) bool {
	sess := s.session(r)
	return sess != nil && s.cfg.Now().Sub(sess.created) < FreshSignIn
}

// signOutEverywhere ends every session of the person signed in on r, in
// the database (EndAccountSignIns: browsers' and agent apps', and agent
// app sign-ins in progress) and in this copy's memory; other copies stop
// taking a browser's session at its next check (within recheckAfter), and
// an agent app's at its next call. It needs a sign-in less than
// FreshSignIn old: otherwise the account page asks to sign in again.
func (s *Sessions) signOutEverywhere(w http.ResponseWriter, r *http.Request) {
	// Not confirmed first: it only ends sessions, and the database is
	// asked anyway, so while it can't answer the person is told to try
	// again rather than sent to sign in.
	sess := s.lookup(r, false)
	if sess == nil {
		http.Redirect(w, r, "/login?next=%2Faccount", http.StatusSeeOther)
		return
	}
	if !sess.gitHub() {
		// A company sign-in alone never signs out everywhere
		// (docs/design/access, "Company-only accounts").
		http.Error(w, MsgEverywhereNeedsGitHub, http.StatusForbidden)
		return
	}
	if s.db == nil {
		http.Error(w, MsgEverywhereNeedsDB, http.StatusServiceUnavailable)
		return
	}
	now := s.cfg.Now()
	if now.Sub(sess.created) >= FreshSignIn {
		// The account page then says why: sign in again first (#2102).
		http.Redirect(w, r, SignInAgainPath, http.StatusSeeOther)
		return
	}
	db := s.backend()
	if db == nil {
		s.cfg.Log.Warn("sign out everywhere: the database isn't connected")
		http.Error(w, msgCantEndEverywhere, http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	u := s.userOf(sess)
	var ended EndedSignIns
	var err error
	if ie, ok := db.(IdentityEnder); ok {
		ended, err = ie.EndIdentitySignIns(ctx, u.AccountID, s.identity(u), now)
	} else {
		ended, err = db.EndAccountSignIns(ctx, u.AccountID, u.ID, now)
	}
	cancel()
	if err != nil {
		s.cfg.Log.Warn("sign out everywhere: couldn't end the sessions in the database", "err", err)
		http.Error(w, msgCantEndEverywhere, http.StatusServiceUnavailable)
		return
	}
	s.mu.Lock()
	for id, x := range s.sessions {
		if sameAccount(x.user, sess.user) {
			delete(s.sessions, id)
			s.ended.Add(id, now)
		}
	}
	s.mu.Unlock()
	s.cfg.Log.Info("signed out everywhere", "browsers", ended.Web, "agent_apps", ended.Connector)
	// This browser's sign-in in progress, if any, goes too (others are
	// refused when they finish: SaveSignIn compares when they began).
	for _, name := range []string{s.sessionName(), s.stateName(), s.pendingName()} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1,
			HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(w, r, SignedOutEverywherePath, http.StatusSeeOther)
}

// SignIns lists where the person signed in on r is signed in (browsers,
// then agent apps, newest first), marking this browser's session. An
// error when the database can't be read, or there is none
// (CanSignOutEverywhere).
func (s *Sessions) SignIns(ctx context.Context, r *http.Request) ([]SignIn, error) {
	sess := s.anySession(r) // a company-only account's page lists them too

	if sess == nil {
		return nil, errors.New("auth: not signed in")
	}
	db := s.backend()
	if db == nil {
		return nil, errors.New("auth: the database isn't connected")
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	account, user := signInsOwner(s.userOf(sess))
	list, err := db.AccountSignIns(ctx, account, user, s.cfg.Now())
	if err != nil {
		return nil, err
	}
	this := ""
	if c, err := r.Cookie(s.sessionName()); err == nil {
		this = hashID(c.Value)
	}
	for i := range list {
		list[i].This = !list[i].Connector && list[i].ID == this
	}
	return list, nil
}

// noGitHubUser is the GitHub user ID a company-only account's sign-ins
// are looked up with (#5800): GitHub's IDs are positive, so it matches no
// sign-in, and only the account's own, by Mergepace's account ID, are
// listed or ended. Never 0, which a row with no GitHub user could hold.
const noGitHubUser int64 = -1

// signInsOwner is the account ID and GitHub user ID whose sign-ins u may
// list, sign out and disconnect: u's own, or for a session with no
// GitHub sign-in (a company-only account's), its account's alone.
func signInsOwner(u User) (account, user int64) {
	if u.ID <= 0 {
		return u.AccountID, noGitHubUser
	}
	return u.AccountID, u.ID
}

// SignOutBrowser's and DisconnectApp's refusals. Nothing was ended with
// any of them.
var (
	// ErrNoSuchSignIn: id isn't one of the account's browser sign-ins
	// now (for DisconnectApp, agent app sign-ins): it ended already, it
	// is someone else's, or it never was. The three are told apart
	// nowhere, so the answer says nothing about other people's sign-ins.
	ErrNoSuchSignIn = errors.New("auth: no such sign-in of this account")
	// ErrThisBrowser: id is the browser asking, which signs out with the
	// page's own Sign out (Logout).
	ErrThisBrowser = errors.New("auth: that is this browser's sign-in")
	// ErrNotSignedIn: r has no session.
	ErrNotSignedIn = errors.New("auth: not signed in")
	// ErrNoDatabase: sessions aren't kept in a database, or it isn't
	// connected now.
	ErrNoDatabase = errors.New("auth: the database isn't connected")
)

// SignOutBrowser ends one browser sign-in of the person signed in on r:
// id is its hash (SignIn.ID), as SignIns lists it. It ends only a
// browser's sign-in that SignIns lists for this account now, never
// another account's, an agent app's or the browser asking (ErrThisBrowser).
// It returns the sign-in it ended, so the page can name it. The session
// ends in the database and in this copy's memory; other copies stop
// taking it at their next check (within recheckAfter), as with Logout.
// A session signed in only through a company may end its account's
// other browsers too (#5800): only taking access away, it needs no
// GitHub sign-in, and its sign-ins are found by its account ID alone.
func (s *Sessions) SignOutBrowser(ctx context.Context, r *http.Request, id string) (SignIn, error) {
	sess := s.anySession(r)
	if sess == nil {
		return SignIn{}, ErrNotSignedIn
	}
	// A hash has the form of a session ID (64 lowercase hex characters):
	// anything else is no sign-in, and nothing is looked up for it.
	if !ValidID(id) {
		return SignIn{}, ErrNoSuchSignIn
	}
	db := s.backend()
	if db == nil {
		return SignIn{}, ErrNoDatabase
	}
	if c, err := r.Cookie(s.sessionName()); err == nil && hashID(c.Value) == id {
		return SignIn{}, ErrThisBrowser
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	now := s.cfg.Now()
	account, user := signInsOwner(s.userOf(sess))
	list, err := db.AccountSignIns(ctx, account, user, now)
	if err != nil {
		return SignIn{}, err
	}
	var found *SignIn
	for i := range list {
		if !list[i].Connector && list[i].ID == id {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return SignIn{}, ErrNoSuchSignIn
	}
	if err := db.DeleteSignIn(ctx, id); err != nil {
		return SignIn{}, err
	}
	// Recorded as ended before the lock is let go: a read of the database
	// that began before the delete and ends now would otherwise put the
	// session back here (#4407).
	s.mu.Lock()
	s.ended.addHash(id, now)
	for raw := range s.sessions {
		if hashID(raw) == id {
			delete(s.sessions, raw)
		}
	}
	s.mu.Unlock()
	s.cfg.Log.Info("signed out one browser")
	return *found, nil
}

// DisconnectApp ends one agent app's sign-in (a connector's) of the
// person signed in on r (#3554): id is its ID (SignIn.ID), as SignIns
// lists it. It ends only one of this account's live agent app sign-ins,
// never another account's or a browser's (ErrNoSuchSignIn, saying the
// same for each, so nothing about other people's sign-ins shows). It
// returns the sign-in it ended, so the page can name the app. The app's
// access and refresh tokens stop at once on every server copy: each
// reads the sign-in from the database on every call, as after Sign out
// everywhere. The browsers and the account's other apps stay signed in.
// A company-only account's session may disconnect its account's apps
// too, found by its account ID alone (#5800).
func (s *Sessions) DisconnectApp(ctx context.Context, r *http.Request, id string) (SignIn, error) {
	sess := s.anySession(r)
	if sess == nil {
		return SignIn{}, ErrNotSignedIn
	}
	// The ID has the form of a session ID's hash (64 lowercase hex
	// characters): anything else is no sign-in, and nothing is looked up.
	if !ValidID(id) {
		return SignIn{}, ErrNoSuchSignIn
	}
	db := s.backend()
	if db == nil {
		return SignIn{}, ErrNoDatabase
	}
	ender, ok := db.(AppDisconnector)
	if !ok {
		return SignIn{}, ErrNoDatabase
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	account, user := signInsOwner(s.userOf(sess))
	got, found, err := ender.EndConnectorSignIn(ctx, account, user, id, s.cfg.Now())
	if err != nil {
		return SignIn{}, err
	}
	if !found {
		return SignIn{}, ErrNoSuchSignIn
	}
	got.Connector = true
	s.cfg.Log.Info("disconnected one agent app")
	return got, nil
}

// addHash is Add for a session known only by its hash (hashID).
func (e *Ended) addHash(h string, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ttl, e.max = EndedFor, endedMax
	e.add(h, now)
}
