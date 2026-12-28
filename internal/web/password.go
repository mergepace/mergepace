package web

import (
	"container/heap"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/planpick"
	"github.com/mergepace/mergepace/internal/store"
)

// The web password (MERGEPACE_UI_TOKEN) is typed on the sign-in page. A
// right password starts a session: a random ID (never the password) kept
// in the database (its hash) with one (SignIns), so every server copy knows
// it and a restart keeps it (#918), and in this copy's memory without one.
// It ends after pwSessionTTL, on sign-out, or when the password changes.
// Wrong tries are counted in the database too, so the limit holds over
// every copy. Scripts can still send the password with HTTP basic auth.

const (
	pwSessionTTL = 8 * time.Hour
	pwMaxSession = 1000 // sessions kept at once; the first to end goes first
	pwMaxTries   = 10   // wrong tries from one address within the last pwTryWindow…
	pwTryWindow  = time.Minute
	pwBlockFor   = time.Minute // …before it has to wait this long
)

// pwMaxAddrs is how many addresses are tracked for wrong tries (a variable
// so tests can lower it).
var pwMaxAddrs = 10000

// The wording comes from the Sign in mockup (docs/design/ui/mockups/SignIn.dc.html).
const (
	msgWrongPassword = "That password isn't right. Check for a space or capital letters, or ask whoever runs this server."
	msgTooManyTries  = "That password was wrong too many times. Wait a minute, then try again."
	msgSessionEnded  = "Your session has ended. Reload the page to sign in again."
	msgSignInScript  = "Sign in at /login, or send the password with HTTP basic auth."
	// When a session kept in the database can't be ended there now.
	msgCantSignOut = "Couldn't sign you out. Try again in a moment."
	msgCantSignIn  = auth.MsgCantSignIn
	// When a try can't be counted in the database now.
	msgCantCheck = "Couldn't check the password: Mergepace can't reach its database right now. Try again in a minute. If it keeps happening, tell whoever runs this server."
)

type pwSession struct {
	expires time.Time
	key     [32]byte // hash of the password it was made with
	// saved: it is in the database; checked: when it was last read there.
	saved   bool
	checked time.Time
}

// pwRecheck: a saved session kept in memory is read from the database
// again when older than this, so signing out on one copy ends it on the
// others within this time.
const pwRecheck = 30 * time.Second

// pwTries remembers one address's recent wrong tries: their times (at most
// pwMaxTries, oldest first), so the limit counts over a sliding minute
// rather than a fixed window someone could straddle.
type pwTries struct {
	times   []time.Time
	blocked time.Time // no tries until then
}

// recent drops the wrong tries older than pwTryWindow and returns how
// many are left.
func (t *pwTries) recent(now time.Time) int {
	i := 0
	for i < len(t.times) && now.Sub(t.times[i]) >= pwTryWindow {
		i++
	}
	t.times = append(t.times[:0], t.times[i:]...)
	return len(t.times)
}

// try counts one try at now (right: the password was right): pwWait while
// blocked, pwRight, or a wrong try counted, the pwMaxTries-th within
// pwTryWindow blocking for pwBlockFor. changed says t changed.
func (t *pwTries) try(now time.Time, right bool) (res pwResult, changed bool) {
	if now.Before(t.blocked) {
		return pwWait, false
	}
	if right {
		return pwRight, false
	}
	if t.recent(now) >= pwMaxTries {
		t.times = t.times[1:] // keep at most pwMaxTries
	}
	t.times = append(t.times, now)
	if len(t.times) >= pwMaxTries {
		// The wait outlasts the window, so these tries no longer count
		// once it is over.
		t.blocked = now.Add(pwBlockFor)
		return pwWait, true
	}
	return pwWrong, true
}

// last is the time of the latest wrong try (zero without one).
func (t *pwTries) last() time.Time {
	if len(t.times) == 0 {
		return time.Time{}
	}
	return t.times[len(t.times)-1]
}

