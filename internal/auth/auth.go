// Package auth signs people in with GitHub (the GitHub App's OAuth flow)
// and answers "can this person open this repository?".
//
// With a database (UseDatabase), sessions live there, so every server copy
// knows them and a restart signs nobody out (#918); memory keeps a copy of
// each, read again when older than recheckAfter. Without one, they live in
// memory and a restart signs everyone out. The browser holds only a random
// session ID (the database only its hash); the person's GitHub token never
// leaves the server, is sealed in the database and is never logged.
//
// With a database, each sign-in finds the person's Mergepace account by
// their GitHub identity (the user ID, never the login), or makes it, and
// records the sign-in with the session (#978; docs/design/access). A
// session ends 12 hours after signing in (sooner when the GitHub token
// does) or 2 hours after its last request. "Sign out everywhere" (Logout
// with everywhere=1) ends every session of the account, agent app
// sign-ins included.
//
// A session may also be signed in only through an organization's own
// sign-in ("Sign in with your company", SignInAccount): it belongs to an
// account and has no GitHub user or token. Current and Check never
// return such a session, so nothing that reads GitHub or a code host role
// sees it; Account does, with its sign-ins (User.Session) for the access
// check. A sign-in in progress elsewhere keeps its state in a signed
// cookie bound to this browser's session (SetPending, TakePending).
//
// A GitHub App's user token reaches only repositories that both the person
// can open and the app is installed on, so "can see" is checked by reading
// the repository with that token.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/listcache"
)

// Config holds the GitHub App's OAuth settings.
type Config struct {
	ClientID     string
	ClientSecret string
	// PublicURL is where people reach Mergepace, e.g. https://mergepace.example.
	PublicURL string
	// GitHubURL and APIURL default to github.com.
	GitHubURL string
	APIURL    string
	HTTP      *http.Client
	Now       func() time.Time
	// Log, when set, records why a sign-in failed (never codes or tokens).
	Log *slog.Logger
}

// FromEnv reads MERGEPACE_APP_CLIENT_ID, MERGEPACE_APP_CLIENT_SECRET and
// MERGEPACE_PUBLIC_URL. It returns nil, nil when sign-in isn't configured.
func FromEnv() (*Sessions, error) {
	id := os.Getenv("MERGEPACE_APP_CLIENT_ID")
	if id == "" {
		return nil, nil
	}
	c := Config{
		ClientID:     id,
		ClientSecret: os.Getenv("MERGEPACE_APP_CLIENT_SECRET"),
		PublicURL:    os.Getenv("MERGEPACE_PUBLIC_URL"),
		GitHubURL:    os.Getenv("MERGEPACE_GITHUB_URL"),
		APIURL:       os.Getenv("GITHUB_API_URL"),
	}
	return New(c)
}

// ThisMachine reports whether host (a name or IP, without port) is this
// machine: localhost or a loopback IP. It is the one rule for where plain
// http is allowed.
func ThisMachine(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// New checks c and returns an empty session store.
func New(c Config) (*Sessions, error) {
	if c.ClientID == "" || c.ClientSecret == "" {
		return nil, errors.New("GitHub sign-in needs MERGEPACE_APP_CLIENT_ID and MERGEPACE_APP_CLIENT_SECRET")
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("GitHub sign-in needs MERGEPACE_PUBLIC_URL, e.g. https://mergepace.example")
	}
	// Without https the state cookie can't carry the __Host- prefix, so a
	// sibling host could plant one and sign a person in to another account.
	// http is only safe on this machine.
	if u.Scheme == "http" && !ThisMachine(u.Hostname()) {
		return nil, errors.New("MERGEPACE_PUBLIC_URL must start with https:// for GitHub sign-in (http:// only works for localhost); put Mergepace behind https and set the address people open")
	}
	// Match what browsers send as Origin: lower-case host, no default port.
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && strings.HasSuffix(host, ":443")) || (u.Scheme == "http" && strings.HasSuffix(host, ":80")) {
		host = host[:strings.LastIndex(host, ":")]
	}
	c.PublicURL = u.Scheme + "://" + host
	if c.GitHubURL == "" {
		c.GitHubURL = "https://github.com"
	}
	if c.APIURL == "" {
		c.APIURL = "https://api.github.com"
	}
	c.GitHubURL, c.APIURL = strings.TrimRight(c.GitHubURL, "/"), strings.TrimRight(c.APIURL, "/")
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 20 * time.Second}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Sessions{cfg: c, sessions: map[string]*session{}, randN: mathrand.Int64N,
		notFound: recentSet{ttl: notFoundTTL, max: maxNotFound}}, nil
}

