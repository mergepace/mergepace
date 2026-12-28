package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Login sends the browser to GitHub (the Sign in page's button, at
// /login/github). next is where to come back to.
func (s *Sessions) Login(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	if !SafeNext(next) {
		next = "/"
	}
	id := randomID()
	// The state is tied to this browser by a cookie, so a link someone else
	// started can't sign this browser in as them. It carries when the
	// sign-in began, signed, so "Sign out everywhere" ends it (#2102).
	val := s.stateValue(id, next, s.cfg.Now())
	http.SetCookie(w, &http.Cookie{Name: s.stateName(), Value: val, Path: "/", MaxAge: int(stateKept.Seconds()),
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	q := url.Values{"client_id": {s.cfg.ClientID}, "state": {id}, "redirect_uri": {s.cfg.PublicURL + callbackPath}}
	http.Redirect(w, r, s.cfg.GitHubURL+"/login/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// maxStateLen is the longest state cookie Login sets: an ID, a dot, the
// base64 of a next path SafeNext accepts, a dot, when the sign-in began
// (Unix microseconds, at most maxStartedLen digits), a dot and its
// signature (hex).
var maxStateLen = maxPlainStateLen + 1 + maxStartedLen + 1 + stateSigLen

// maxPlainStateLen is the longest state cookie made before sign-ins
// carried when they began: an ID, a dot and the next path's base64.
var maxPlainStateLen = idLen + 1 + base64.RawURLEncoding.EncodedLen(maxNext-1)

const (
	maxStartedLen = 16              // Unix microseconds, up to the year 2286
	stateSigLen   = 2 * sha256.Size // sign.Sign's hex, without sign.Prefix
)

// stateKind starts what a state cookie's signature covers, so it can't
// be taken for any other value signed with the same secret.
const stateKind = "mergepace sign-in state\x00"

// stateValue is the state cookie of a sign-in id begun at started,
// coming back to next, signed with the GitHub App's client secret (a
// secret every server copy has).
func (s *Sessions) stateValue(id, next string, started time.Time) string {
	v := id + "." + base64.RawURLEncoding.EncodeToString([]byte(next)) + "." + strconv.FormatInt(started.UnixMicro(), 10)
	return v + "." + strings.TrimPrefix(sign.Sign([]byte(s.cfg.ClientSecret), []byte(stateKind+v)), sign.Prefix)
}

// parseState splits a state cookie Login set into its ID, next path and
// when the sign-in began. A cookie of any other length or form, or with
// a signature that doesn't match, is refused before it is decoded. A
// cookie made before sign-ins carried when they began (an ID and a next
// path only) is taken as begun stateTTL before now, the earliest its
// cookie allows: "Sign out everywhere" ends it if it could have begun
// before (fail closed).
func (s *Sessions) parseState(v string, now time.Time) (id, next string, started time.Time, ok bool) {
	if len(v) > maxStateLen {
		return "", "", time.Time{}, false
	}
	parts := strings.Split(v, ".")
	switch len(parts) {
	case 2:
		if len(v) > maxPlainStateLen {
			return "", "", time.Time{}, false
		}
		started = now.Add(-stateTTL)
	case 4:
		signed := strings.Join(parts[:3], ".")
		if len(parts[2]) == 0 || len(parts[2]) > maxStartedLen || len(parts[3]) != stateSigLen ||
			!sign.Verify([]byte(s.cfg.ClientSecret), []byte(stateKind+signed), sign.Prefix+parts[3]) {
			return "", "", time.Time{}, false
		}
		us, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || us < 0 {
			return "", "", time.Time{}, false
		}
		started = time.UnixMicro(us)
	default:
		return "", "", time.Time{}, false
	}
	id, enc := parts[0], parts[1]
	if !ValidID(id) {
		return "", "", time.Time{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil || len(b) == 0 {
		return "", "", time.Time{}, false
	}
	return id, string(b), started, true
}

// Callback finishes signing in after GitHub sends the browser back. A
// return to a link this browser's session started (StartLink) proves the
// GitHub identity instead, and signs nobody in (linkCallback). After a
// sign-in, an account whose sign-in methods changed since its last
// sign-in goes to the account page first, which says so (landing). What
// goes wrong is said on the Sign in page (Problem), never in GitHub's
// words; it keeps the page asked for first only when this browser's own
// cookie says which.
func (s *Sessions) Callback(w http.ResponseWriter, r *http.Request) {
	if s.linkCallback(w, r) {
		return
	}
	id := r.URL.Query().Get("state")
	c, err := r.Cookie(s.stateName())
	// Single use: the cookie goes whatever happens next.
	http.SetCookie(w, &http.Cookie{Name: s.stateName(), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	var next string
	var started time.Time
	now := s.cfg.Now()
	if err == nil {
		if cid, n, at, ok := s.parseState(c.Value, now); ok && ValidID(id) && cid == id {
			next, started = n, at
		}
	}
	expired := next == "" || now.Sub(started) > stateTTL
	if next != "" && !SafeNext(next) {
		next = "/"
	}
	fail := func(code int, problem string) {
		if s.Problem == nil {
			http.Error(w, problem, code)
			return
		}
		s.Problem(w, r, code, next, problem)
	}
	if expired {
		fail(http.StatusBadRequest, "This sign-in has expired or was started in another browser. Sign in again.")
		return
	}
	if r.URL.Query().Get("error") != "" {
		fail(http.StatusForbidden, "The sign-in was cancelled on GitHub. Sign in again to go on.")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "GitHub didn't send a sign-in code. Sign in again.")
		return
	}
	tok, ttl, err := s.exchange(r.Context(), code)
	if err != nil {
		s.cfg.Log.Warn("sign-in: code exchange failed (check the client ID, secret and callback URL)", "err", err)
		fail(http.StatusBadGateway, "Couldn't finish signing in with GitHub. Try again.")
		return
	}
	user, err := s.fetchUser(r.Context(), tok)
	if err != nil {
		s.cfg.Log.Warn("sign-in: reading the account failed", "err", err)
		fail(http.StatusBadGateway, "Couldn't read your GitHub account. Try again.")
		return
	}
	if ttl <= 0 || ttl > sessionTTL {
		ttl = sessionTTL
	}
	sess := &session{user: user, token: tok}
	err = s.start(w, r, sess, SavedSession{Started: started, Identity: s.identity(user)}, "", ttl)
	switch {
	case errors.Is(err, ErrSignedOutSince):
		fail(http.StatusConflict, MsgSignedOutSince)
		return
	case err != nil:
		fail(http.StatusServiceUnavailable, MsgCantSignIn)
		return
	}
	http.Redirect(w, r, s.landing(r.Context(), sess, next), http.StatusSeeOther)
}

// clearCookie removes cookie name.
func (s *Sessions) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
}

// AccountSignIn is a sign-in through an organization's own provider that
// makes a session with no GitHub sign-in (SignInAccount).
type AccountSignIn struct {
	// Identity is the provider's identity: its provider config, the
	// verified tenant or issuer, and the stable subject. Never an email.
	Identity Identity
	// SignIn is the sign-in as the session keeps it: its provider config,
	// organization, tenant, time and groups.
	SignIn access.SignIn
	// Started is when the sign-in began (TakePending says): one begun
	// before the account signed out everywhere is refused.
	Started time.Time
	// HostToken is the person's token pair with the code host that signed
	// them in (hosttoken.Encode), kept sealed with the session; "" for none.
	// A session that can't keep it isn't made.
	HostToken string
}

// SignInAccount makes this browser's session from a sign-in through an
// organization's own provider ("Sign in with your company"): the account
// is found by a.Identity or made (never by an email), and the session
// keeps a.SignIn, with no GitHub sign-in. It ends after sessionTTL or
// idleTTL without a request, as a GitHub session; the provider's own
// token doesn't end it (docs/design/access, "Sessions"). It needs the
// database (sessions kept there): without it, or when it can't save, it
// fails, and so for a sign-in begun before the account signed out
// everywhere (ErrSignedOutSince). The error's text says what to do next.
// On success the cookie is set; the caller sends the browser on.
func (s *Sessions) SignInAccount(w http.ResponseWriter, r *http.Request, a AccountSignIn) error {
	_, err := s.signInAccount(w, r, a)
	return err
}

// SignInAccountTo is SignInAccount, then says where to send the browser:
// next, or the account page first when the account's sign-in methods
// changed since its last sign-in (landing).
func (s *Sessions) SignInAccountTo(w http.ResponseWriter, r *http.Request, a AccountSignIn, next string) (string, error) {
	sess, err := s.signInAccount(w, r, a)
	if err != nil {
		return "", err
	}
	return s.landing(r.Context(), sess, next), nil
}

func (s *Sessions) signInAccount(w http.ResponseWriter, r *http.Request, a AccountSignIn) (*session, error) {
	if a.Identity.Provider == "" || a.Identity.Provider == ProviderGitHub || a.Identity.Subject == "" || a.SignIn.Provider != a.Identity.Provider {
		return nil, errors.New(MsgCantSignIn)
	}
	saved := SavedSession{Started: a.Started, Identity: a.Identity, SignIns: []access.SignIn{a.SignIn}}
	sess := &session{}
	err := s.start(w, r, sess, saved, a.HostToken, sessionTTL)
	switch {
	case errors.Is(err, ErrSignedOutSince):
		return nil, errors.New(MsgSignedOutSince)
	case errors.Is(err, ErrLeftCompany):
		return nil, errors.New(MsgLeftCompany)
	case err != nil:
		return nil, errors.New(MsgCantSignIn)
	}
	return sess, nil
}

// makeRoom keeps at most maxUserSession sessions for u's account and
// maxSessions overall, dropping the oldest. Call with s.mu held.
func (s *Sessions) makeRoom(u User) {
	for {
		var mine int
		var oldestMine, oldest string
		for id, sess := range s.sessions {
			if sameAccount(sess.user, u) {
				mine++
				if oldestMine == "" || sess.created.Before(s.sessions[oldestMine].created) {
					oldestMine = id
				}
			}
			if oldest == "" || sess.created.Before(s.sessions[oldest].created) {
				oldest = id
			}
		}
		switch {
		case mine >= maxUserSession:
			delete(s.sessions, oldestMine)
		case len(s.sessions) >= maxSessions:
			delete(s.sessions, oldest)
		default:
			return
		}
	}
}