// signinData fills the Sign in page.
type signinData struct {
	uiMsg
	GitHub    bool
	Password  bool
	SignedOut bool
	// Everywhere: the person just signed out everywhere (#2102), so the
	// banner says agent apps need connecting again.
	Everywhere bool
	// Problem is the alert above the password field (wrong password, or
	// too many tries).
	Problem string
	// GitHubProblem is the alert above Sign in with GitHub: why the last
	// sign-in or link didn't finish, and what to do next.
	GitHubProblem string
	// Next is a safe local path to go to after signing in ("" for /).
	Next string
	// Plan is the label of the plan picked on the website, when the
	// server's plan provider offers it (internal/planpick); "" for none.
	Plan string
	// Company offers "Sign in with your company" (companysignin.go);
	// CompanyOpen shows its form unfolded, with CompanyOrg (the name
	// typed) and CompanyProblem (what went wrong and what to do next).
	Company        bool
	CompanyOpen    bool
	CompanyOrg     string
	CompanyProblem string
	// SignedInCompany is the organization this browser is signed in with
	// through its company sign-in alone: such a session opens no
	// repository, so the page says so and offers GitHub.
	SignedInCompany string
	// Hosts are the other code hosts to sign in with (internal/hostsignin),
	// HostProblem what went wrong there and what to do next, and
	// SignedInHost the one this browser is signed in with alone: such a
	// session opens no repository yet, and ConnectGroup is its page to
	// connect a group ("" for none).
	ConnectGroup string
	Hosts        []hostsignin.MarkedButton
	HostProblem  string
	SignedInHost string
}

// PlanLine is what the page says about the plan picked on the website.
func (d signinData) PlanLine() string { return planpick.SignInLine(d.Plan) }

// setPickedPlan sets (maxAge > 0) or drops (maxAge < 0) the cookie keeping
// a plan picked on the website (internal/planpick).
func setPickedPlan(w http.ResponseWriter, secure bool, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: planpick.CookieName(secure), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}

// GitHubURL starts GitHub sign-in, keeping next.
func (d signinData) GitHubURL() string {
	if d.Next == "" {
		return "/login/github"
	}
	return "/login/github?next=" + url.QueryEscape(d.Next)
}

// pwIDBytes is how many random bytes pwID reads; an ID is twice as many
// lowercase hex characters, the form auth.ValidID accepts.
const pwIDBytes = 32