// User is a signed-in person.
type User struct {
	Login string // "" for a session with no GitHub sign-in
	ID    int64  // the GitHub user ID; 0 for a session with no GitHub sign-in
	// AccountID is the person's Mergepace account (docs/design/access);
	// 0 without a database, or for a session saved before accounts.
	AccountID int64
	// Session is the session's sign-ins as the access check reads them:
	// those through an organization's own sign-in, and whether it signed
	// in with GitHub (CodeHost). Set by Current, Check and Account; a copy,
	// so changing it changes nothing kept.
	Session *access.Session
}

// Who is u as the access check names a person on their own web sign-in:
// their GitHub ID and login (for code host roles), their account (for
// grants) and the session's sign-ins.
func (u *User) Who() access.Who {
	return access.Who{Login: u.Login, AccountID: u.ID, Account: u.AccountID, Via: access.ViaWeb, Session: u.Session}
}

type session struct {
	user  User
	token string
	// signIns: the session's sign-ins through an organization's own
	// sign-in (as the database last said; SavedSession.SignIns).
	signIns []access.SignIn
	// idleUntil: the session ends then unless a request comes first.
	idleUntil time.Time
	// saved: the session is in the database; checked: when it was last
	// read there (sessions only in memory are never read again).
	saved    bool
	checked  time.Time
	repoList *listcache.Cache // repositories the person can open with the app installed
	created  time.Time
	expires  time.Time
	// access: "owner/name" (lower case) → answer, at most maxAccess,
	// grouped by owner so one organization's repositories push out only
	// their own oldest answers (#5591). nil until first used (accessCache).
	access *listcache.LRU[string, seen]
	// sso: repositories GitHub last refused for want of the organization's
	// single sign-on ("owner/name" lower case → its authorize link), kept
	// the same way (ssoCache). Kept only to explain the refusal; never an
	// access answer.
	sso *listcache.LRU[string, ssoSeen]
	// leftOut: organizations the last repository list left out for want
	// of single sign-on.
	leftOut []LeftOut
	// listed: the last repository list read from GitHub (lower case), kept
	// only when it was read in full and holds at most maxAccess; listedOK
	// says it was. ForgetRepos hands it back, so GET /installed can tell
	// which repository is new.
	listed   []string
	listedOK bool
	// writable: the repositories (lower case) the last repository list
	// read from GitHub said the person may push to (push or admin), at
	// most maxWritable, the list's first in its order; writableAt: when
	// that list was read. CanWrite answers from it only, for accessTTL.
	writable   map[string]bool
	writableAt time.Time
	// private: the repositories (lower case) that same list said are
	// private, at most maxPrivate, the list's first in its order; read
	// with writableAt (CanSeePrivate).
	private map[string]bool
	// orgNames: organization ID → login, as GitHub named it ("" when it
	// wouldn't say), so a list rebuild doesn't ask again for organizations
	// it asked about lately.
	orgNames map[int64]orgName
}

type orgName struct {
	login     string    // "" when GitHub wouldn't name it
	until     time.Time // asked about again from then on
	forbidden int       // 403s in a row while refreshing a known name
}

type ssoSeen struct {
	url string
	at  time.Time
}

// LeftOut is an organization whose repositories GitHub left out of the
// person's list until they authorize its single sign-on.
type LeftOut struct {
	Org string // the organization's login; "" when GitHub didn't say
	URL string // where to authorize on GitHub; "" when there's none to trust
}

type seen struct {
	ok bool
	at time.Time
}

// repoOwner is the group of a "owner/name" key in a session's answers: its
// owner, so one organization filling its share never evicts another's.
func repoOwner(key string) string {
	owner, _, _ := strings.Cut(key, "/")
	return owner
}

// accessCache returns the session's access answers, made on first use.
// Call with Sessions.mu held.
func (sess *session) accessCache() *listcache.LRU[string, seen] {
	if sess.access == nil {
		sess.access = listcache.NewLRU[string, seen](maxAccess, maxAccess, repoOwner)
	}
	return sess.access
}

// ssoCache returns the session's single sign-on refusals, made on first
// use. Call with Sessions.mu held.
func (sess *session) ssoCache() *listcache.LRU[string, ssoSeen] {
	if sess.sso == nil {
		sess.sso = listcache.NewLRU[string, ssoSeen](maxAccess, maxAccess, repoOwner)
	}
	return sess.sso
}

// accessAnswer is the kept answer for key, if any, whatever its age:
// callers check it against accessTTL. Call with Sessions.mu held.
func (sess *session) accessAnswer(key string) (seen, bool) {
	if sess.access == nil {
		return seen{}, false
	}
	return sess.access.Get(key)
}

// ssoAnswer is the kept single sign-on refusal for key, if any, whatever
// its age. Call with Sessions.mu held.
func (sess *session) ssoAnswer(key string) (ssoSeen, bool) {
	if sess.sso == nil {
		return ssoSeen{}, false
	}
	return sess.sso.Get(key)
}

