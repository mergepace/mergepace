// Package oauth makes Mergepace an OAuth 2.1 authorization server for its
// own MCP endpoint, so Claude (and any MCP client) can connect as a remote
// connector: the person signs in with GitHub once, approves, and the client
// gets a short-lived token for Mergepace.
//
// Everything is signed instead of stored: registered clients, authorization
// codes, access tokens and refresh tokens are HMAC-sealed blobs under a key
// derived from MERGEPACE_TOKEN_KEY. Nothing is lost on restart. What must be
// remembered (codes already used, and the latest refresh token of each
// sign-in) is kept in the database with a database (UseDatabase), so every
// server copy shares it and a restart keeps it (#918); without one, in
// memory with fixed limits, and a restart ends every connector sign-in
// (people click Allow again), which the docs state.
//
// It follows what Claude's connector client requires: RFC 9728 protected
// resource metadata, RFC 8414 authorization server metadata, RFC 7591
// dynamic client registration, PKCE S256, public clients
// (token_endpoint_auth_method "none"), form-encoded token requests, and
// rotating refresh tokens.
package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/httpjson"
)

// Lifetimes.
const (
	CodeTTL    = 5 * time.Minute
	AccessTTL  = time.Hour
	RefreshTTL = 30 * 24 * time.Hour
	// GrantTTL caps a sign-in: refreshing never extends it past this
	// (docs/design/access, "Agents": 30 days without a new sign-in).
	GrantTTL = 30 * 24 * time.Hour
	// Grace lets a refresh token that was just replaced be used again for a
	// moment (two refreshes racing), getting the same new tokens.
	Grace = 10 * time.Second

	maxCodesPerUser  = 50 // codes used per person within CodeTTL
	maxGrantsPerUser = 20 // connected clients per person; the oldest is dropped
	maxGrants        = 50000
	maxCodes         = 100000

	// Limits that keep a sign-in link short enough to survive the GitHub
	// sign-in round trip (MaxLink).
	maxRedirectChars = 300
	maxNameChars     = 60
	maxStateChars    = 128
	MaxLink          = 2000
)

// Scope is the one scope Mergepace grants.
const Scope = "mergepace"

// User is who a token acts for.
type User struct {
	Login string `json:"l"`
	ID    int64  `json:"u"`
	// AccountID is the person's Mergepace account (0 when unknown, e.g.
	// without a database), so the sign-in is tied to it by its ID, not
	// looked up by their code host identity (#2102).
	AccountID int64 `json:"a,omitempty"`
	// Session is the hash of the browser session that allowed the app
	// (in a code only, never in a token): a code whose session was signed
	// out before the app collected it is refused (#2102).
	Session string `json:"s,omitempty"`
	// App is the name the signed-in app registered with (Verify fills it
	// from the access token, #1800), "" for a token made before it was
	// kept. Outside text, at most maxNameChars: for showing which agent did
	// the work only, never read by a rule, a limit or an approval. Never
	// sealed inside the user: each token keeps it beside them.
	App string `json:"-"`
}

// Errors of Backend.SpendCode.
var (
	ErrCodeUsed     = errors.New("this code was already used")
	ErrTooManyCodes = errors.New("too many sign-ins in a few minutes; wait a moment")
	// ErrSignedOut: the person signed out everywhere after approving this
	// sign-in, which ended it too.
	ErrSignedOut = errors.New("you signed out everywhere after allowing this app; connect it again")
	// ErrSessionEnded: the browser session that approved this sign-in
	// was signed out (or ended) before the app collected it.
	ErrSessionEnded = errors.New("your Mergepace sign-in in that browser ended after you allowed this app; connect it again")
)

// Grant is one connected client for one person, as the database keeps it.
type Grant struct {
	User    int64
	Gen     int // the latest refresh generation
	Created time.Time
	Expires time.Time
	Last    []byte    // the last answer, sealed; returned again within Grace
	LastAt  time.Time // when it was given
	Ended   bool      // an old refresh token came back
	// Approved is when the person allowed the app (SpendCode only): a
	// sign-in allowed before they last signed out everywhere is refused.
	// It decides only for a code without SignOut (made before marks).
	Approved time.Time
	// SignOut is the person's sign-out mark (SignOutMarker) read when they
	// allowed the app (SpendCode only). A grant whose mark changed since
	// is refused: they signed out everywhere after allowing it, whatever
	// the server copies' clocks say (#2096).
	SignOut string
	// App is the name the app registered with (SpendCode only; outside
	// text, at most maxNameChars letters), shown on the person's account page.
	App string
	// Account is the person's account when they allowed the app
	// (SpendCode only; 0 when unknown): the grant joins it, found by its
	// ID rather than by the code host identity (#2102).
	Account int64
	// Session is the hash of the browser session that allowed the app
	// (SpendCode only; "" when unknown): the code is refused with
	// ErrSessionEnded once that session ended (#2102).
	Session string
}

// Backend keeps used codes and grants in a database every server copy
// shares (#918). store.DB is the PostgreSQL one.
type Backend interface {
	// SpendCode records code id (live until expires) as used and adds
	// grant gid, made from it, in one go: both or neither. It keeps only
	// the grantsPerUser newest grants of g.User. The grant belongs to
	// g.Account (or, without one, g.User's account). ErrSessionEnded when
	// g.Session is set and that browser session ended. ErrSignedOut when the person's sign-out mark is no
	// longer g.SignOut (or, for a code without one, when they signed out
	// everywhere at or after g.Approved). ErrTooManyCodes when
	// g.User has codesPerUser used codes not yet expired. ErrCodeUsed when
	// the code was used before: then the grant made from its first use
	// ends (RFC 6749 4.1.2), and stays ended when SpendCode returns.
	SpendCode(ctx context.Context, id string, expires time.Time, gid string, g Grant, now time.Time, codesPerUser, grantsPerUser int) error
	// UpdateGrant hands fn grant id (unless it expired by now) under a
	// lock and saves it when fn returns true; false for an unknown grant.
	UpdateGrant(ctx context.Context, id string, now time.Time, fn func(g *Grant) bool) (bool, error)
	// Grant reads grant id (unless it expired by now) without locking
	// it; false for an unknown grant.
	Grant(ctx context.Context, id string, now time.Time) (Grant, bool, error)
}