// pwID is a new session ID: 32 random bytes.
func pwID() string {
	b := make([]byte, pwIDBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func pwKey(p string) [32]byte { return sha256.Sum256([]byte(p)) }

// pwBound is what the database keeps of the password a session was made
// with: an HMAC of the password keyed by the session ID. The database only
// holds the ID's hash, so a copy of it can't be used to guess the password
// offline, and a changed password still ends every session.
func pwBound(id, p string) []byte {
	m := hmac.New(sha256.New, []byte(id))
	m.Write([]byte(p))
	return m.Sum(nil)
}

// rightPassword compares in constant time (hashes first, so the length
// doesn't leak either).
func (s *Server) rightPassword(p string) bool {
	if s.UIToken == "" {
		return false
	}
	a, b := pwKey(p), pwKey(s.UIToken)
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func (s *Server) pwCookieName(r *http.Request) string {
	if s.pwSecure(r) {
		return "__Host-mp_pw"
	}
	return "mp_pw"
}

// pwSecure reports whether the password cookie is marked Secure: when the
// public address is https (in any case), or r itself came over TLS.
func (s *Server) pwSecure(r *http.Request) bool {
	return r.TLS != nil || (len(s.PublicURL) >= len("https://") && strings.EqualFold(s.PublicURL[:len("https://")], "https://"))
}

// pwSignedIn reports whether r carries a live password session.
func (s *Server) pwSignedIn(r *http.Request) bool {
	c, err := r.Cookie(s.pwCookieName(r))
	if err != nil || !auth.ValidID(c.Value) {
		return false
	}
	now := s.Now()
	key := pwKey(s.UIToken)
	s.pwMu.Lock()
	sess, ok := s.pwSessions[c.Value]
	if ok && (now.After(sess.expires) || subtle.ConstantTimeCompare(sess.key[:], key[:]) != 1) {
		delete(s.pwSessions, c.Value) // expired, or the password changed
		s.pwMu.Unlock()
		return false
	}
	fresh := ok && (!sess.saved || now.Sub(sess.checked) < pwRecheck)
	s.pwMu.Unlock()
	if fresh {
		return true
	}
	// Without an answer from the database, a saved session known here goes
	// on working, but only for auth.OutageMax after it was last confirmed
	// there (fail closed): it may have been signed out on another copy.
	// One signed out or removed here (while the database was read, or
	// before) stays signed out.
	// The entry is read again as it is now (cur): it may have been
	// removed, ended or confirmed again while the database was read.
	unanswered := func() bool {
		if !ok {
			return false
		}
		s.pwMu.Lock()
		defer s.pwMu.Unlock()
		cur, still := s.pwSessions[c.Value]
		if !still || cur.key != sess.key || now.After(cur.expires) || now.Sub(cur.checked) >= auth.OutageMax {
			return false
		}
		return !s.pwEnded.Has(c.Value, s.Now())
	}
	db := s.signIns()
	if db == nil {
		return unanswered()
	}
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	pw, expires, found, err := db.PasswordSession(ctx, signInHash(c.Value), now)
	cancel()
	if err != nil {
		s.Log.Warn("password sign-in: couldn't read the session from the database", "err", err)
		return unanswered()
	}
	s.pwMu.Lock()
	defer s.pwMu.Unlock()
	if s.pwEnded.Has(c.Value, s.Now()) {
		return false // signed out here while the database was read
	}
	if !found || !hmac.Equal(pw, pwBound(c.Value, s.UIToken)) {
		// Signed out on another copy, ended, or made with another password.
		if cur, had := s.pwSessions[c.Value]; had && cur.saved {
			delete(s.pwSessions, c.Value)
		}
		return false
	}
	s.pwKeepLocked(c.Value, pwSession{expires: expires, key: key, saved: true, checked: now}, now)
	return true
}

// pwKeepLocked keeps sess in memory under id, dropping ended sessions and,
// past pwMaxSession, the ones that end first. Call with pwMu held.
func (s *Server) pwKeepLocked(id string, sess pwSession, now time.Time) {
	if s.pwSessions == nil {
		s.pwSessions = map[string]pwSession{}
	}
	cur, had := s.pwSessions[id]
	if !had {
		// Ended sessions, then the ones ending first past the cap: each
		// comes off the top of the expiry order.
		for len(s.pwSessions) > 0 {
			top, ok := s.pwOrder.liveTop(s.pwSessions)
			if !ok || (!now.After(top.expires) && len(s.pwSessions) < pwMaxSession) {
				break
			}
			heap.Pop(&s.pwOrder)
			delete(s.pwSessions, top.id)
		}
	}
	// Same clock reading as the database's: no monotonic part, microseconds.
	sess.expires = sess.expires.Round(0).Truncate(time.Microsecond)
	s.pwSessions[id] = sess
	if !had || !cur.expires.Equal(sess.expires) {
		heap.Push(&s.pwOrder, pwExpiry{expires: sess.expires, id: id})
	}
	s.pwOrder.compact(s.pwSessions)
}

// pwExpiry is one entry of pwExpiries.
type pwExpiry struct {
	expires time.Time
	id      string
}

// pwExpiries orders the kept password sessions by when they end, so
// keeping one drops the ended and the first-ending ones without scanning
// them all. Sessions deleted elsewhere, or kept again with another
// expiry, leave stale entries: they are skipped when they reach the top,
// and the list is rebuilt once they outnumber the live ones. Guarded by
// pwMu.
type pwExpiries []pwExpiry

func (h pwExpiries) Len() int           { return len(h) }
func (h pwExpiries) Less(i, j int) bool { return h[i].expires.Before(h[j].expires) }
func (h pwExpiries) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *pwExpiries) Push(x any)        { *h = append(*h, x.(pwExpiry)) }
func (h *pwExpiries) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}

// liveTop drops stale entries from the top and returns the first live
// one: a session still in live with the same expiry.
func (h *pwExpiries) liveTop(live map[string]pwSession) (pwExpiry, bool) {
	for h.Len() > 0 {
		top := (*h)[0]
		if sess, ok := live[top.id]; ok && sess.expires.Equal(top.expires) {
			return top, true
		}
		heap.Pop(h)
	}
	return pwExpiry{}, false
}

// compact rebuilds the order from live once stale entries outnumber the
// live ones, so it stays within twice the sessions kept.
func (h *pwExpiries) compact(live map[string]pwSession) {
	if h.Len() <= 2*len(live)+16 {
		return
	}
	*h = (*h)[:0]
	for id, sess := range live {
		*h = append(*h, pwExpiry{expires: sess.expires, id: id})
	}
	heap.Init(h)
}

// pwEndSaved ends password session id in the database, when sign-ins are
// kept there. It reports false, logging why, when they are but the database
// isn't connected or the delete failed: the session would go on working, so
// the caller mustn't report it ended.
func (s *Server) pwEndSaved(ctx context.Context, id, msg string) bool {
	if s.SignIns == nil || s.Launch.Sealer == nil {
		return true
	}
	db := s.SignIns()
	if db == nil {
		s.Log.Warn(msg, "err", "the database isn't connected")
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	if err := db.DeletePasswordSession(ctx, signInHash(id)); err != nil {
		s.Log.Warn(msg, "err", err)
		return false
	}
	return true
}

// pwStart makes a session and sets its cookie. It reports false, setting
// nothing, when the browser's earlier session can't be ended in the
// database.
func (s *Server) pwStart(w http.ResponseWriter, r *http.Request) bool {
	now := s.Now()
	id := pwID()
	sess := pwSession{expires: now.Add(pwSessionTTL), key: pwKey(s.UIToken)}
	old, oldErr := r.Cookie(s.pwCookieName(r))
	hadOld := oldErr == nil && auth.ValidID(old.Value) // any other value is ignored
	if hadOld && !s.pwEndSaved(r.Context(), old.Value, "password sign-in: couldn't end the earlier session in the database") {
		return false
	}
	if db := s.signIns(); db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		if err := db.SavePasswordSession(ctx, signInHash(id), pwBound(id, s.UIToken), sess.expires, pwMaxSession); err != nil {
			s.Log.Warn("password sign-in: couldn't save the session in the database; it works on this server copy only", "err", err)
		} else {
			sess.saved, sess.checked = true, now
		}
		cancel()
	}
	s.pwMu.Lock()
	if hadOld {
		delete(s.pwSessions, old.Value) // signing in again replaces this browser's session
		s.pwEnded.Add(old.Value, now)
	}
	s.pwKeepLocked(id, sess, now)
	s.pwMu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: s.pwCookieName(r), Value: id, Path: "/", MaxAge: int(pwSessionTTL.Seconds()),
		HttpOnly: true, Secure: s.pwSecure(r), SameSite: http.SameSiteLaxMode})
	return true
}