// Limits that keep memory bounded.
const (
	// A session ends at min(sign-in + sessionTTL, the GitHub token's
	// expiry) (GitHub's user tokens last 8 hours), or idleTTL after its
	// last request, whichever comes first (docs/design/access, "Sessions").
	sessionTTL = 12 * time.Hour
	idleTTL    = 2 * time.Hour
	// idleSlack: the idle end kept in the database is moved on only when
	// it would end sooner than idleTTL minus this, so a session in use
	// writes at most about once per idleSlack.
	idleSlack = 5 * time.Minute
	// stateTTL is how long signing in with GitHub, or linking it, may take.
	stateTTL = 30 * time.Minute
	// stateKept is how long the browser keeps such a sign-in's cookie, so
	// one that comes back late can say so.
	stateKept = 12 * time.Hour
	// boundTTL is how long a sign-in elsewhere may take (SetPending), and a
	// proven second sign-in waits for its Link press (SetLinkProof).
	boundTTL       = 10 * time.Minute
	accessTTL      = 5 * time.Minute
	maxSessions    = 10000
	maxUserSession = 20               // per account; the oldest is dropped
	maxAccess      = 200              // repositories remembered per session
	maxWritable    = 1000             // repositories with write access remembered per session (CanWrite)
	maxPrivate     = 1000             // private repositories remembered per session (CanSeePrivate)
	maxLeftOut     = 10               // organizations named per repository list
	maxOrgNames    = 100              // organization names remembered per session
	orgNameTTL     = time.Hour        // a renamed organization shows its new name after this
	orgUnknownTTL  = 15 * time.Minute // an organization GitHub won't name is asked about again after this, plus up to orgRetryJitter
	orgRetryTTL    = time.Minute      // after a failed lookup, a known name is kept (an unknown one stays unnamed) and asked about again after this
	orgRetryJitter = 20 * time.Second // up to this is added to orgRetryTTL and orgUnknownTTL, so one outage's retries don't all fall on the same rebuild
	orgMaxForbid   = 3                // after this many 403s in a row, a known name is asked about again only after orgUnknownTTL
	callbackPath   = "/auth/callback"
	// recheckAfter: a session kept in memory is read from the database
	// again when older than this, so signing out on one server copy ends
	// it on the others within this time.
	recheckAfter = 30 * time.Second
	// dbTimeout bounds one database call made for a request.
	dbTimeout = 5 * time.Second
	// maxUnknownLookups bounds the database reads running at once for
	// session IDs this copy doesn't know, so a flood of made-up cookies
	// can't take up the database (#1670). Past it, such a request is
	// answered "not signed in" without a read (fail closed). The read that
	// tells why a form with a session not saved there is refused (Check)
	// counts too; rechecks of sessions known here don't.
	maxUnknownLookups = 8
	// notFoundTTL: how long a "no such session" answer from the database
	// is reused for the same ID; maxNotFound bounds how many are kept
	// (past it, the oldest goes first).
	notFoundTTL = time.Minute
	maxNotFound = 10000
	// refusedLogEvery: how often, at most, a copy logs that it answered
	// unknown session IDs "not signed in" because the lookup slots were
	// full.
	refusedLogEvery = time.Minute
)

// ErrLeftCompany is SaveSignIn's refusal of a sign-in through a company that
// turned the person off.
var ErrLeftCompany = errors.New("auth: the company turned this person off")

// ErrSignedOutSince is SaveSignIn's refusal of a session made at or before
// its account last signed out everywhere: that session ended, and is never
// saved again (#2123). Signing in again makes a new one.
var ErrSignedOutSince = errors.New("auth: the session was made before its account signed out everywhere; sign in again")

// SavedSession is a session as the database keeps it.
type SavedSession struct {
	ID      string // the SHA-256 hash (hex) of the browser's session ID
	User    User   // its AccountID is set by LoadSignIn (0 for a session saved before accounts)
	Token   []byte // the person's GitHub token, sealed
	Created time.Time
	// Started is when the sign-in that made the session began (Login),
	// for SaveSignIn: one begun at or before the account last signed out
	// everywhere is refused, so "Sign out everywhere" ends sign-ins in
	// progress too (#2102). Zero: Created.
	Started time.Time
	Expires time.Time
	// IdleUntil: the session ends then unless a request comes first
	// (idleTTL after the last one).
	IdleUntil time.Time
	// Identity is the sign-in that made the session (SaveSignIn): its
	// account is found by it, or made.
	Identity Identity
	// SignIns are the session's sign-ins other than GitHub's. For
	// SaveSignIn, a session with no GitHub user (User.ID 0, no Token) has
	// exactly one: the sign-in through an organization's own provider that
	// made it (with Identity, that provider's identity); a GitHub session
	// has none. LoadSignIn reads them back, those through a provider that
	// is no longer its organization's left out.
	SignIns []access.SignIn
	// HostToken is the person's sign-in with the code host of Identity,
	// sealed (internal/hosttoken): SaveSignIn keeps it with the session.
	// None for GitHub (Token) and for a company's sign-in.
	HostToken []byte
	// Device is where it was signed in, as the account page shows it
	// ("Firefox on Linux"; "" when the browser didn't say): DeviceOf.
	Device string
}