// SignOutMarker is the part of a Backend that reads a person's sign-out
// mark (store.DB has it). Allow is refused with a Backend without it
// (fail closed).
type SignOutMarker interface {
	// SignOutMark returns an opaque, non-empty mark of user's last "Sign
	// out everywhere" as the database recorded it; it changes each time
	// they sign out everywhere.
	SignOutMark(ctx context.Context, user int64) (string, error)
}

// AccountSignOutMarker is a SignOutMarker that also reads the mark of an
// account by its ID (store.DB has it): Allow uses it when the person's
// account is known, so the account isn't looked up by the code host
// identity (#2102). It must give the same mark SpendCode compares for a
// grant with that Account.
type AccountSignOutMarker interface {
	AccountSignOutMark(ctx context.Context, account int64) (string, error)
}

// Sealer seals the answers kept in the database (secret.Sealer).
type Sealer interface {
	Seal(id, plain string) []byte
	Open(id string, sealed []byte) (string, error)
}

// dbTimeout bounds one database call made for a request.
const dbTimeout = 5 * time.Second

// UseDatabase keeps used codes and grants in the database db gives, with
// the last answers sealed by sealer. db returns nil while the database
// isn't connected: then sign-ins are refused (try again), never checked
// against this copy's memory alone. Call it before serving.
func (s *Server) UseDatabase(db func() Backend, sealer Sealer) {
	if db != nil && sealer != nil {
		s.db, s.sealer = db, sealer
	}
}

var errNoDB = errors.New("the database isn't reachable; try again in a moment")

// backend is the database, or errNoDB while it isn't connected; nil, nil
// without one (memory).
func (s *Server) backend() (Backend, error) {
	if s.db == nil {
		return nil, nil
	}
	if b := s.db(); b != nil {
		return b, nil
	}
	return nil, errNoDB
}

// Refusal is why a request that changes something is refused a session
// (Server.Check).
type Refusal int

const (
	// RefusalEnded: no session, or it ended: connecting again starts
	// with signing in.
	RefusalEnded Refusal = iota
	// RefusalSignInAgain: a session that reads pages but can't allow apps
	// (not saved where sessions are kept, #2112): signing in again fixes
	// it.
	RefusalSignInAgain
	// RefusalOutage: the session can't be checked now (the database
	// doesn't answer): signing in again would fail too; trying again in a
	// minute may work.
	RefusalOutage
)

// Server is the authorization server.
type Server struct {
	// Issuer is the public origin, e.g. https://mergepace.example. The MCP
	// resource is Issuer + "/mcp".
	Issuer string
	// Check returns the person signed in on r, or nil and why there is
	// no one, from the same check, so Allow's answer says what to do next
	// (#2140). For a request that changes something (the consent form's
	// POST) it must check the session where it is kept, not trust a copy
	// in memory, so a session ended elsewhere (by "Sign out everywhere"
	// too) can't allow an app. The Refusal is read only when the User is
	// nil, and only for Allow: the consent page itself sends anyone not
	// signed in to sign in. Required: Routes refuses to start without it
	// (auth.Sessions.ForConnector sets it).
	Check func(r *http.Request) (*User, Refusal)
	// LoginURL returns where to send someone to sign in, coming back to next.
	LoginURL func(next string) string
	// SignInURL returns where signing in starts straight away (not the Sign
	// in page), coming back to next: the "Sign in again" link, for someone
	// the Sign in page would show as signed in already. Nil: LoginURL.
	SignInURL func(next string) string
	Now       func() time.Time
	// SessionLive reports whether the browser session with this hash
	// (User.Session) is still signed in, for a server without a database:
	// a code allowed in a browser that has since signed out is then
	// refused with ErrSessionEnded, as the database's SpendCode does
	// (#2102). Nil while a code carries a session: refused (fail closed).
	// auth.Sessions.ForConnector sets it.
	SessionLive func(hash string) bool
	// Words returns what the consent page tells u, on r, that the app may
	// do, from the connector's real tools and the repositories saved for
	// u (#1799). The package names no tool itself: the server that has the
	// tools sets it when it is wired. It must answer from saved data only,
	// never waiting for the code host. Nil: a sentence that names no tool.
	Words func(r *http.Request, u User) ConsentWords

	key []byte
	// old is the key derived from MERGEPACE_TOKEN_KEY_OLD while a rotation
	// runs (NewWithOld; nil: none). It only opens values: everything is
	// sealed with key.
	old    []byte
	mu     sync.Mutex
	codes  map[string]spentCode // spent code IDs
	byUser map[int64]int        // spent codes per person
	grants map[string]*grant    // sign-in ID → its latest refresh generation
	// userGrants indexes grants by person, so the per-person limit looks at
	// that person's grants only. Change grants only through addGrant and
	// dropGrant, which keep both in step.
	userGrants map[int64]map[string]*grant
	lastGC     time.Time
	// db and sealer: see UseDatabase (nil: memory).
	db     func() Backend
	sealer Sealer
}

type spentCode struct {
	user  int64
	exp   time.Time
	grant string // the grant made from it
}

