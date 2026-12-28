// Package hostsignin is "Sign in with <code host>" for the hosts in the
// server file's hosts: list that sign people in with an OAuth app
// (docs/design/hosts, "Connecting a host"). The main host's own sign-in
// is internal/auth's.
//
// The person goes to the host's sign-in page and comes back; their Mergepace
// account is found by the host's stable account ID, or made, and the browser
// gets a session with that sign-in. The session carries no role: a host only
// vouches for who somebody is here. What they may do in a repository is read
// from its host, live, with the sign-in kept sealed beside the session
// (internal/hosttoken).
//
// A browser signed in with the main host keeps that session, with this sign-in
// beside it, when both are linked to one account (Handler.Keep); any other
// sign-in replaces the browser's session.
//
// "Link another" on the account page goes the same way (StartLink), but its
// return signs nobody in: it proves the identity to the page that confirms the
// link (auth.SetLinkProof).
//
// The sign-in in progress is kept in auth's pending cookie: signed, bound to
// this browser's session, used once, for ten minutes.
package hostsignin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// The addresses, for a router: {host} is the host's config ID.
const (
	StartPath  = "/login/host/{host}"
	FinishPath = "/auth/host/{host}/callback"
)

// CallbackPath is where host id sends the person back to: what its OAuth app
// is registered with, after the server's own address.
func CallbackPath(id string) string {
	return strings.Replace(FinishPath, "{host}", url.PathEscape(id), 1)
}

// timeout bounds the calls of one return.
const timeout = 20 * time.Second

// nameMax bounds the name shown that a sign-in gives, in characters.
const nameMax = 200

// Host is one code host people can sign in with.
type Host struct {
	ID    string // its config ID, as every stored key names it
	Title string // its name on screen
	URL   string // its address: the issuer its identities are kept under
	Early bool   // not open to everyone yet (config.HostEntry.Early)
	Flow  oauthclient.Config
	// Identity reads who signed in with an access token.
	Identity func(ctx context.Context, accessToken string) (oauthclient.Identity, error)
}

// Sessions is what a sign-in needs of the server's sessions (*auth.Sessions).
type Sessions interface {
	SetPending(w http.ResponseWriter, r *http.Request, payload []byte) error
	TakePending(w http.ResponseWriter, r *http.Request) (payload []byte, started time.Time, ok bool)
	Linker
	SessionHash(r *http.Request) string
	// Recheck has the account's sessions read again from the database.
	Recheck(account int64)
	SignInAccountTo(w http.ResponseWriter, r *http.Request, a auth.AccountSignIn, next string) (string, error)
	// CanSignOutEverywhere is whether sessions are kept in the database:
	// these are never kept only in memory.
	CanSignOutEverywhere() bool
}

var _ Sessions = (*auth.Sessions)(nil)

// Handler signs people in with Hosts. A nil one offers none.
type Handler struct {
	Hosts    []Host
	Sessions Sessions
	Log      *slog.Logger
	Now      func() time.Time // nil: time.Now
	// Problem answers with the Sign in page, saying problem.
	Problem func(w http.ResponseWriter, r *http.Request, code int, next, problem string)
	// Keep adds a sign-in to the live session with this hash, when its identity
	// is on account; false when it isn't. Nil: none is ever added.
	Keep func(ctx context.Context, session string, account int64, a auth.AccountSignIn) (bool, error)
	// LinkProblem answers with the account page, saying why nothing was
	// linked.
	LinkProblem func(w http.ResponseWriter, r *http.Request, code int, problem string)
}

// Button is one "Sign in with …" on the Sign in page.
type Button struct{ Title, Href string }

// Buttons are the hosts' buttons, in the server file's order; next is where
// to go after signing in ("" for the home page).
func (h *Handler) Buttons(next string) []Button {
	if !h.on() {
		return nil
	}
	out := make([]Button, len(h.Hosts))
	for i, host := range h.Hosts {
		out[i] = Button{Title: host.Title, Href: h.Page(host.ID, next)}
	}
	return out
}

// Page is where signing in with the host named id starts, going to next after
// it; "" for a host not offered here.
func (h *Handler) Page(id, next string) string {
	if _, ok := h.host(id); !ok {
		return ""
	}
	at := strings.Replace(StartPath, "{host}", url.PathEscape(id), 1)
	if next != "" {
		at += "?next=" + url.QueryEscape(next)
	}
	return at
}