// Identity is one sign-in method of an account (docs/design/access,
// "Accounts and identities"): keyed by the provider config, its issuer
// and the provider's stable subject ID, never an email or a login.
type Identity struct {
	Provider string // ProviderGitHub
	Issuer   string // for GitHub, its address (https://github.com, or a GitHub Enterprise server's)
	Subject  string // for GitHub, the user ID
	Display  string // shown only: for GitHub, the login
}

// ProviderGitHub is the provider config of GitHub identities. Any other
// provider config is an organization's own sign-in.
const ProviderGitHub = "github"

// SignIn is one of an account's live sessions, for the account page.
type SignIn struct {
	// Connector: an agent app's sign-in (the MCP connector); else a
	// browser's.
	Connector bool
	// ID is a browser session's hash (as SavedSession.ID), or a
	// connector's: the hash of its grant ID, which itself never leaves
	// the server. Neither is a key to anything.
	ID string
	// This: the session of the browser asking (SignIns sets it).
	This    bool
	Created time.Time
	// Ends: when it ends unless used again (a browser's) or at the latest
	// (a connector's).
	Ends time.Time
	// Where: a browser's DeviceOf, or the name an agent app registered
	// with (outside text: shown escaped, never trusted); "" when unknown.
	Where string
}

// EndedSignIns counts what EndAccountSignIns ended.
type EndedSignIns struct {
	Web       int64
	Connector int64
}

// Backend keeps the sessions in a database every server copy shares
// (#918), with the accounts they belong to (#978). store.DB is the
// PostgreSQL one.
type Backend interface {
	// SaveSignIn finds the account of s.Identity, or makes it, then adds
	// s to it with its sign-in, keeping only the perAccount newest
	// sessions of the account. It returns the account ID, or
	// ErrSignedOutSince for a session whose sign-in began (s.Started, or
	// s.Created without it) at or before the account last signed out
	// everywhere.
	SaveSignIn(ctx context.Context, s SavedSession, perAccount int) (int64, error)
	// LoadSignIn reads session id unless it ended by now (also when idle).
	LoadSignIn(ctx context.Context, id string, now time.Time) (SavedSession, bool, error)
	// DeleteSignIn ends session id.
	DeleteSignIn(ctx context.Context, id string) error
	// TouchSignIn moves session id's idle end to idleUntil (never past
	// its end, never back).
	TouchSignIn(ctx context.Context, id string, idleUntil time.Time) error
	// EndAccountSignIns ends every session of the account (by account ID,
	// or by the code host user ID for sessions saved before accounts):
	// browsers' and connectors', and the connector sign-ins approved but
	// not yet collected, from now.
	EndAccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) (EndedSignIns, error)
	// AccountSignIns lists the account's live sessions, newest first, at
	// most maxListed of each kind.
	AccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) ([]SignIn, error)
}

// IdentityEnder is a Backend that ends an account's sign-ins knowing the
// identity of the person signing out (store.DB has it): when the
// person has no account yet (sessions saved before accounts), the one it
// makes gets this server's GitHub address as its issuer, never a guess,
// so the next sign-in finds it on GitHub Enterprise too (#2102).
// signOutEverywhere uses it when the Backend has it, and
// EndAccountSignIns otherwise.
type IdentityEnder interface {
	EndIdentitySignIns(ctx context.Context, accountID int64, id Identity, now time.Time) (EndedSignIns, error)
}

// AppDisconnector is a Backend that ends one agent app's sign-in (a
// connector's) of an account, as Disconnect on the account page asks
// (#3554). store.DB is one. A Backend without it can't disconnect one
// app: DisconnectApp refuses (fail closed).
type AppDisconnector interface {
	// EndConnectorSignIn ends the live connector sign-in whose ID
	// (SignIn.ID) is id, only when AccountSignIns lists it for the
	// account (by account ID, or by the code host user ID for sessions
	// saved before accounts), and returns it; found is false, with
	// nothing ended, for any other id.
	EndConnectorSignIn(ctx context.Context, accountID, userID int64, id string, now time.Time) (s SignIn, found bool, err error)
}