// grant is one connected client for one person: refresh tokens rotate
// through generations, and an old generation used again ends the grant.
type grant struct {
	user    int64
	gen     int
	created time.Time
	exp     time.Time
	// The last answer, returned again within Grace to a racing refresh.
	last   map[string]any
	lastAt time.Time
	// ended: an old refresh token came back; the grant is kept (until it
	// expires) so its later tokens are refused too.
	ended bool
}

// New returns a server signing with a key derived from root, the bytes
// agenttoken.ParseKey returns for MERGEPACE_TOKEN_KEY, through the same
// agenttoken.DeriveKey as access keys.
func New(issuer string, root []byte) *Server {
	return &Server{Issuer: strings.TrimRight(issuer, "/"), key: agenttoken.DeriveKey(root, keyPurpose), Now: time.Now,
		codes: map[string]spentCode{}, byUser: map[int64]int{}, grants: map[string]*grant{},
		userGrants: map[int64]map[string]*grant{}}
}

const keyPurpose = "mergepace oauth v1"

// NewWithOld is New for a server rotating MERGEPACE_TOKEN_KEY
// (docs/design/trust, "Rotating server secrets"): root is the current
// key's bytes and old the previous key's (MERGEPACE_TOKEN_KEY_OLD, from
// agenttoken.ParseKey too). Clients, codes and tokens made with old keep
// working, with every other check unchanged; everything new is made with
// root, so a refresh moves a sign-in onto it. An empty old, or one equal to
// root, is the same as New.
func NewWithOld(issuer string, root, old []byte) *Server {
	s := New(issuer, root)
	if len(old) > 0 {
		if o := agenttoken.DeriveKey(old, keyPurpose); !hmac.Equal(o, s.key) {
			s.old = o
		}
	}
	return s
}

// ConsentWords is what the consent page says the app may do (Server.Words).
type ConsentWords struct {
	// Allows is what the app may do, in plain words; "" keeps
	// allowsUnknown.
	Allows string
	// Repo is the repository the next step names (owner/name), "" when
	// none is known: the step then names none.
	Repo string
}

// allowsUnknown is the consent page's sentence without Words.
const allowsUnknown = "It acts as you in Mergepace, in every repository you can open there."

// consentWords is s.Words for u on r, with allowsUnknown when it gives no
// sentence.
func (s *Server) consentWords(r *http.Request, u User) ConsentWords {
	var w ConsentWords
	if s.Words != nil {
		w = s.Words(r, u)
	}
	if strings.TrimSpace(w.Allows) == "" {
		w.Allows = allowsUnknown
	}
	return w
}

// Resource is the MCP endpoint URL tokens are for.
func (s *Server) Resource() string { return s.Issuer + "/mcp" }

// ResourceMetadataURL is where the protected resource metadata lives.
func (s *Server) ResourceMetadataURL() string {
	return s.Issuer + "/.well-known/oauth-protected-resource"
}

// ErrNoSignInCheck is what Routes returns when Check or LoginURL isn't set
// (the server must call auth.Sessions.ForConnector before its routes). Its
// words are for whoever runs the server, who sees them at start-up: it is
// a mistake in how Mergepace was built, not in their settings.
var ErrNoSignInCheck = errors.New("this Mergepace server was built without the connector's sign-in check, so nobody could sign in to the connector. " +
	"It's a mistake in Mergepace, not in your settings: report it at https://github.com/mergepace/mergepace/issues with the version you run")

// Routes adds the OAuth endpoints to mux. It adds none and returns
// ErrNoSignInCheck when Check or LoginURL isn't set: the consent page
// can't work without them, so the server must refuse to start rather than
// fail on someone's first sign-in.
func (s *Server) Routes(mux *http.ServeMux) error {
	if s.Check == nil || s.LoginURL == nil {
		return ErrNoSignInCheck
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.resourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.serverMetadata)
	mux.HandleFunc("POST /oauth/register", s.register)
	mux.HandleFunc("GET /oauth/authorize", s.authorize)
	mux.HandleFunc("POST /oauth/authorize", s.approve)
	mux.HandleFunc("POST /oauth/token", s.token)
	return nil
}

func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.Resource(),
		"authorization_servers":    []string{s.Issuer},
		"scopes_supported":         []string{Scope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Mergepace",
	})
}

func (s *Server) serverMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         s.Issuer,
		"authorization_endpoint":                         s.Issuer + "/oauth/authorize",
		"token_endpoint":                                 s.Issuer + "/oauth/token",
		"registration_endpoint":                          s.Issuer + "/oauth/register",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"scopes_supported":                               []string{Scope},
		"authorization_response_iss_parameter_supported": true,
	})
}

// ---- Sealed values ----------------------------------------------------

type sealed struct {
	Kind    string   `json:"k"`           // "client", "code", "access", "refresh"
	ID      string   `json:"i"`           // random; spent codes/refresh tokens are remembered by it
	Exp     int64    `json:"e,omitempty"` // unix seconds; 0 = never (clients)
	User    *User    `json:"u,omitempty"`
	Client  string   `json:"c,omitempty"` // client ID the value was issued to
	Name    string   `json:"n,omitempty"` // client name
	URIs    []string `json:"r,omitempty"` // client redirect URIs, or the code's one
	PKCE    string   `json:"p,omitempty"` // code challenge (S256)
	Created int64    `json:"t,omitempty"`
	Grant   string   `json:"f,omitempty"` // access, refresh: which sign-in it belongs to
	Gen     int      `json:"g,omitempty"` // refresh: its generation
	Auth    int64    `json:"a,omitempty"` // when the person approved (caps the grant)
	SignOut string   `json:"o,omitempty"` // code: the person's sign-out mark when they approved
}

var errBad = errors.New("invalid or expired")