// LinkButtons are the hosts whose sign-in can be linked to an account, each
// with where its form posts: path, then the host's config ID.
func (h *Handler) LinkButtons(path string) []Button {
	if !h.on() {
		return nil
	}
	out := make([]Button, len(h.Hosts))
	for i, host := range h.Hosts {
		out[i] = Button{Title: host.Title, Href: path + url.PathEscape(host.ID)}
	}
	return out
}

func (h *Handler) on() bool {
	return h != nil && len(h.Hosts) > 0 && h.Sessions != nil && h.Sessions.CanSignOutEverywhere()
}

func (h *Handler) host(id string) (Host, bool) {
	if !h.on() {
		return Host{}, false
	}
	for _, host := range h.Hosts {
		if host.ID == id {
			return host, true
		}
	}
	return Host{}, false
}

// Flow is how host signs people in, to renew a sign-in with
// (hosttoken.Keeper); ok is false for one that isn't offered here.
func (h *Handler) Flow(host string) (oauthclient.Config, bool) {
	x, ok := h.host(host)
	return x.Flow, ok
}

// SignedIn is the title of the host that u's session signed in with, when it
// signed in with nothing else; "" otherwise. Such a session opens no
// repository yet.
func (h *Handler) SignedIn(u *auth.User) string {
	if u == nil || u.ID > 0 || u.Session == nil || len(u.Session.SignIns) != 1 {
		return ""
	}
	host, _ := h.host(u.Session.SignIns[0].Provider)
	return host.Title
}