// pwEnd ends r's session, if any, and clears its cookie. It reports false,
// keeping both, when the session can't be ended in the database.
func (s *Server) pwEnd(w http.ResponseWriter, r *http.Request) bool {
	if c, err := r.Cookie(s.pwCookieName(r)); err == nil && auth.ValidID(c.Value) {
		if !s.pwEndSaved(r.Context(), c.Value, "password sign-out: couldn't end the session in the database") {
			return false
		}
		s.pwMu.Lock()
		delete(s.pwSessions, c.Value)
		s.pwEnded.Add(c.Value, s.Now())
		s.pwMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: s.pwCookieName(r), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.pwSecure(r), SameSite: http.SameSiteLaxMode})
	return true
}

// clientAddr is the address wrong tries from r are counted under. It is
// the connection's address, or with ClientIPHeader set, the address in that
// header (for X-Forwarded-For and other lists, the last entry: the one the
// proxy added). A missing header, or one whose last entry isn't an IP
// address, falls back to the connection's address, so made-up values can't
// each get a fresh count. IPv6 addresses count by their /64, so one machine
// can't step through its addresses to get past the limit.
func (s *Server) clientAddr(r *http.Request) string {
	addr := r.RemoteAddr
	if s.ClientIPHeader != "" {
		if v := lastEntry(r.Header.Values(s.ClientIPHeader)); isIP(v) {
			addr = v
		}
	}
	return addrKey(addr)
}

// isIP reports whether v is an IP address, with or without a port
// ("192.0.2.1", "192.0.2.1:80", "2001:db8::1", "[2001:db8::1]:80").
func isIP(v string) bool {
	if h, _, err := net.SplitHostPort(v); err == nil {
		v = h
	}
	_, err := netip.ParseAddr(strings.Trim(v, "[]"))
	return err == nil
}

// lastEntry is the last non-empty comma-separated entry across a header's
// lines.
func lastEntry(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		parts := strings.Split(lines[i], ",")
		for j := len(parts) - 1; j >= 0; j-- {
			if p := strings.TrimSpace(parts[j]); p != "" {
				return p
			}
		}
	}
	return ""
}

// addrKey turns "host", "host:port" or "[host]:port" into the counting key:
// an IPv4 address, an IPv6 /64, or the text itself when it isn't an
// address.
func addrKey(addr string) string {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return host
	}
	ip = ip.WithZone("").Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// pwResult is the outcome of one password try.
type pwResult int

const (
	pwRight pwResult = iota
	pwWrong
	pwWait // too many wrong tries: wait before trying again
	pwDown // the try couldn't be counted (the database didn't answer): try again later
)

