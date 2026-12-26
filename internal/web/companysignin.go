package web

// "Sign in with your company" (#5328, part 4 of #982; docs/design/access,
// "Screens", "1. Who are you?" and "Sessions"): on the Sign in page,
// under Sign in with GitHub, a person types their organization's name on
// Mergepace and goes to that organization's own sign-in (its saved
// provider, store.CompanySignIn). When they come back, their account is
// found by the identity the provider verified (its provider config,
// tenant or issuer, and stable subject; never an email) or made, and the
// browser gets a session with no GitHub sign-in (auth.SignInAccount): it
// carries grants at that organization only, and no code host role.
//
// The sign-in in progress (the provider's state, PKCE verifier and nonce,
// the organization and where to go next) lives in a signed cookie bound
// to this browser's session for 10 minutes (auth.SetPending). The
// provider's client secret is opened only for the code exchange. Nothing
// here logs a secret, a code or a token; the provider's own text is never
// shown.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/groupconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/store"
)

// CompanySignInStore finds organizations' own sign-ins (store.DB).
type CompanySignInStore interface {
	CompanySignInByName(ctx context.Context, name string) (store.CompanySignIn, bool, error)
	CompanySignInOf(ctx context.Context, orgID string) (store.CompanySignIn, bool, error)
}

// Company sign-in's addresses and limits.
const (
	companyCallbackPath = "/auth/company/callback"
	// companyNameMax bounds the organization name typed.
	companyNameMax = 100
	// companyProvidersMax bounds the providers kept (each keeps its
	// discovery document and keys).
	companyProvidersMax = 64
	// companyTimeout bounds one sign-in step's calls to the provider.
	companyTimeout = 20 * time.Second
)

// Company sign-in's sentences.
const (
	msgCompanyName      = "Type your workspace's name on Mergepace, for example fabrikam."
	msgCompanyNone      = "%s has no company sign-in on Mergepace. Check the name, or sign in with GitHub."
	msgCompanyOff       = "Company sign-in isn't available on this server. Sign in with GitHub."
	msgCompanyLookup    = "Mergepace can't look up your workspace just now. Try again in a minute, or sign in with GitHub."
	msgCompanyUnset     = "%s's company sign-in isn't set up completely. Ask an Owner of %s to finish it, or sign in with GitHub."
	msgCompanyExpired   = "This sign-in has expired or was started in another browser. Sign in with your company again."
	msgCompanyCancelled = "The sign-in was cancelled at your company's sign-in page. Try again, or sign in with GitHub."
	msgCompanyChanged   = "Your workspace's company sign-in changed while you were signing in. Sign in with your company again."
)

// MoreSignIns are the ways to sign in besides GitHub's.
type MoreSignIns struct {
	// Company is the provider adapter organizations' own sign-ins use: with
	// it, CompanySignIns and Auth, the Sign in page offers "Sign in with
	// your company". Nil: it doesn't.
	Company *oidc.Kind
	// CompanySync: whoever runs this server lets companies keep their people
	// in sync (MERGEPACE_COMPANY_SYNC, internal/scim). Off, nothing about it
	// shows and no call of a company is answered.
	CompanySync bool
	// Hosts signs in with the code hosts the server's file lists besides
	// GitHub; nil: there are none.
	Hosts *hostsignin.Handler
	// Groups connects the groups of those hosts that need it; nil: none.
	Groups *groupconnect.Handler
	// Hooks is Groups' keeper of their repositories' webhooks once it has the
	// database; nil: there is none.
	Hooks *hosthooks.Keeper
	// Repos reads the repositories of those groups, for the router and the
	// files; nil: there are none.
	Repos *hostsource.Sources
}

// connectGroupWait is how long Connect a group's part waits for the host's
// list (through pageWait): the page's frame is shown before it, at once.
const connectGroupWait = 10 * time.Second

// companyAvailable is whether the Sign in page offers "Sign in with your
// company": with GitHub sign-in, sessions kept in the database (a
// company sign-in's session is never kept only in memory), the
// organizations' sign-ins and the provider adapter.
func (s *Server) companyAvailable() bool {
	return s.Auth != nil && s.Auth.CanSignOutEverywhere() && s.CompanySignIns != nil && s.MoreSignIns.Company != nil
}

// companyIdP is an organization's sign-in provider as the sign-in uses it
// (*oidc.Provider; a fake in tests).
type companyIdP interface {
	SignInLink(ctx context.Context, pending oidc.Pending) (string, error)
	Finish(ctx context.Context, pending oidc.Pending, state, code string) (oidc.Identity, error)
}

// companyIdPOf is the provider of organization sign-in c:
// s.companyIdPFor when set (tests), else companyProvider.
func (s *Server) companyIdPOf(c store.CompanySignIn) (companyIdP, error) {
	if s.companyIdPFor != nil {
		return s.companyIdPFor(c)
	}
	return s.companyProvider(c)
}