// ErrCantCheck is Verify's answer when the token's sign-in couldn't be
// checked (the database didn't answer). The token is refused, but it may
// be fine: the caller should say to try again, not to sign in again.
var ErrCantCheck = errors.New("couldn't check this sign-in; try again in a minute")

func (s *Server) seal(v sealed) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + mac(s.key, v.Kind, payload), nil
}

func (s *Server) open(kind, tok string) (sealed, error) {
	if len(tok) > 4096 {
		return sealed{}, errBad
	}
	payload, sig, ok := strings.Cut(tok, ".")
	if !ok || (!hmac.Equal([]byte(sig), []byte(mac(s.key, kind, payload))) &&
		(s.old == nil || !hmac.Equal([]byte(sig), []byte(mac(s.old, kind, payload))))) {
		return sealed{}, errBad
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return sealed{}, errBad
	}
	var v sealed
	if json.Unmarshal(b, &v) != nil || v.Kind != kind || (v.Exp != 0 && s.Now().Unix() >= v.Exp) {
		return sealed{}, errBad
	}
	return v, nil
}

// mac signs payload for one kind with key, so a value of one kind can
// never be accepted as another. Sealing always uses the current key; opening
// tries the old one too (NewWithOld).
func mac(key []byte, kind, payload string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(kind + "\x00" + payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// gc drops expired entries now and then. Call with s.mu held.
func (s *Server) gc(now time.Time) {
	if now.Sub(s.lastGC) < time.Minute && len(s.codes) < maxCodes {
		return
	}
	s.lastGC = now
	for id, c := range s.codes {
		if now.After(c.exp) {
			delete(s.codes, id)
			if s.byUser[c.user]--; s.byUser[c.user] <= 0 {
				delete(s.byUser, c.user)
			}
		}
	}
	for id, g := range s.grants {
		if now.After(g.exp) {
			s.dropGrant(id)
		}
	}
}

// spendCode marks a code used and starts the grant made from it (live
// until grantExp), in one go, returning the grant's ID. It refuses a code
// used before, and ends the grant made from its first use (RFC 6749
// 4.1.2); and a person using codes faster than maxCodesPerUser in CodeTTL
// (so one account can't fill the server's memory). A database that doesn't
// answer is errNoDB, and spends nothing. If the database commits but the
// call still returns an error (the answer is lost on the way back), the
// code counts as used: the client's retry gets invalid_grant, which ends
// that grant, and it signs in again. That is the safe side; a code is
// never spent twice.
func (s *Server) spendCode(ctx context.Context, id string, user int64, exp int64, now, approved, grantExp time.Time, app, signOut string) (string, error) {
	return s.spendCodeOf(ctx, id, User{ID: user}, exp, now, approved, grantExp, app, signOut)
}

// spendCodeOf is spendCode for u, whose account and browser session (when
// known) go with the grant (Grant.Account, Grant.Session).
func (s *Server) spendCodeOf(ctx context.Context, id string, u User, exp int64, now, approved, grantExp time.Time, app, signOut string) (string, error) {
	gid := randomID()
	user := u.ID
	g := Grant{User: user, Gen: 1, Created: now, Expires: grantExp, Approved: approved, App: app, SignOut: signOut,
		Account: u.AccountID, Session: u.Session}
	if db, err := s.backend(); err != nil {
		return "", err
	} else if db != nil {
		ctx, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		err := db.SpendCode(ctx, id, time.Unix(exp, 0), gid, g, now, maxCodesPerUser, maxGrantsPerUser)
		if err != nil && !errors.Is(err, ErrCodeUsed) && !errors.Is(err, ErrTooManyCodes) && !errors.Is(err, ErrSignedOut) && !errors.Is(err, ErrSessionEnded) {
			return "", errNoDB
		}
		if err != nil {
			return "", err
		}
		return gid, nil
	}
	// Asked before taking s.mu: SessionLive takes the sessions' own lock.
	live := u.Session == "" || (s.SessionLive != nil && s.SessionLive(u.Session))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc(now)
	if c, done := s.codes[id]; done {
		if g := s.grants[c.grant]; g != nil {
			g.ended, g.last = true, nil
		}
		return "", ErrCodeUsed
	}
	if !live {
		return "", ErrSessionEnded
	}
	if s.byUser[user] >= maxCodesPerUser || len(s.codes) >= maxCodes {
		return "", ErrTooManyCodes
	}
	s.codes[id] = spentCode{user: user, exp: time.Unix(exp, 0), grant: gid}
	s.byUser[user]++
	s.addGrant(gid, &grant{user: user, gen: 1, created: now, exp: grantExp})
	return gid, nil
}

// addGrant stores g, then keeps at most maxGrantsPerUser for its person
// (sorting only that person's grants) and maxGrants overall (one scan for
// the oldest when one grant goes over, no sort). Call with s.mu held.
func (s *Server) addGrant(id string, g *grant) {
	s.dropGrant(id) // replacing: keep the index in step
	s.grants[id] = g
	mine := s.userGrants[g.user]
	if mine == nil {
		mine = map[string]*grant{}
		s.userGrants[g.user] = mine
	}
	mine[id] = g
	if len(mine) > maxGrantsPerUser {
		ids := make([]string, 0, len(mine))
		for gid := range mine {
			ids = append(ids, gid)
		}
		sort.Slice(ids, func(i, j int) bool { return mine[ids[i]].created.Before(mine[ids[j]].created) })
		for _, gid := range ids[:len(ids)-maxGrantsPerUser] {
			s.dropGrant(gid)
		}
	}
	switch extra := len(s.grants) - maxGrants; {
	case extra == 1: // the usual case at the cap: one scan for the oldest
		oldest := ""
		var at time.Time
		for gid, x := range s.grants {
			if oldest == "" || x.created.Before(at) {
				oldest, at = gid, x.created
			}
		}
		s.dropGrant(oldest)
	case extra > 1: // only if the cap was passed some other way: sort once
		ids := make([]string, 0, len(s.grants))
		for gid := range s.grants {
			ids = append(ids, gid)
		}
		sort.Slice(ids, func(i, j int) bool { return s.grants[ids[i]].created.Before(s.grants[ids[j]].created) })
		for _, gid := range ids[:extra] {
			s.dropGrant(gid)
		}
	}
}

// dropGrant forgets a grant and its index entry. Call with s.mu held.
func (s *Server) dropGrant(id string) {
	g := s.grants[id]
	if g == nil {
		return
	}
	delete(s.grants, id)
	if mine := s.userGrants[g.user]; mine != nil {
		delete(mine, id)
		if len(mine) == 0 {
			delete(s.userGrants, g.user)
		}
	}
}

// ---- Registration (RFC 7591) -------------------------------------------

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "The body must be JSON.")
		return
	}
	total := 0
	for _, u := range req.RedirectURIs {
		total += len(u)
	}
	// Short enough that the sign-in link fits through the GitHub sign-in
	// round trip.
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 3 || total > maxRedirectChars {
		oauthErr(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("Send 1 to 3 redirect_uris, %d characters in all.", maxRedirectChars))
		return
	}
	for _, u := range req.RedirectURIs {
		if !allowedRedirect(u) {
			oauthErr(w, http.StatusBadRequest, "invalid_redirect_uri", "Redirect URIs must be https, or http on localhost or 127.0.0.1.")
			return
		}
	}
	if req.AuthMethod != "" && req.AuthMethod != "none" {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", `Only public clients (token_endpoint_auth_method "none") are supported.`)
		return
	}
	name := strings.TrimSpace(req.ClientName)
	if r := []rune(name); len(r) > maxNameChars {
		name = strings.TrimSpace(string(r[:maxNameChars]))
	}
	id, err := s.seal(sealed{Kind: "client", ID: randomID(), Name: name, URIs: req.RedirectURIs, Created: s.Now().Unix()})
	if err != nil {
		oauthErr(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  id,
		"client_id_issued_at":        s.Now().Unix(),
		"client_name":                name,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// allowedRedirect accepts https URLs and loopback http URLs, with no
// fragment and no credentials.
func allowedRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.User != nil || u.Host == "" || len(raw) > 500 {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return isLoopback(u.Hostname())
	}
	return false
}

// isLoopback isn't auth.ThisMachine: that one takes "localhost" in any
// case, which would let redirects refused today (http://LOCALHOST/...) in.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redirectMatches compares a requested redirect URI with a registered one.
// Loopback URIs match on any port (RFC 8252 7.3), as Claude Code needs.
func redirectMatches(registered, requested string) bool {
	if registered == requested {
		return true
	}
	a, err1 := url.Parse(registered)
	b, err2 := url.Parse(requested)
	if err1 != nil || err2 != nil || a.Scheme != "http" || b.Scheme != "http" {
		return false
	}
	return isLoopback(a.Hostname()) && a.Hostname() == b.Hostname() && a.Path == b.Path && a.RawQuery == b.RawQuery
}

// ---- Authorization -------------------------------------------------------

type authRequest struct {
	ClientID, RedirectURI, State, Challenge, Scope, Resource string
	client                                                   sealed
}

// parseAuth checks an authorization request. When it fails before the
// redirect URI is trusted, the error is shown on the page, never sent to
// the redirect URI.
func (s *Server) parseAuth(v url.Values) (authRequest, string) {
	a := authRequest{ClientID: v.Get("client_id"), RedirectURI: v.Get("redirect_uri"), State: v.Get("state"),
		Challenge: v.Get("code_challenge"), Scope: v.Get("scope"), Resource: v.Get("resource")}
	c, err := s.open("client", a.ClientID)
	if err != nil {
		return a, "This app isn't registered with Mergepace. Remove the connector and add it again."
	}
	a.client = c
	ok := false
	for _, u := range c.URIs {
		if redirectMatches(u, a.RedirectURI) {
			ok = true
		}
	}
	if !ok {
		return a, "This sign-in link doesn't match the app's registered address."
	}
	if v.Get("response_type") != "code" {
		return a, "unsupported_response_type"
	}
	if v.Get("code_challenge_method") != "S256" || len(a.Challenge) < 43 || len(a.Challenge) > 128 {
		return a, "invalid_request"
	}
	if a.Resource != "" && a.Resource != s.Resource() {
		return a, "invalid_target"
	}
	if len(a.State) > maxStateChars {
		return a, "invalid_request"
	}
	return a, ""
}

// fields are the request's known parameters, carried through the consent
// form. Nothing else from the URL is copied into the form.
func (a authRequest) fields() map[string]string {
	m := map[string]string{"client_id": a.ClientID, "redirect_uri": a.RedirectURI, "response_type": "code",
		"code_challenge": a.Challenge, "code_challenge_method": "S256"}
	for k, v := range map[string]string{"state": a.State, "scope": a.Scope, "resource": a.Resource} {
		if v != "" {
			m[k] = v
		}
	}
	return m
}

// pageErr reports whether a parseAuth error must be shown on the page
// rather than sent back to the client.
func pageErr(e string) bool { return strings.Contains(e, " ") }

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	a, e := s.parseAuth(r.URL.Query())
	if e != "" {
		s.fail(w, r, a, e)
		return
	}
	u, _ := s.Check(r)
	if u == nil {
		if len(r.URL.RequestURI()) > MaxLink {
			http.Error(w, "This sign-in link is too long to pass through GitHub sign-in. Sign in to Mergepace first, then connect again.", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, s.LoginURL(r.URL.RequestURI()), http.StatusFound)
		return
	}
	redirect, _ := url.Parse(a.RedirectURI)
	words := s.consentWords(r, *u)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = consentPage.Execute(w, map[string]any{
		"User": u.Login, "App": a.client.Name, "Host": redirect.Host, "Loopback": isLoopback(redirect.Hostname()),
		"Params": a.fields(), "Allows": words.Allows, "Repo": words.Repo,
	})
}

// approve handles the consent form.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form.", http.StatusBadRequest)
		return
	}
	if origin := r.Header.Get("Origin"); (origin != "" && origin != s.Issuer) || (origin == "" && r.Header.Get("Sec-Fetch-Site") == "cross-site") {
		http.Error(w, "This form was sent from another site.", http.StatusForbidden)
		return
	}
	a, e := s.parseAuth(r.PostForm)
	if e != "" {
		s.fail(w, r, a, e)
		return
	}
	// Deny needs no session: it gives the app nothing, so it is never
	// sent to sign in first.
	if d := r.PostForm["decision"]; len(d) != 1 || d[0] != "allow" {
		s.redirect(w, r, a, url.Values{"error": {"access_denied"}})
		return
	}
	// Taken before the session is checked: never later than the check
	// that let the person allow the app.
	approved := s.Now()
	u, why := s.Check(r)
	if u == nil {
		s.sessionRefused(w, r, a, why)
		return
	}
	// The person's sign-out mark goes into the code; SpendCode refuses it
	// once the mark changed, so "Sign out everywhere" on any copy after
	// this ends the sign-in, with no clocks compared (#2096). The session
	// is checked again after the mark is read: signing out everywhere
	// before the read deleted the session, after it changes the mark.
	mark, err := s.signOutMark(r.Context(), *u)
	if err != nil {
		cantCheck(w)
		return
	}
	if mark != "" {
		again, why := s.Check(r)
		if again == nil || again.ID != u.ID || again.AccountID != u.AccountID || again.Session != u.Session {
			if again != nil {
				// Someone else signed in on this browser meanwhile: the
				// page was for the first person.
				why = RefusalEnded
			}
			s.sessionRefused(w, r, a, why)
			return
		}
	}
	code, err := s.seal(sealed{Kind: "code", ID: randomID(), Exp: approved.Add(CodeTTL).Unix(), User: u,
		Client: a.ClientID, URIs: []string{a.RedirectURI}, PKCE: a.Challenge, Auth: approved.Unix(), SignOut: mark})
	if err != nil {
		http.Error(w, "Couldn't finish. Try again.", http.StatusInternalServerError)
		return
	}
	s.redirect(w, r, a, url.Values{"code": {code}})
}