// pwTry checks password from addr. The wait check, the comparison's
// outcome and the count of wrong tries happen in one step (in the database
// under a lock for addr with SignIns, so over every copy; otherwise under
// pwMu), so parallel wrong tries can't get past the limit. The 10th wrong
// try within any pwTryWindow (a sliding minute) already answers pwWait.
func (s *Server) pwTry(addr, password string) pwResult {
	right := s.rightPassword(password) // hashing outside the lock
	now := s.Now()
	if db := s.signIns(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), signInTimeout)
		var res pwResult
		err := db.UpdatePasswordTries(ctx, addr, pwMaxAddrs, func(st *store.PasswordTries) bool {
			t := pwTries{times: st.Times, blocked: st.Blocked}
			var changed bool
			res, changed = t.try(now, right)
			st.Times, st.Blocked = t.times, t.blocked
			return changed
		})
		cancel()
		switch {
		case err == nil:
			return res
		case errors.Is(err, store.ErrFull):
			// As many addresses are counted as may be: a wrong try from a
			// new one waits until room is made (fail closed).
			return pwWait
		}
		// Not counted: counting on this copy alone would let a flood
		// spread over the copies pass the limit, so nothing is checked
		// until the database answers (fail closed, as device code tries).
		s.Log.Warn("password sign-in: couldn't count the try in the database", "err", err)
		return pwDown
	}
	s.pwMu.Lock()
	defer s.pwMu.Unlock()
	t, ok := s.pwTries[addr]
	if !ok {
		if right {
			return pwRight
		}
		if s.pwTries == nil {
			s.pwTries = map[string]*pwTries{}
		}
		if len(s.pwTries) >= pwMaxAddrs {
			s.prunePwTries(now)
		}
		t = &pwTries{times: make([]time.Time, 0, pwMaxTries)}
		s.pwTries[addr] = t
	}
	res, _ := t.try(now, right)
	return res
}

// prunePwTries drops addresses with nothing left to remember. If the table
// is still full, it drops an address that isn't waiting (the one whose
// latest wrong try is oldest), so filling the table from many addresses
// can't free one that has to wait; only when every address is waiting does
// it drop the one whose wait ends first. Call with pwMu held.
func (s *Server) prunePwTries(now time.Time) {
	for addr, t := range s.pwTries {
		if !now.Before(t.blocked) && t.recent(now) == 0 {
			delete(s.pwTries, addr)
		}
	}
	for len(s.pwTries) >= pwMaxAddrs {
		var idle, waiting string // oldest latest try; earliest end of wait
		for addr, t := range s.pwTries {
			if now.Before(t.blocked) {
				if waiting == "" || t.blocked.Before(s.pwTries[waiting].blocked) {
					waiting = addr
				}
			} else if idle == "" || t.last().Before(s.pwTries[idle].last()) {
				idle = addr
			}
		}
		if idle != "" {
			delete(s.pwTries, idle)
		} else {
			delete(s.pwTries, waiting)
		}
	}
}

// passwordGate lets r through in password mode: a session, or the password
// sent with HTTP basic auth (for scripts). Otherwise it answers and returns
// false: browsers go to the sign-in page (a page they open comes back after
// signing in; a form they send goes to the page it was sent from), htmx and
// scripts get 401 (never the browser's own password box).
func (s *Server) passwordGate(w http.ResponseWriter, r *http.Request) bool {
	if s.pwSignedIn(r) {
		return true
	}
	if _, pass, ok := r.BasicAuth(); ok {
		switch s.pwTry(s.clientAddr(r), pass) {
		case pwRight:
			return true
		case pwWait:
			w.Header().Set("Retry-After", "60")
			http.Error(w, msgTooManyTries, http.StatusTooManyRequests)
		case pwDown:
			w.Header().Set("Retry-After", "60")
			http.Error(w, msgCantCheck, http.StatusServiceUnavailable)
		default:
			http.Error(w, msgWrongPassword, http.StatusUnauthorized)
		}
		return false
	}
	switch {
	case r.Header.Get("HX-Request") != "":
		http.Error(w, msgSessionEnded, http.StatusUnauthorized)
	case !strings.Contains(r.Header.Get("Accept"), "text/html"):
		http.Error(w, msgSignInScript, http.StatusUnauthorized)
	case r.Method == http.MethodGet:
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
	default:
		// A form sent after the session ended (Save on a page left open):
		// the Sign in page, then back to the page the form was on.
		to := "/login"
		if next := s.refererPath(r); next != "" {
			to += "?next=" + url.QueryEscape(next)
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
	return false
}

// refererPath is the local path of r's Referer when it is this site (the
// host the request was sent to) and the path is safe to go back to;
// otherwise "".
func (s *Server) refererPath(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return ""
	}
	next := u.EscapedPath()
	if u.RawQuery != "" {
		next += "?" + u.RawQuery
	}
	if !auth.SafeNext(next) {
		return ""
	}
	return next
}

// loginPage shows the Sign in page: the GitHub button with GitHub sign-in,
// the password form with the web password. With neither, there's nothing
// to sign in to.
func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	if !auth.SafeNext(next) {
		next = ""
	}
	d := signinData{Next: next}
	// A plan picked on the website (internal/planpick): named, kept, and
	// confirmed on Settings › Plan after signing in.
	if c, ok := planpick.Find(s.Plans.Provider, r.URL.Query().Get("plan")); ok {
		setPickedPlan(w, s.pwSecure(r), planpick.Value(c.Key, s.Now()), int(planpick.TTL.Seconds()))
		d.Plan = c.Label
		if d.Next == "" {
			d.Next = planpick.Next
		}
	}
	s.renderSignin(w, r, http.StatusOK, d)
}