// companyPending is a company sign-in in progress, as its cookie keeps it.
type companyPending struct {
	Org      string `json:"o"`
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Next     string `json:"x,omitempty"`
	// Link: the sign-in links the identity to the account signed in on
	// this browser ("Link another" on the account page, #5331) instead of
	// signing in: it comes back to the confirmation page.
	Link bool `json:"l,omitempty"`
}

func (p companyPending) oidc() oidc.Pending {
	return oidc.Pending{State: p.State, Verifier: p.Verifier, Nonce: p.Nonce}
}

// companyStart is "Sign in with your company": it finds the organization
// typed, then sends the browser to its sign-in. An organization that
// doesn't exist and one without company sign-in get the same answer.
func (s *Server) companyStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form is too large. Reload the page and try again.", http.StatusRequestEntityTooLarge)
		return
	}
	next := r.PostForm.Get("next")
	if !auth.SafeNext(next) {
		next = ""
	}
	name := strings.TrimSpace(r.PostForm.Get("org"))
	if problem, code := s.companyGo(w, r, name, companyPending{Next: next}); problem != "" {
		d := signinData{Next: next, CompanyOrg: name, CompanyOpen: true, CompanyProblem: problem}
		if code == http.StatusBadRequest {
			d.CompanyOrg = ""
		}
		s.renderSignin(w, r, code, d)
	}
}

// companyGo finds the organization named name and sends the browser to
// its own sign-in, keeping p (with the organization, its provider and
// the sign-in's one-time values added) in the pending cookie bound to
// this browser's session. When it can't, it sends nothing and says why,
// with the status to answer: an organization that doesn't exist and one
// without company sign-in get the same answer.
func (s *Server) companyGo(w http.ResponseWriter, r *http.Request, name string, p companyPending) (problem string, code int) {
	if !s.companyAvailable() {
		return msgCompanyOff, http.StatusNotFound
	}
	if name == "" || len(name) > companyNameMax || !utf8.ValidString(name) {
		return msgCompanyName, http.StatusBadRequest
	}
	ctx, cancel := context.WithTimeout(r.Context(), companyTimeout)
	defer cancel()
	c, ok, err := s.CompanySignIns.CompanySignInByName(ctx, name)
	switch {
	case err != nil:
		s.Log.Warn("company sign-in: couldn't read the organization's sign-in", "err", err)
		w.Header().Set("Retry-After", "60")
		return msgCompanyLookup, http.StatusServiceUnavailable
	case !ok:
		return fmt.Sprintf(msgCompanyNone, name), http.StatusNotFound
	}
	provider, err := s.companyIdPOf(c)
	if err != nil {
		return fmt.Sprintf(msgCompanyUnset, c.OrgName, c.OrgName), http.StatusConflict
	}
	pending := oidc.NewPending()
	link, err := provider.SignInLink(ctx, pending)
	if err != nil {
		// The adapter's errors are plain words with no secret and none of
		// the provider's own text.
		return err.Error() + " Or sign in with GitHub.", http.StatusBadGateway
	}
	p.Org, p.Provider, p.State, p.Verifier, p.Nonce = c.Org, c.Provider, pending.State, pending.Verifier, pending.Nonce
	payload, err := json.Marshal(p)
	if err == nil {
		err = s.Auth.SetPending(w, r, payload)
	}
	if err != nil {
		s.Log.Warn("company sign-in: couldn't keep the sign-in in progress", "err", err)
		return auth.MsgCantSignIn, http.StatusInternalServerError
	}
	http.Redirect(w, r, link, http.StatusSeeOther)
	return "", 0
}