// msgSessionEnded is the answer to Allow when the browser isn't signed in
// any more: the consent page, opened again, sends it to sign in.
const msgSessionEnded = "Your session has ended. Start connecting again."

// msgCantCheck is the answer to Allow when the sign-in can't be checked
// now: the database, where sessions are kept, doesn't answer.
const msgCantCheck = "Mergepace couldn't check your sign-in just now. Try again in a minute."

// cantCheck answers Allow with msgCantCheck, the same for every check
// the database can't answer (#2140).
func cantCheck(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	http.Error(w, msgCantCheck, http.StatusServiceUnavailable)
}

// sessionRefused answers Allow sent with a session that can't allow apps,
// by why it was refused (Check). A session that still reads pages but
// isn't confirmed (not saved to the database, #2112) would show the same
// consent page and be refused again: the person is sent to sign in again
// instead, coming back to this consent page (#2123). When the database
// doesn't answer, signing in again would fail too: the person is told to
// try again in a minute. Otherwise the session has ended.
func (s *Server) sessionRefused(w http.ResponseWriter, r *http.Request, a authRequest, why Refusal) {
	signIn := s.SignInURL
	if signIn == nil {
		signIn = s.LoginURL
	}
	switch {
	case why == RefusalOutage:
		cantCheck(w)
		return
	case why != RefusalSignInAgain || signIn == nil:
		http.Error(w, msgSessionEnded, http.StatusUnauthorized)
		return
	}
	next := "/oauth/authorize?" + a.query().Encode()
	if len(next) > MaxLink {
		http.Error(w, "Sign in to Mergepace again, then connect again.", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_ = signInAgainPage.Execute(w, signIn(next))
}

// query is the request's known parameters (fields) as a query.
func (a authRequest) query() url.Values {
	q := url.Values{}
	for k, v := range a.fields() {
		q.Set(k, v)
	}
	return q
}

// signInAgainPage is sessionRefused's page: one link, to sign in again.
var signInAgainPage = template.Must(template.New("again").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in again</title><link rel="stylesheet" href="/static/palette.css"><link rel="stylesheet" href="/static/tokens.css"><link rel="stylesheet" href="/static/app.css"></head>
<body><main>
<section class="card">
<h1>Sign in again</h1>
<p>Mergepace couldn't confirm your sign-in, so the app wasn't allowed yet.</p>
<p><a href="{{.}}">Sign in again</a>: you come back here to allow it.</p>
</section>
</main></body></html>`))

// signOutMark reads user's sign-out mark from the database: "" without
// one (memory, where "Sign out everywhere" isn't offered). An error when
// the database doesn't answer, has no marks, or gives an empty one (fail
// closed).
func (s *Server) signOutMark(ctx context.Context, u User) (string, error) {
	db, err := s.backend()
	if err != nil || db == nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var mark string
	if am, ok := db.(AccountSignOutMarker); ok && u.AccountID != 0 {
		// By the account's ID, as SpendCode reads it for a grant with
		// Account set (#2102).
		mark, err = am.AccountSignOutMark(ctx, u.AccountID)
	} else if m, ok := db.(SignOutMarker); ok {
		mark, err = m.SignOutMark(ctx, u.ID)
	} else {
		return "", errors.New("oauth: the database has no sign-out marks")
	}
	if err == nil && mark == "" {
		err = errors.New("oauth: an empty sign-out mark")
	}
	return mark, err
}

// fail shows an authorization error on the page. Mergepace never sends a
// browser on to a client's address unless the person acted on the consent
// page, so it can't be used as an open redirect.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, a authRequest, e string) {
	msg := e
	if !pageErr(e) {
		msg = "The app sent an invalid sign-in request (" + e + "). Remove the connector and add it again."
	}
	http.Error(w, msg, http.StatusBadRequest)
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, a authRequest, q url.Values) {
	if a.State != "" {
		q.Set("state", a.State)
	}
	q.Set("iss", s.Issuer) // RFC 9207
	u, _ := url.Parse(a.RedirectURI)
	extra := u.Query()
	for k, v := range q {
		extra[k] = v
	}
	u.RawQuery = extra.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

var consentPage = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Connect to Mergepace</title><link rel="stylesheet" href="/static/palette.css"><link rel="stylesheet" href="/static/tokens.css"><link rel="stylesheet" href="/static/app.css"></head>
<body><main>
<section class="card">
<h1>Connect {{if .App}}{{.App}}{{else}}an app{{end}} to Mergepace?</h1>
<p>Signed in as <strong>{{.User}}</strong>.</p>
<p>{{.Allows}}</p>
<p>It will send you back to <strong>{{.Host}}</strong>.{{if .Loopback}} That is a program on your own computer; allow it only if you just started connecting from there.{{end}}</p>
<form method="post" action="/oauth/authorize">
{{range $k, $v := .Params}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<button type="submit" name="decision" value="allow">Allow</button>
<button type="submit" name="decision" value="deny">Cancel</button>
</form>
{{if .Loopback}}{{$app := "the app"}}{{if .App}}{{$app = .App}}{{end}}<p>Next, {{$app}} shows a plain page that says you can close it. Close it, go back to {{$app}} and say: Get your next task from Mergepace{{if .Repo}} in {{.Repo}}{{end}}.</p>{{end}}
</section>
</main></body></html>`))

// ---- Token endpoint -------------------------------------------------------

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_request", "Send a form-encoded body.")
		return
	}
	f := r.PostForm
	clientID := f.Get("client_id")
	client, err := s.open("client", clientID)
	if err != nil {
		oauthErr(w, http.StatusUnauthorized, "invalid_client", "")
		return
	}
	if res := f.Get("resource"); res != "" && res != s.Resource() {
		oauthErr(w, http.StatusBadRequest, "invalid_target", "")
		return
	}
	now := s.Now()
	switch f.Get("grant_type") {
	case "authorization_code":
		c, err := s.open("code", f.Get("code"))
		if err != nil || c.User == nil || c.Client != clientID || len(c.URIs) != 1 || c.URIs[0] != f.Get("redirect_uri") || !pkceOK(c.PKCE, f.Get("code_verifier")) {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "")
			return
		}
		auth := time.Unix(c.Auth, 0)
		if c.Auth == 0 {
			auth = now
		}
		gid, err := s.spendCodeOf(r.Context(), c.ID, *c.User, c.Exp, now, auth, auth.Add(GrantTTL), client.Name, c.SignOut)
		if errors.Is(err, errNoDB) {
			// Not refused: the code is still good once the database answers.
			oauthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", err.Error())
			return
		} else if err != nil {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", err.Error())
			return
		}
		out, err := s.issueFor(c.User, clientID, client.Name, gid, 1, auth, now)
		if err != nil {
			oauthErr(w, http.StatusInternalServerError, "server_error", "")
			return
		}
		s.mu.Lock()
		if g := s.grants[gid]; g != nil {
			g.last, g.lastAt = out, now
		}
		s.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	case "refresh_token":
		c, err := s.open("refresh", f.Get("refresh_token"))
		if err != nil || c.User == nil || c.Client != clientID || c.Grant == "" {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "")
			return
		}
		var out map[string]any
		ok := false
		if db, err := s.backend(); err != nil {
			oauthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", err.Error())
			return
		} else if db != nil {
			// A database that doesn't answer isn't a refusal: the client
			// keeps its tokens and tries again.
			if out, ok, err = s.rotateSaved(r.Context(), db, c, clientID, now); err != nil {
				oauthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", errNoDB.Error())
				return
			}
		} else {
			out, ok = s.rotate(r.Context(), c, clientID, now)
		}
		if !ok {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	default:
		oauthErr(w, http.StatusBadRequest, "unsupported_grant_type", "")
	}
}