// signedOutPage is the Sign in page with "You're signed out." on top, or,
// after "Sign out everywhere" (auth.SignedOutEverywherePath), that agent
// apps need connecting again (#2102).
func (s *Server) signedOutPage(w http.ResponseWriter, r *http.Request) {
	s.renderSignin(w, r, http.StatusOK, signinData{SignedOut: true, Everywhere: r.URL.Query().Get("everywhere") == "1"})
}

func (s *Server) renderSignin(w http.ResponseWriter, r *http.Request, code int, d signinData) {
	switch {
	case s.Auth != nil:
		d.GitHub = true
		d.Company = s.companyAvailable()
		d.SignedInCompany = s.companySignedIn(r)
		d.Hosts = s.MoreSignIns.Hosts.MarkedButtons(d.Next, s.MoreSignIns.Groups.Offered)
		if len(d.Hosts) > 0 {
			u := s.Auth.Account(r)
			d.SignedInHost = s.MoreSignIns.Hosts.SignedIn(u)
			_, d.ConnectGroup = s.MoreSignIns.Groups.Offers(u)
		}
	case s.UIToken != "":
		d.Password = true
	default:
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	renderPlain(s, w, "signin", code, d)
}

// renderPlain answers with a page that stands alone, outside the layout,
// never kept by the browser: page is its template's name too.
func renderPlain(s *Server, w http.ResponseWriter, page string, code int, d any) {
	renderPlainAs(s, w, page, page, code, d)
}

// renderPlainAs renders the template name of page's templates: the page
// itself, or one of its parts.
func renderPlainAs(s *Server, w http.ResponseWriter, page, name string, code int, d any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := s.pageTemplates(page).ExecuteTemplate(w, name, d); err != nil {
		s.Log.Error("render", "page", page, "part", name, "err", err)
	}
}

// passwordLogin checks the password typed on the Sign in page.
func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	if s.Auth != nil || s.UIToken == "" {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form is too large. Reload the page and try again.", http.StatusRequestEntityTooLarge)
		return
	}
	next := r.PostForm.Get("next")
	if !auth.SafeNext(next) {
		next = ""
	}
	switch s.pwTry(s.clientAddr(r), r.PostForm.Get("password")) {
	case pwWait:
		w.Header().Set("Retry-After", "60")
		s.renderSignin(w, r, http.StatusTooManyRequests, signinData{Problem: msgTooManyTries, Next: next})
		return
	case pwWrong:
		s.renderSignin(w, r, http.StatusUnauthorized, signinData{Problem: msgWrongPassword, Next: next})
		return
	case pwDown:
		w.Header().Set("Retry-After", "60")
		s.renderSignin(w, r, http.StatusServiceUnavailable, signinData{Problem: msgCantCheck, Next: next})
		return
	}
	if !s.pwStart(w, r) {
		s.renderSignin(w, r, http.StatusServiceUnavailable, signinData{Problem: msgCantSignIn, Next: next})
		return
	}
	if next == "" {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// logout signs out: of GitHub with GitHub sign-in, otherwise of the
// password session.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.forgetRepoList(r)
	if s.Auth != nil {
		s.Auth.Logout(w, r)
		return
	}
	if !s.pwEnd(w, r) {
		http.Error(w, msgCantSignOut, http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}
