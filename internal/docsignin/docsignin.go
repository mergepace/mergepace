// Package docsignin is a "Connect with …" button for doc sources
// (docs/design/docsources, the button that comes before the key): a workspace
// admin connects a doc source by signing in with the service, picking there,
// in the service's own chooser, the documents it may read. Nothing of the
// service runs on Mergepace's pages: the chooser is the service's page,
// reached by a redirect.
//
// The sign-in is the shared one (internal/integration/oauthclient): PKCE,
// and a one-time state kept in a signed cookie bound to the session that
// started it, for 10 minutes (auth.Sessions' pending sign-in). The way back
// is taken only with that state, from the same person, and what it brings is
// saved only by Save, which checks again that the person may change the
// workspace's connections. Coming back with nothing picked changes nothing.
//
// Nothing here names a service: each one's integration.Spec (its SignIn)
// says where to sign in, what to ask for and how to read what was picked.
package docsignin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// BackPath is where the service sends the person back: {source} is the doc
// source's name. Its full address is what the app is registered with.
const BackPath = "/auth/docs/{source}"

// CallbackPath is BackPath for source.
func CallbackPath(source string) string {
	return strings.Replace(BackPath, "{source}", url.PathEscape(source), 1)
}

// App is one doc source's sign-in on this server.
type App struct {
	Spec integration.Spec
	Flow oauthclient.Config
}

// NewApp is spec's sign-in with the server's app: its client ID, its secret
// (read only for the call that sends it) and the server's public address,
// calling the service through client. It fails for a spec with no SignIn,
// or one whose Spec doesn't check.
func NewApp(spec integration.Spec, clientID string, clientSecret func(context.Context) (string, error), publicURL string, client *integration.Client) (App, error) {
	if spec.SignIn == nil {
		return App{}, fmt.Errorf("%s has no sign-in", spec.Title)
	}
	if err := spec.Check(); err != nil {
		return App{}, err
	}
	si := spec.SignIn
	return App{Spec: spec, Flow: oauthclient.Config{
		AuthorizeURL: si.AuthorizeURL, TokenURL: si.TokenURL, ClientID: clientID, ClientSecret: clientSecret,
		Scopes: si.Scopes, RedirectURL: strings.TrimRight(publicURL, "/") + CallbackPath(spec.Name), Client: client,
	}}, nil
}