// Sealer seals the GitHub tokens kept in the database (secret.Sealer).
type Sealer interface {
	Seal(id, plain string) []byte
	Open(id string, sealed []byte) (string, error)
}

// Sessions is the in-memory session store. Pending sign-ins keep nothing on
// the server: their state lives in a cookie.
//
// A Sessions must come from New, which sets its notFound set's ttl and max:
// one built as Sessions{} keeps no "no such session" answers and asks the
// database again every time.
type Sessions struct {
	// Problem answers a GitHub sign-in that failed with the Sign in page,
	// saying problem; next is the page asked for first ("" when this
	// browser's own cookie doesn't say). LinkProblem answers a link that
	// failed. Set before serving; nil answers with the sentence alone.
	Problem     func(w http.ResponseWriter, r *http.Request, code int, next, problem string)
	LinkProblem func(w http.ResponseWriter, r *http.Request, code int, problem string)

	cfg      Config
	mu       sync.Mutex
	sessions map[string]*session
	// randN returns a random number in [0, n), for orgRetryJitter. Tests
	// set a fixed source; nil (a Sessions built without New) uses
	// math/rand.
	randN func(n int64) int64
	// The GitHub App's owner, last read (AppOwner), under mu.
	appOwnerSlug  string
	appOwner      appOwnerEntry
	appOwnerReads uint64 // reads started, so the one started last is kept
	// db gives the database (nil: not connected now, sessions stay in
	// memory); sealer seals the tokens kept there. Both set once by
	// UseDatabase, before serving.
	db     func() Backend
	sealer Sealer
	// ended: sessions signed out here lately, so a read of the database
	// that started before the sign-out doesn't bring one back.
	ended Ended
	// unknownBusy: database reads running now for session IDs not known
	// here, or to tell why an unsaved one is refused (at most
	// maxUnknownLookups, takeLookupSlot), under mu.
	unknownBusy int
	// notFound: by hashID, the session IDs the database lately said it
	// doesn't have (for notFoundTTL, at most maxNotFound), under mu.
	notFound recentSet
	// lookupsRefused counts, by why the slot was wanted, the database
	// reads not made because every lookup slot was taken, since
	// refusedLogged (logged at most every refusedLogEvery per why), under
	// mu.
	lookupsRefused [slotUses]int
	refusedLogged  [slotUses]time.Time
	// sessionID makes a new session's ID; nil uses randomID. Tests set a
	// fixed one.
	sessionID func() string
}

// UseDatabase keeps sessions in the database db gives, with their GitHub
// tokens sealed by sealer. While it isn't connected (db gives nil),
// signing in is refused rather than making a session kept only in this
// copy's memory (#978). Call it before serving.
func (s *Sessions) UseDatabase(db func() Backend, sealer Sealer) {
	if db != nil && sealer != nil {
		s.db, s.sealer = db, sealer
	}
}

func (s *Sessions) backend() Backend {
	if s.db == nil {
		return nil
	}
	return s.db()
}

// hashID is how a session ID is kept in the database.
func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// idBytes is how many random bytes randomID reads; an ID is twice as many
// lowercase hex characters (idLen).
const (
	idBytes = 32
	idLen   = 2 * idBytes
)

