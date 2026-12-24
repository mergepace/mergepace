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
	Flow  oauthclient.Config
	// Identity reads who signed in with an access token.
	Identity func(ctx context.Context, accessToken string) (oauthclient.Identity, error)
}

// Sessions is what a sign-in needs of the server's sessions (*auth.Sessions).
type Sessions interface {
	SetPending(w http.ResponseWriter, r *http.Request, payload []byte) error
	TakePending(w http.ResponseWriter, r *http.Request) (payload []byte, started time.Time, ok bool)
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
		out[i] = Button{Title: host.Title, Href: strings.Replace(StartPath, "{host}", url.PathEscape(host.ID), 1)}
		if next != "" {
			out[i].Href += "?next=" + url.QueryEscape(next)
		}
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
}

// Start sends the browser to the host's sign-in page.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	host, ok := h.host(r.PathValue("host"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	p := pending{Host: host.ID, State: oauthclient.NewState(), Verifier: oauthclient.NewVerifier(), Next: r.URL.Query().Get("next")}
	if !auth.SafeNext(p.Next) {
		p.Next = ""
	}
	link, err := host.Flow.AuthURL(p.State, p.Verifier)
	var payload []byte
	if err == nil {
		payload, err = json.Marshal(p)
	}
	if err == nil {
		err = h.Sessions.SetPending(w, r, payload)
	}
	if err != nil {
		h.Log.Warn("host sign-in: couldn't start it", "host", host.ID, "err", err)
		h.Problem(w, r, http.StatusInternalServerError, p.Next, "Mergepace couldn't start the sign-in with "+host.Title+". Try again in a minute.")
		return
	}
	http.Redirect(w, r, link, http.StatusSeeOther)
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
	if q.Get("error") != "" {
		h.Problem(w, r, http.StatusForbidden, p.Next, "The sign-in was cancelled on "+host.Title+". Try again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	id, tok, err := who(ctx, host, q.Get("code"), p.Verifier)
	if err != nil {
		// The adapters' errors hold no token, code or secret.
		h.Log.Warn("host sign-in: couldn't read who signed in", "host", host.ID, "err", err)
		h.Problem(w, r, http.StatusBadGateway, p.Next, "Mergepace couldn't sign you in with "+host.Title+". Try again in a minute. If it keeps failing, check that your "+host.Title+" account is active.")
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
	to, err := h.Sessions.SignInAccountTo(w, r, auth.AccountSignIn{
		// Keyed by the host and its stable account ID: never by an email or
		// the login, which is only shown.
		Identity: auth.Identity{Provider: host.ID, Issuer: host.URL, Subject: id.ID, Display: Shown(id.Login, "Someone on "+host.Title)},
		// No organization: a host's sign-in vouches for none (access.SignIn).
		SignIn:  access.SignIn{Provider: host.ID, Tenant: host.URL, At: now()},
		Started: started, HostToken: hosttoken.Encode(tok),
	}, next)
	if err != nil {
		h.Problem(w, r, http.StatusServiceUnavailable, p.Next, err.Error())
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// who trades code for a token pair and reads whose it is.
func who(ctx context.Context, host Host, code, verifier string) (oauthclient.Identity, oauthclient.Token, error) {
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