// rotate answers a refresh: the current generation gets new tokens; the one
// just replaced gets the same new tokens again within Grace; anything older
// means the token was copied, and the whole grant ends.
func (s *Server) rotate(ctx context.Context, c sealed, clientID string, now time.Time) (map[string]any, bool) {
	if db, err := s.backend(); err != nil {
		return nil, false
	} else if db != nil {
		out, ok, _ := s.rotateSaved(ctx, db, c, clientID, now)
		return out, ok
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.grants[c.Grant]
	switch {
	case g == nil:
		// Unknown to this run: dropped (over the limits), expired, or
		// forgotten in a restart. Without a database a restart ends every
		// sign-in: a grant can't be taken back at whatever generation a
		// token claims, since that may be one already replaced or ended.
		return nil, false
	case g.ended || g.user != c.User.ID:
		return nil, false
	case c.Gen == g.gen:
		out, err := s.issueFor(c.User, clientID, c.Name, c.Grant, g.gen+1, time.Unix(c.Auth, 0), now)
		if err != nil {
			return nil, false
		}
		g.gen++
		g.last, g.lastAt = out, now
		return out, true
	case c.Gen == g.gen-1 && g.last != nil && now.Sub(g.lastAt) < Grace:
		return g.last, true
	default:
		g.ended, g.last = true, nil // an old token came back: end this sign-in
		return nil, false
	}
}

// rotateSaved is rotate with the grants in the database. A grant the
// database doesn't know was dropped or has ended: refused. err is the
// database's error (no answer either way).
func (s *Server) rotateSaved(ctx context.Context, db Backend, c sealed, clientID string, now time.Time) (map[string]any, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	sealID := "oauth-grant:" + c.Grant
	var out map[string]any
	found, err := db.UpdateGrant(ctx, c.Grant, now, func(g *Grant) bool {
		switch {
		case g.Ended || g.User != c.User.ID:
			return false
		case c.Gen == g.Gen:
			o, err := s.issueFor(c.User, clientID, c.Name, c.Grant, g.Gen+1, time.Unix(c.Auth, 0), now)
			if err != nil {
				return false
			}
			b, err := json.Marshal(o)
			if err != nil {
				return false
			}
			out = o
			g.Gen++
			g.Last, g.LastAt = s.sealer.Seal(sealID, string(b)), now
			return true
		case c.Gen == g.Gen-1 && g.Last != nil && now.Sub(g.LastAt) < Grace:
			plain, err := s.sealer.Open(sealID, g.Last)
			if err == nil && json.Unmarshal([]byte(plain), &out) != nil {
				out = nil
			}
			return false
		default:
			g.Ended, g.Last, g.LastAt = true, nil, time.Time{} // an old token came back: end this sign-in
			return true
		}
	})
	if err != nil {
		return nil, false, err
	}
	if !found || out == nil {
		return nil, false, nil
	}
	return out, true, nil
}

// issue makes an access and refresh token pair. The refresh token never
// outlives the grant (GrantTTL after the person approved).
func (s *Server) issue(u *User, clientID, gid string, gen int, auth, now time.Time) (map[string]any, error) {
	return s.issueFor(u, clientID, "", gid, gen, auth, now)
}

// issueFor is issue for the app that registered as app: both tokens keep
// its name (#1800), so a refresh keeps it too and Verify gives it back
// (User.App).
func (s *Server) issueFor(u *User, clientID, app, gid string, gen int, auth, now time.Time) (map[string]any, error) {
	// The browser session is the code's only: tokens never carry it.
	tu := *u
	tu.Session = ""
	u = &tu
	end := auth.Add(GrantTTL)
	if !now.Before(end) {
		return nil, errBad
	}
	rexp := now.Add(RefreshTTL)
	if rexp.After(end) {
		rexp = end
	}
	aexp := now.Add(AccessTTL)
	if aexp.After(rexp) {
		aexp = rexp
	}
	access, err := s.seal(sealed{Kind: "access", ID: randomID(), Exp: aexp.Unix(), User: u, Client: clientID, Name: app,
		Grant: gid, Created: now.Unix()})
	if err != nil {
		return nil, err
	}
	refresh, err := s.seal(sealed{Kind: "refresh", ID: randomID(), Exp: rexp.Unix(), User: u, Client: clientID, Name: app,
		Grant: gid, Gen: gen, Auth: auth.Unix(), Created: now.Unix()})
	if err != nil {
		return nil, err
	}
	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(aexp.Sub(now).Seconds()),
		"refresh_token": refresh, "scope": Scope}, nil
}