// ValidID reports whether v has the form of a session ID: idLen lowercase
// hex characters, as randomID (and the web password's sessions) make. A
// session cookie of any other form is ignored before any work, so a
// made-up value, however long, is never looked up, kept or remembered.
func ValidID(v string) bool {
	if len(v) != idLen {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// sealID is what a session's sealed token is bound to.
func sealID(hash string) string { return "sign-in:" + hash }

// Cookie names. With https they carry the __Host- prefix, so a sibling
// subdomain can't plant them.
func (s *Sessions) sessionName() string { return s.prefix() + "mp_session" }
func (s *Sessions) stateName() string   { return s.prefix() + "mp_state" }
func (s *Sessions) prefix() string {
	if s.Secure() {
		return "__Host-"
	}
	return ""
}

// SetLog sets where sign-in failures are recorded.
func (s *Sessions) SetLog(l *slog.Logger) {
	if l != nil {
		s.cfg.Log = l
	}
}

// Secure reports whether cookies are marked Secure (the public URL is https).
func (s *Sessions) Secure() bool { return strings.HasPrefix(s.cfg.PublicURL, "https://") }

// PublicURL returns the origin people reach Mergepace on.
func (s *Sessions) PublicURL() string { return s.cfg.PublicURL }

// errCantSave is start's refusal when the session can't be saved in the
// database, or the browser's earlier one ended there (MsgCantSignIn says
// it to people).
var errCantSave = errors.New("auth: the session can't be saved now")

// start makes sess this browser's session for ttl from now: it ends the
// browser's earlier session, saves sess in the database when sessions
// are kept there (saved gives its identity, when the sign-in began and,
// for a session with no GitHub sign-in, the sign-in that made it), keeps
// it in memory and sets the cookie. The caller then sends the browser on.
// It fails with ErrSignedOutSince for a sign-in begun before its account
// signed out everywhere, and errCantSave when the database can't answer
// (logged here). A session with no GitHub sign-in needs the database:
// without one it fails (errCantSave), as one in memory only would escape
// "Sign out everywhere".
func (s *Sessions) start(w http.ResponseWriter, r *http.Request, sess *session, saved SavedSession, hostToken string, ttl time.Duration) error {
	now := s.cfg.Now()
	sid := randomID()
	if s.sessionID != nil {
		sid = s.sessionID()
	}
	sess.created, sess.expires, sess.access = now, now.Add(ttl), nil
	sess.idleUntil = idleEnd(now, sess.expires)
	if !sess.gitHub() && s.db == nil {
		s.cfg.Log.Warn("sign-in: a company sign-in needs sessions kept in the database (MERGEPACE_TOKEN_KEY and DATABASE_URL)")
		return errCantSave
	}
	old, oldErr := r.Cookie(s.sessionName())
	hadOld := oldErr == nil && ValidID(old.Value) // any other value is ignored
	if hadOld && !s.endSaved(r.Context(), old.Value, "sign-in: couldn't end the earlier session in the database") {
		// Signing in again replaces this browser's session: don't leave the
		// earlier one working where the database keeps it.
		return errCantSave
	}
	if s.db != nil {
		// Sessions are kept in the database: one kept only in this copy's
		// memory would escape sign-out on other copies, "Sign out
		// everywhere" too, so signing in fails closed (#978).
		db := s.backend()
		if db == nil {
			s.cfg.Log.Warn("sign-in: couldn't save the session: the database isn't connected")
			return errCantSave
		}
		ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
		h := hashID(sid)
		saved.ID, saved.User, saved.Created, saved.Expires = h, sess.user, now, sess.expires
		saved.IdleUntil, saved.Device = sess.idleUntil, DeviceOf(r.UserAgent())
		if sess.token != "" {
			saved.Token = s.sealer.Seal(sealID(h), sess.token)
		}
		if hostToken != "" {
			saved.HostToken = s.sealer.Seal(hosttoken.SealID(hosttoken.ID(h, saved.Identity.Provider)), hostToken)
		}
		if saved.Started.After(now) {
			saved.Started = now // never later than the session it makes
		}
		// The person's account is found by the identity they signed in
		// with, or made (#978).
		account, err := db.SaveSignIn(ctx, saved, maxUserSession)
		cancel()
		if errors.Is(err, ErrSignedOutSince) {
			// The sign-in began before its account signed out everywhere
			// (or this copy's clock is behind the one that did): the
			// session is refused, never saved (#2102).
			s.cfg.Log.Warn("sign-in: the session was refused: its account signed out everywhere after the sign-in began")
			return ErrSignedOutSince
		}
		if errors.Is(err, ErrLeftCompany) {
			return ErrLeftCompany
		}
		if err != nil {
			s.cfg.Log.Warn("sign-in: couldn't save the session in the database", "err", err)
			return errCantSave
		}
		sess.saved, sess.checked = true, now
		sess.user.AccountID = account
		sess.signIns = slices.Clone(saved.SignIns)
	}
	s.mu.Lock()
	if hadOld {
		delete(s.sessions, old.Value) // signing in again replaces this browser's session
		s.ended.Add(old.Value, now)
	}
	s.prune(now)
	s.makeRoom(sess.user)
	s.sessions[sid] = sess
	s.notFound.forget(hashID(sid))
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: s.sessionName(), Value: sid, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	return nil
}

// MaxPending is the most bytes SetPending keeps.
const MaxPending = 1024

// pendingKind starts what a pending cookie's signature covers, so it
// can't be taken for a state cookie or any other value signed with the
// same secret.
const pendingKind = "mergepace pending sign-in\x00"

func (s *Sessions) pendingName() string { return s.prefix() + "mp_pending" }

// pendingBinding is what binds a pending sign-in to the browser session r
// has now ("-" for none): a hash of the session ID that can't be used as
// the session or looked up by.
func (s *Sessions) pendingBinding(r *http.Request) string {
	c, err := r.Cookie(s.sessionName())
	if err != nil || !ValidID(c.Value) {
		return "-"
	}
	sum := sha256.Sum256([]byte(pendingKind + c.Value))
	return hex.EncodeToString(sum[:16])
}

// SetPending keeps a sign-in in progress elsewhere (an organization's own
// provider) in a cookie for this browser, signed with the GitHub App's
// client secret, with when it began and bound to the session the browser
// has now: TakePending gives it back only within 10 minutes, to the same
// browser and session (docs/design/access, "Sessions": pending sign-ins).
// payload is the caller's (at most MaxPending bytes): signed, not hidden,
// so the browser holding it can read it. Starting another replaces it.
func (s *Sessions) SetPending(w http.ResponseWriter, r *http.Request, payload []byte) error {
	return s.setBound(w, r, s.pendingName(), pendingKind, payload, boundTTL)
}

// TakePending gives back the sign-in in progress SetPending kept, and when
// it began, and removes it (single use, whatever comes next). ok is false
// when there is none, or it is older than 10 minutes, from another
// session of this browser, or its signature doesn't match.
func (s *Sessions) TakePending(w http.ResponseWriter, r *http.Request) (payload []byte, started time.Time, ok bool) {
	s.clearCookie(w, s.pendingName())
	return s.readBound(r, s.pendingName(), pendingKind)
}

// setBound sets cookie name to payload (1 to MaxPending bytes), with now,
// bound to the session r has (pendingBinding) and signed with the GitHub
// App's client secret under kind; the browser keeps it for keep. Pending
// sign-ins, link states and link proofs are kept so, each under its own
// kind, so one can never be taken for another.
func (s *Sessions) setBound(w http.ResponseWriter, r *http.Request, name, kind string, payload []byte, keep time.Duration) error {
	if len(payload) == 0 || len(payload) > MaxPending {
		return errors.New("auth: a pending sign-in is 1 to MaxPending bytes")
	}
	v := base64.RawURLEncoding.EncodeToString(payload) + "." + strconv.FormatInt(s.cfg.Now().UnixMicro(), 10) + "." + s.pendingBinding(r)
	v += "." + strings.TrimPrefix(sign.Sign([]byte(s.cfg.ClientSecret), []byte(kind+v)), sign.Prefix)
	http.SetCookie(w, &http.Cookie{Name: name, Value: v, Path: "/", MaxAge: int(keep.Seconds()),
		HttpOnly: true, Secure: s.Secure(), SameSite: http.SameSiteLaxMode})
	return nil
}

// readBound reads the cookie setBound set as name under kind, leaving it:
// ok is false when there is none, or it is older than boundTTL, from
// another session of this browser, or its signature doesn't match.
func (s *Sessions) readBound(r *http.Request, name, kind string) (payload []byte, started time.Time, ok bool) {
	payload, started, here, ok := s.openBound(r, name, kind)
	if !ok || !here || s.cfg.Now().Sub(started) >= boundTTL {
		return nil, time.Time{}, false
	}
	return payload, started, true
}

// openBound is readBound whatever the cookie's age and session: here says
// whether it is of the session r has now.
func (s *Sessions) openBound(r *http.Request, name, kind string) (payload []byte, started time.Time, here, ok bool) {
	c, err := r.Cookie(name)
	if err != nil || len(c.Value) > base64.RawURLEncoding.EncodedLen(MaxPending)+1+maxStartedLen+1+32+1+stateSigLen {
		return nil, time.Time{}, false, false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 4 || len(parts[3]) != stateSigLen || len(parts[1]) == 0 || len(parts[1]) > maxStartedLen {
		return nil, time.Time{}, false, false
	}
	signed := strings.Join(parts[:3], ".")
	if !sign.Verify([]byte(s.cfg.ClientSecret), []byte(kind+signed), sign.Prefix+parts[3]) {
		return nil, time.Time{}, false, false
	}
	us, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || us < 0 {
		return nil, time.Time{}, false, false
	}
	started = time.UnixMicro(us)
	if started.After(s.cfg.Now().Add(time.Minute)) {
		return nil, time.Time{}, false, false
	}
	payload, err = base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) == 0 || len(payload) > MaxPending {
		return nil, time.Time{}, false, false
	}
	return payload, started, parts[2] == s.pendingBinding(r), true
}

// validLogin accepts a GitHub account name: letters, digits and hyphens.
func validLogin(l string) bool {
	if l == "" || len(l) > 39 {
		return false
	}
	for _, c := range l {
		if !(c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// exchange trades the sign-in code for the person's token.
func (s *Sessions) exchange(ctx context.Context, code string) (string, time.Duration, error) {
	form := url.Values{"client_id": {s.cfg.ClientID}, "client_secret": {s.cfg.ClientSecret}, "code": {code},
		"redirect_uri": {s.cfg.PublicURL + callbackPath}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.GitHubURL+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mergepace")
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", 0, err
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", 0, fmt.Errorf("github: sign-in code refused (%d %s)", resp.StatusCode, out.Error)
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

func (s *Sessions) fetchUser(ctx context.Context, tok string) (User, error) {
	var u struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	status, _, err := s.get(ctx, tok, "/user", &u)
	if err != nil {
		return User{}, err
	}
	if status != http.StatusOK || u.Login == "" {
		return User{}, fmt.Errorf("github: /user returned %d", status)
	}
	return User{Login: u.Login, ID: u.ID}, nil
}

// get reads path from the API with the person's token. It returns the
// status and headers, and an error for anything but 2xx or a transport
// failure.
func (s *Sessions) get(ctx context.Context, tok, path string, out any) (int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.APIURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "mergepace")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, resp.Header, fmt.Errorf("github: %s returned %d", path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return resp.StatusCode, resp.Header, err
		}
	}
	return resp.StatusCode, resp.Header, nil
}

// prune drops sessions that ended here: past their end, or past their
// idle end (#2102). A saved one dropped while still in use on another
// copy is read from the database again at its next request. Call with
// s.mu held.
func (s *Sessions) prune(now time.Time) {
	for id, sess := range s.sessions {
		if now.After(sess.expires) || (!sess.idleUntil.IsZero() && now.After(sess.idleUntil)) {
			delete(s.sessions, id)
		}
	}
}

// maxNext bounds the paths SafeNext accepts (shorter than this).
const maxNext = 2048

// SafeNext accepts only paths on this site ("/x", not "//evil", "/\evil"
// or a path hiding control characters, which browsers drop).
func SafeNext(p string) bool {
	if len(p) == 0 || len(p) >= maxNext || p[0] != '/' || strings.HasPrefix(p, "//") || strings.Contains(p, "\\") {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//")
}

func randomID() string {
	b := make([]byte, idBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// AppOwner is who owns a GitHub App, as GitHub's public page for it says.
type AppOwner struct {
	Login string
	ID    int64
	// Person is true when the owner is a personal account, not an
	// organization.
	Person bool
}

// How long an App's owner is reused, and how long a failed read is.
const (
	appOwnerTTL     = time.Hour
	appOwnerFailTTL = time.Minute
)

type appOwnerEntry struct {
	owner AppOwner
	err   error
	at    time.Time
	read  uint64 // which read it was (appOwnerReads when it started)
}

// AppOwner reads who owns the GitHub App slug (GET /apps/{slug}), with the
// signed-in person's token. The answer is kept for an hour and shared by
// every session; a failed read is kept for a minute, a timed-out one
// included, unless it failed because ctx was cancelled. Of reads that
// overlap, the one started last is kept, however they finish. It fails
// when nobody is signed in on r and nothing is kept.
func (s *Sessions) AppOwner(ctx context.Context, r *http.Request, slug string) (AppOwner, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	e, ok := s.appOwner, s.appOwnerSlug == slug
	s.appOwnerReads++
	read := s.appOwnerReads
	s.mu.Unlock()
	if ok && ((e.err == nil && now.Sub(e.at) < appOwnerTTL) || (e.err != nil && now.Sub(e.at) < appOwnerFailTTL)) {
		return e.owner, e.err
	}
	if !validSlug(slug) {
		return AppOwner{}, errors.New("auth: no app name to read its owner")
	}
	sess := s.session(r)
	if sess == nil {
		return AppOwner{}, errors.New("auth: nobody signed in to read the app's owner")
	}
	var out struct {
		Owner struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
			Type  string `json:"type"`
		} `json:"owner"`
	}
	_, _, err := s.get(ctx, sess.token, "/apps/"+slug, &out)
	var o AppOwner
	if err == nil && (out.Owner.ID == 0 || !validLogin(out.Owner.Login)) {
		err = errors.New("auth: GitHub didn't name the app's owner")
	}
	if err == nil {
		o = AppOwner{Login: out.Owner.Login, ID: out.Owner.ID, Person: out.Owner.Type == "User"}
	}
	// A read that failed only because the caller went away (a closed tab)
	// says nothing about GitHub, so it isn't kept for everyone else, and
	// what was kept before stays. A real failure (a 500) whose caller went
	// away just after is still kept, and one that timed out is too: GitHub
	// is slow, and asking again on every check would only add to it
	// (#2300, #2316).
	if err != nil && errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled) {
		return o, err
	}
	s.mu.Lock()
	// The read started last is kept: the slower of two reads that both
	// found the kept answer old mustn't undo the other's, a success over
	// a newer failure no more than a failure over a newer success
	// (#2316, #2327), nor an older read of another slug a newer one's.
	if s.appOwner.read < read {
		s.appOwnerSlug, s.appOwner = slug, appOwnerEntry{owner: o, err: err, at: now, read: read}
	}
	s.mu.Unlock()
	return o, err
}

// validSlug says slug is a GitHub App's URL name.
func validSlug(slug string) bool {
	if slug == "" || len(slug) > 100 {
		return false
	}
	for _, c := range slug {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