// companyFinish is where the organization's sign-in sends the browser
// back: it checks the sign-in this browser started, then signs the
// person in to the account of the identity the provider verified. A
// sign-in started by "Link another" (companyPending.Link) signs nobody
// in: it proves the identity for the account page's confirmation
// (auth.SetLinkProof), and its problems are said there.
func (s *Server) companyFinish(w http.ResponseWriter, r *http.Request) {
	raw, started, ok := s.Auth.TakePending(w, r)
	var p companyPending
	if !ok || json.Unmarshal(raw, &p) != nil || p.Org == "" || p.Provider == "" {
		s.renderSignin(w, r, http.StatusBadRequest, signinData{CompanyOpen: true, CompanyProblem: msgCompanyExpired})
		return
	}
	next := p.Next
	if !auth.SafeNext(next) {
		next = ""
	}
	d := signinData{Next: next, CompanyOpen: true}
	fail := func(code int, problem string) {
		if p.Link {
			s.accountAnswer(w, r, code, problem+msgNothingLinked)
			return
		}
		d.CompanyProblem = problem
		s.renderSignin(w, r, code, d)
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		fail(http.StatusForbidden, msgCompanyCancelled)
		return
	}
	if !s.companyAvailable() {
		fail(http.StatusNotFound, msgCompanyOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), companyTimeout)
	defer cancel()
	c, found, err := s.CompanySignIns.CompanySignInOf(ctx, p.Org)
	switch {
	case err != nil:
		s.Log.Warn("company sign-in: couldn't read the organization's sign-in", "err", err)
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, msgCompanyLookup)
		return
	case !found || c.Provider != p.Provider:
		// Removed or replaced since the sign-in began: the provider that
		// vouched isn't the organization's any more (fail closed).
		fail(http.StatusConflict, msgCompanyChanged)
		return
	}
	d.CompanyOrg = c.OrgName
	provider, err := s.companyIdPOf(c)
	if err != nil {
		fail(http.StatusConflict, fmt.Sprintf(msgCompanyUnset, c.OrgName, c.OrgName))
		return
	}
	id, err := provider.Finish(ctx, p.oidc(), q.Get("state"), q.Get("code"))
	if err != nil {
		fail(http.StatusForbidden, err.Error())
		return
	}
	// The identity is keyed by the provider config, the verified tenant
	// (or the issuer, for a sign-in that checks no tenants) and the
	// stable subject: never an email or a name.
	issuer := id.Tenant
	if issuer == "" {
		issuer = id.Issuer
	}
	identity := auth.Identity{Provider: c.Provider, Issuer: issuer, Subject: id.Subject, Display: hostsignin.Shown(id.Name, "Someone at "+c.OrgName)}
	if p.Link {
		if code, problem := hostsignin.ProveLink(s.Auth, w, r, identity); problem != "" {
			fail(code, problem)
		}
		return
	}
	var groups []string
	if id.Groups.Known {
		groups = id.Groups.IDs
	}
	if next == "" {
		next = "/"
	}
	to, err := s.Auth.SignInAccountTo(w, r, auth.AccountSignIn{
		Identity: identity,
		SignIn:   access.SignIn{Provider: c.Provider, Org: access.Org(c.Org, c.OrgName), Tenant: issuer, At: s.now(), Groups: groups},
		Started:  started,
	}, next)
	if err != nil {
		d.CompanyProblem = err.Error()
		s.renderSignin(w, r, http.StatusServiceUnavailable, d)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// companyProviders keeps one oidc.Provider per organization sign-in, so
// a sign-in reads the provider's discovery document and keys only when
// they are old: at most companyProvidersMax, one dropped when full. A
// sign-in saved again with other settings or another secret gets a new
// one.
type companyProviders struct {
	mu   sync.Mutex
	byID map[string]*oidc.Provider
}

// companyProvider is the provider for c's settings, its client secret
// opened (with s.Launch.Sealer, under its provider config ID) only when
// the code is exchanged.
func (s *Server) companyProvider(c store.CompanySignIn) (*oidc.Provider, error) {
	settings, err := oidc.SettingsFrom(c.Options)
	if err != nil {
		return nil, err
	}
	key := companyProviderKey(c)
	s.company.mu.Lock()
	defer s.company.mu.Unlock()
	if p := s.company.byID[key]; p != nil {
		return p, nil
	}
	sealed, providerID := c.SealedSecret, c.Provider
	secret := func(ctx context.Context) (string, error) {
		if s.Launch.Sealer == nil {
			return "", errors.New("Mergepace can't open this sign-in's client secret: whoever runs this server sets MERGEPACE_TOKEN_KEY.")
		}
		return s.Launch.Sealer.OpenContext(ctx, providerID, sealed)
	}
	p := s.MoreSignIns.Company.Provider(settings, secret, s.Auth.PublicURL()+companyCallbackPath)
	if s.company.byID == nil {
		s.company.byID = map[string]*oidc.Provider{}
	}
	if len(s.company.byID) >= companyProvidersMax {
		for k := range s.company.byID {
			delete(s.company.byID, k)
			break
		}
	}
	s.company.byID[key] = p
	return p, nil
}

// companyProviderKey names c's provider with its settings and sealed
// secret, so any change makes another.
func companyProviderKey(c store.CompanySignIn) string {
	keys := make([]string, 0, len(c.Options))
	for k := range c.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, part := range []string{c.Org, c.Provider, c.Kind} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(c.Options[k]))
		h.Write([]byte{0})
	}
	h.Write(c.SealedSecret)
	return hex.EncodeToString(h.Sum(nil))
}

// companySignedIn is the organization a session signed in only with a
// company came through ("" for none, or a session with GitHub).
func (s *Server) companySignedIn(r *http.Request) string {
	if s.Auth == nil {
		return ""
	}
	u := s.Auth.Account(r)
	if u == nil || u.ID > 0 || u.Session == nil {
		return ""
	}
	for _, si := range u.Session.SignIns {
		if si.Org.Name != "" {
			return si.Org.Name
		}
	}
	return ""
}