func pkceOK(challenge, verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge))
}

// Verify checks a bearer access token and returns its user. The token's
// sign-in (grant) must still be on, read on every call (with a database,
// from its row, so a sign-in ended on any server copy, by "Sign out
// everywhere" too, stops at once): one ended (an old refresh token or a
// used code came back, or signed out), dropped (over the limits) or
// unknown (also one from before a restart, without a database) is
// refused, and so is a token without a grant. When the database doesn't
// answer, the token is refused with ErrCantCheck (fail closed). The user
// comes back with the name its app registered with (User.App, #1800).
func (s *Server) Verify(tok string) (*User, error) {
	v, err := s.open("access", tok)
	if err != nil || v.User == nil || v.Grant == "" {
		return nil, errBad
	}
	on, err := s.grantOn(v)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, errBad
	}
	u := *v.User
	u.App = v.Name
	return &u, nil
}

// grantOn reports whether access token v's grant is still on, or
// ErrCantCheck when the database doesn't answer.
func (s *Server) grantOn(v sealed) (bool, error) {
	now := s.Now()
	db, err := s.backend()
	if err != nil {
		return false, ErrCantCheck
	}
	if db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		g := s.grants[v.Grant]
		if g == nil {
			return false, nil // unknown to this run: as in rotate
		}
		return !g.ended && g.user == v.User.ID && now.Before(g.exp), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	g, found, err := db.Grant(ctx, v.Grant, now)
	if err != nil {
		return false, ErrCantCheck
	}
	return found && !g.Ended && g.User == v.User.ID, nil
}

// Challenge answers an unauthenticated MCP request: 401 with a pointer to
// the protected resource metadata, which is how a client finds where to
// sign in.
// bad is true when a token was sent but isn't valid.
func (s *Server) Challenge(w http.ResponseWriter, msg string, bad bool) {
	hdr := fmt.Sprintf(`Bearer resource_metadata=%q, scope=%q`, s.ResourceMetadataURL(), Scope)
	if bad {
		hdr += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", hdr)
	oauthErr(w, http.StatusUnauthorized, "invalid_token", msg)
}

func oauthErr(w http.ResponseWriter, code int, e, desc string) {
	body := map[string]string{"error": e}
	if desc != "" {
		body["error_description"] = desc
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, code int, v any) { httpjson.Write(w, code, v) }