// pending is a sign-in in progress, as its cookie keeps it.
type pending struct {
	Host     string `json:"h"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Next     string `json:"x,omitempty"`
	Link     bool   `json:"l,omitempty"` // to link it, signing nobody in
}

// begin keeps p, a sign-in with host, in the browser and gives the address of
// the host's sign-in page.
func (h *Handler) begin(w http.ResponseWriter, r *http.Request, host Host, p pending) (string, error) {
	p.Host, p.State, p.Verifier = host.ID, oauthclient.NewState(), oauthclient.NewVerifier()
	link, err := host.Flow.AuthURL(p.State, p.Verifier)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return link, h.Sessions.SetPending(w, r, payload)
}

// cantStart is a sign-in that couldn't be begun, in words.
func (h *Handler) cantStart(host Host, err error) string {
	h.Log.Warn("host sign-in: couldn't start it", "host", host.ID, "err", err)
	return "Mergepace couldn't start the sign-in with " + host.Title + ". Try again in a minute."
}

// Start sends the browser to the host's sign-in page.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	host, ok := h.host(r.PathValue("host"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	p := pending{Next: r.URL.Query().Get("next")}
	if !auth.SafeNext(p.Next) {
		p.Next = ""
	}
	link, err := h.begin(w, r, host, p)
	if err != nil {
		h.Problem(w, r, http.StatusInternalServerError, p.Next, h.cantStart(host, err))
		return
	}
	http.Redirect(w, r, link, http.StatusSeeOther)
}

// StartLink starts linking the person's sign-in with the host named id to the
// account signed in on r, and gives the address where the caller sends the
// browser. The caller checks first that the person may change their sign-in
// methods now. listed is false for a host not offered here; problem is why it
// couldn't start.
func (h *Handler) StartLink(w http.ResponseWriter, r *http.Request, id string) (link string, listed bool, problem string) {
	host, ok := h.host(id)
	if !ok {
		return "", false, ""
	}
	link, err := h.begin(w, r, host, pending{Link: true})
	if err != nil {
		return "", true, h.cantStart(host, err)
	}
	return link, true, ""
}

// Finish is where the host sends the browser back: it checks the sign-in
// this browser started, reads who signed in, and signs them in. The host's
// own words are never shown.
func (h *Handler) Finish(w http.ResponseWriter, r *http.Request) {
	host, ok := h.host(r.PathValue("host"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	var p pending
	raw, started, ok := h.Sessions.TakePending(w, r)
	if !ok || json.Unmarshal(raw, &p) != nil || p.Host != host.ID || p.State == "" ||
		subtle.ConstantTimeCompare([]byte(p.State), []byte(q.Get("state"))) != 1 {
		h.Problem(w, r, http.StatusBadRequest, "", "This sign-in has expired or was started in another browser. Sign in with "+host.Title+" again.")
		return
	}
	if !auth.SafeNext(p.Next) {
		p.Next = ""
	}
	fail := func(code int, problem string) {
		if p.Link {
			h.LinkProblem(w, r, code, problem)
			return
		}
		h.Problem(w, r, code, p.Next, problem)
	}
	if q.Get("error") != "" {
		fail(http.StatusForbidden, "The sign-in was cancelled on "+host.Title+". Try again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	id, tok, err := identify(ctx, host, q.Get("code"), p.Verifier)
	if err != nil {
		// The adapters' errors hold no token, code or secret.
		h.Log.Warn("host sign-in: couldn't read who signed in", "host", host.ID, "err", err)
		fail(http.StatusBadGateway, "Mergepace couldn't sign you in with "+host.Title+". Try again in a minute. If it keeps failing, check that your "+host.Title+" account is active.")
		return
	}
	// Keyed by the host and its stable account ID: never by an email or the
	// login, which is only shown.
	who := auth.Identity{Provider: host.ID, Issuer: host.URL, Subject: id.ID, Display: Shown(id.Login, "Someone on "+host.Title)}
	if p.Link {
		// The token is dropped.
		if code, problem := ProveLink(h.Sessions, w, r, who); problem != "" {
			fail(code, problem)
		}
		return
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	next := p.Next
	if next == "" {
		next = "/"
	}
	a := auth.AccountSignIn{
		Identity: who,
		// No organization: a host's sign-in vouches for none (access.SignIn).
		SignIn:  access.SignIn{Provider: host.ID, Tenant: host.URL, At: now()},
		Started: started, HostToken: hosttoken.Encode(tok),
	}
	switch kept, err := h.keep(ctx, r, a); {
	case err != nil:
		h.Log.Warn("host sign-in: couldn't keep it with the session", "host", host.ID, "err", err)
		fail(http.StatusServiceUnavailable, "Mergepace can't reach its database just now. You're still signed in as before. Try again in a minute.")
		return
	case kept:
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	to, err := h.Sessions.SignInAccountTo(w, r, a, next)
	if err != nil {
		h.Problem(w, r, http.StatusServiceUnavailable, p.Next, err.Error())
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// keep adds a to the browser's session, when it signed in with the main host
// and a's identity is on the same account.
func (h *Handler) keep(ctx context.Context, r *http.Request, a auth.AccountSignIn) (bool, error) {
	u := h.Sessions.Account(r)
	if h.Keep == nil || u == nil || u.ID <= 0 || u.AccountID <= 0 {
		return false, nil
	}
	session := h.Sessions.SessionHash(r)
	if session == "" {
		return false, nil
	}
	kept, err := h.Keep(ctx, session, u.AccountID, a)
	if kept {
		h.Sessions.Recheck(u.AccountID)
	}
	return kept, err
}

// Linker is what ProveLink needs of the server's sessions (*auth.Sessions).
type Linker interface {
	Account(r *http.Request) *auth.User
	SetLinkProof(w http.ResponseWriter, r *http.Request, id auth.Identity) error
}

// ProveLink ends a second sign-in that was started to link id: it keeps the
// proof and sends the browser to the page that confirms it. TakePending gave
// the sign-in back only to the browser that started it; that session must still
// be signed in. problem, when there is one, is still to be answered.
func ProveLink(s Linker, w http.ResponseWriter, r *http.Request, id auth.Identity) (code int, problem string) {
	if s.Account(r) == nil {
		return http.StatusBadRequest, auth.MsgLinkEnded
	}
	if err := s.SetLinkProof(w, r, id); err != nil {
		return http.StatusInternalServerError, auth.MsgCantSignIn
	}
	http.Redirect(w, r, auth.LinkPath, http.StatusSeeOther)
	return 0, ""
}

// identify trades code for a token pair and reads whose it is.
func identify(ctx context.Context, host Host, code, verifier string) (oauthclient.Identity, oauthclient.Token, error) {
	tok, err := host.Flow.Exchange(ctx, code, verifier)
	if err != nil {
		return oauthclient.Identity{}, oauthclient.Token{}, err
	}
	id, err := host.Identity(ctx, tok.Access)
	if err == nil {
		err = id.Check()
	}
	return id, tok, err
}

// Shown is the name kept for a person whom a sign-in named name (its text,
// only ever shown), or nobody when it gave none.
func Shown(name, nobody string) string {
	name = strings.TrimSpace(strings.ToValidUTF8(name, ""))
	if name == "" {
		return nobody
	}
	if utf8.RuneCountInString(name) > nameMax {
		name = string([]rune(name)[:nameMax])
	}
	return name
}