// authURL is the service's sign-in page for state and verifier, with the
// sign-in's own parameters (the chooser's).
func (a App) authURL(state, verifier string) (string, error) {
	link, err := a.Flow.AuthURL(state, verifier)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range a.Spec.SignIn.Params {
		if q.Get(k) == "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Sessions is what this needs of the server's sessions (*auth.Sessions).
type Sessions interface {
	Account(r *http.Request) *auth.User
	SetPending(w http.ResponseWriter, r *http.Request, payload []byte) error
	TakePending(w http.ResponseWriter, r *http.Request) (payload []byte, started time.Time, ok bool)
}

var _ Sessions = (*auth.Sessions)(nil)

// Picked is what one way back brings, for Save: the entries picked (of the
// sign-in's ScopeKey, each checked), the tokens and the account they read
// with. Its String never shows the tokens.
type Picked struct {
	Source, Workspace string
	// Replace is the person's yes, asked on the page before the sign-in,
	// to replacing the key the connection has now.
	Replace bool
	Entries []string
	Tokens  integration.SignedInTokens
	// Account is the account at the service, in words (an email).
	Account string
}

// Outcome is what a sign-in came to, for the page to say: one of a fixed
// set, so nothing from outside is ever shown.
type Outcome string

// The outcomes.
const (
	Saved      Outcome = "saved"
	NonePicked Outcome = "none"
	Cancelled  Outcome = "cancelled"
	Refused    Outcome = "refused"
	Expired    Outcome = "expired"
	NotAllowed Outcome = "not-allowed"
	Failed     Outcome = "failed"
)

// Words is what the page says of o for the source titled title; done is
// true for the one that worked. An outcome it doesn't know says nothing.
func Words(o Outcome, title, more string) (text string, done bool) {
	switch o {
	case Saved:
		return title + " can read the documents you picked now. Tick below which repositories may use them, then press Save.", true
	case NonePicked:
		return "Nothing changed: no document was picked. Press " + more + " to pick some.", false
	case Cancelled:
		return "It was cancelled, so nothing changed.", false
	case Refused:
		return "The sign-in was refused, so nothing changed. Try again, or ask whoever runs this server to check its sign-in app.", false
	case Expired:
		return "That took longer than 10 minutes, or was started in another browser. Nothing changed. Try again.", false
	case NotAllowed:
		return "Only an admin of this workspace can connect " + title + ". Nothing changed.", false
	case Failed:
		return "Nothing was saved: Mergepace couldn't save the connection just now. Try again in a minute.", false
	}
	return "", false
}

// pending is the sign-in in progress, kept in the signed cookie.
type pending struct {
	Kind      string `json:"k"`
	Source    string `json:"s"`
	Workspace string `json:"w"`
	Person    int64  `json:"p"`
	State     string `json:"st"`
	Verifier  string `json:"v"`
	Replace   bool   `json:"r,omitempty"`
}

const pendingKind = "docs-sign-in"

// Handler connects doc sources by signing in. A nil one connects nothing.
type Handler struct {
	Apps     []App
	Sessions Sessions
	// Save saves what was picked into the workspace's connection, after
	// checking again, with r's session, that the person may change its
	// connections; its answer is Saved, NotAllowed or Failed.
	Save func(ctx context.Context, r *http.Request, p Picked) Outcome
	// Done answers the way back: the workspace's Documents with what it
	// came to (workspace "" when it isn't known).
	Done func(w http.ResponseWriter, r *http.Request, source, workspace string, o Outcome)
	Log  *slog.Logger
}

// App is the sign-in of the source named name; ok is false when this server
// has none, and then no button is shown.
func (h *Handler) App(name string) (App, bool) {
	if h == nil {
		return App{}, false
	}
	i := slices.IndexFunc(h.Apps, func(a App) bool { return a.Spec.Name == name })
	if i < 0 {
		return App{}, false
	}
	return h.Apps[i], true
}

// person is who r's session is: its account's ID, 0 for none.
func (h *Handler) person(r *http.Request) int64 {
	if u := h.Sessions.Account(r); u != nil {
		return u.ID
	}
	return 0
}

// Start sends the person to source's sign-in, to come back to workspace (its
// slug). The caller has checked that they may change its connections; the
// way back checks it again. An error is in plain words, and nothing was
// sent: answer it on the page.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request, source, workspace string) error {
	return h.StartReplacing(w, r, source, workspace, false)
}

// StartReplacing is Start for a person who said yes, on the page, to
// replacing the key the connection has: the way back hands that yes to Save,
// which replaces the key only once the new sign-in is saved.
func (h *Handler) StartReplacing(w http.ResponseWriter, r *http.Request, source, workspace string, replace bool) error {
	app, ok := h.App(source)
	if !ok {
		return errors.New("This server has no sign-in for that source. Reload the page.")
	}
	who := h.person(r)
	if who == 0 || workspace == "" {
		return errors.New("Sign in first, then try again.")
	}
	p := pending{Kind: pendingKind, Source: source, Workspace: workspace, Person: who,
		State: oauthclient.NewState(), Verifier: oauthclient.NewVerifier(), Replace: replace}
	link, err := app.authURL(p.State, p.Verifier)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	if err := h.Sessions.SetPending(w, r, b); err != nil {
		return errors.New("Mergepace couldn't start the sign-in. Try again.")
	}
	http.Redirect(w, r, link, http.StatusSeeOther)
	return nil
}

// signInFor bounds the calls of one way back: the code's exchange and the
// read of the account.
const signInFor = 20 * time.Second

// Back is BackPath: it takes the sign-in in progress (once, whatever comes
// next), and with its state, from the same person, trades the code for
// tokens, reads what was picked and the account, and has Save keep them.
// Anything else saves nothing. The service's own words are never shown.
func (h *Handler) Back(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	source := r.PathValue("source")
	raw, _, ok := h.Sessions.TakePending(w, r)
	var p pending
	if !ok || json.Unmarshal(raw, &p) != nil || p.Kind != pendingKind {
		h.Done(w, r, source, "", Expired)
		return
	}
	q := r.URL.Query()
	app, known := h.App(source)
	switch {
	case !known || p.Source != source || p.State == "" || p.Person == 0 || p.Person != h.person(r) ||
		subtle.ConstantTimeCompare([]byte(p.State), []byte(q.Get("state"))) != 1:
		h.Done(w, r, source, p.Workspace, Expired)
		return
	case q.Get("error") == "access_denied":
		h.Done(w, r, source, p.Workspace, Cancelled)
		return
	case q.Get("error") != "":
		h.Done(w, r, source, p.Workspace, Refused)
		return
	}
	entries := picked(app, q)
	if len(entries) == 0 {
		h.Done(w, r, source, p.Workspace, NonePicked)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signInFor)
	defer cancel()
	tok, err := app.Flow.Exchange(ctx, q.Get("code"), p.Verifier)
	if err != nil {
		h.warn("the code wasn't taken", source, err)
		h.Done(w, r, source, p.Workspace, Refused)
		return
	}
	account, err := app.Spec.SignIn.Who(ctx, app.Flow.Client, tok.Access)
	if err != nil {
		h.warn("the account wasn't read", source, err)
		h.Done(w, r, source, p.Workspace, Refused)
		return
	}
	h.Done(w, r, source, p.Workspace, h.Save(ctx, r, Picked{Source: source, Workspace: p.Workspace, Entries: entries, Replace: p.Replace,
		Tokens: integration.SignedInTokens{Access: tok.Access, Refresh: tok.Refresh, Expiry: tok.Expiry}, Account: account}))
}

// picked are the entries the way back lists that the scope option takes.
func picked(app App, q url.Values) []string {
	si := app.Spec.SignIn
	var check func(string) error
	for _, o := range app.Spec.Scope {
		if o.Key == si.ScopeKey {
			check = o.Validate
		}
	}
	var out []string
	for _, e := range si.Picked(q) {
		if e = strings.TrimSpace(e); e != "" && (check == nil || check(e) == nil) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// warn logs a step that failed: oauthclient's errors hold no token, code or
// secret.
func (h *Handler) warn(what, source string, err error) {
	if h.Log != nil {
		h.Log.Warn("connect a doc source: "+what, "source", source, "err", err)
	}
}

// Merge is the scope list saved with the entries picked added: every entry
// kept, the new ones after them, one per line.
func Merge(saved string, entries []string) string {
	var out []string
	for _, l := range append(strings.Split(saved, "\n"), entries...) {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// SignedBy is what a sign-in's secret records as who saved it: the person,
// and the account at the service it reads with (docconnect.SignedBy).
func SignedBy(login, account string) string { return docconnect.SignedBy(login, account) }

// AccountOf is the account a SignedBy line names, and who connected it; ok
// is false for any other line (docconnect.AccountOf).
func AccountOf(by string) (login, account string, ok bool) { return docconnect.AccountOf(by) }
