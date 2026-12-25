package hostsignin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

var clock = time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)

// sessions keeps one pending sign-in, as a browser's cookie would, and the
// sign-ins made.
type sessions struct {
	memoryOnly bool
	pending    []byte
	signed     []auth.AccountSignIn
	err        error
	account    *auth.User     // who is signed in
	proved     *auth.Identity // by a link
	rechecked  int64
}

func (s *sessions) Account(*http.Request) *auth.User { return s.account }

func (s *sessions) SessionHash(*http.Request) string { return "hash" }
func (s *sessions) Recheck(account int64)            { s.rechecked = account }

func (s *sessions) SetLinkProof(_ http.ResponseWriter, _ *http.Request, id auth.Identity) error {
	s.proved = &id
	return s.err
}

func (s *sessions) SetPending(_ http.ResponseWriter, _ *http.Request, p []byte) error {
	s.pending = p
	return nil
}

func (s *sessions) TakePending(http.ResponseWriter, *http.Request) ([]byte, time.Time, bool) {
	p := s.pending
	s.pending = nil
	return p, clock.Add(-time.Minute), p != nil
}

func (s *sessions) SignInAccountTo(_ http.ResponseWriter, _ *http.Request, a auth.AccountSignIn, next string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	s.signed = append(s.signed, a)
	return next, nil
}

func (s *sessions) CanSignOutEverywhere() bool { return !s.memoryOnly }

// site is a server offering sign-in with two hosts, whose token calls answer
// the token "tok" for the code "good". Problems are the answer's body.
type site struct {
	*sessions
	h   *Handler
	mux *http.ServeMux
	who func(token string) (oauthclient.Identity, error)
}

func newSite(t *testing.T) *site {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.PostFormValue("code") != "good" || r.PostFormValue("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		io.WriteString(w, `{"access_token":"tok","token_type":"Bearer"}`)
	}))
	t.Cleanup(srv.Close)
	s := &site{sessions: &sessions{}, who: func(string) (oauthclient.Identity, error) {
		return oauthclient.Identity{ID: "77", Login: "ana"}, nil
	}}
	host := func(id, title string) Host {
		return Host{ID: id, Title: title, URL: "https://" + id,
			Identity: func(_ context.Context, token string) (oauthclient.Identity, error) { return s.who(token) },
			Flow: oauthclient.Config{AuthorizeURL: "https://example.com/authorize", TokenURL: srv.URL + "/token", ClientID: "app",
				ClientSecret: func(context.Context) (string, error) { return "s3cret", nil }, RedirectURL: "https://mergepace.example" + CallbackPath(id),
				Client: &integration.Client{Name: "test", Title: title, Retries: -1,
					HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Client().Transport}}}}
	}
	s.h = &Handler{Hosts: []Host{host("forge.example", "Forge"), host("other.example", "Other")}, Sessions: s.sessions,
		Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return clock },
		Problem: func(w http.ResponseWriter, _ *http.Request, code int, next, problem string) {
			w.WriteHeader(code)
			io.WriteString(w, next+"|"+problem)
		},
		LinkProblem: func(w http.ResponseWriter, _ *http.Request, code int, problem string) {
			w.WriteHeader(code)
			io.WriteString(w, "account page|"+problem)
		}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET "+StartPath, s.h.Start)
	s.mux.HandleFunc("GET "+FinishPath, s.h.Finish)
	return s
}

func (s *site) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// start starts a sign-in with id and returns its state.
func (s *site) start(t *testing.T, id, next string) string {
	t.Helper()
	w := s.get("/login/host/" + id + "?next=" + url.QueryEscape(next))
	to, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther || to.Host != "example.com" || to.Query().Get("state") == "" {
		t.Fatalf("start: %d %s", w.Code, w.Header().Get("Location"))
	}
	if got := to.Query().Get("redirect_uri"); got != "https://mergepace.example/auth/host/"+id+"/callback" {
		t.Fatalf("return address %q", got)
	}
	return to.Query().Get("state")
}

func TestSignIn(t *testing.T) {
	t.Parallel()

	s := newSite(t)
	state := s.start(t, "forge.example", "/connect")
	w := s.get("/auth/host/forge.example/callback?code=good&state=" + state)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/connect" || len(s.signed) != 1 {
		t.Fatalf("%d %s %q, signed in %d times", w.Code, w.Header().Get("Location"), w.Body, len(s.signed))
	}
	got := s.signed[0]
	if want := (auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77", Display: "ana"}); got.Identity != want {
		t.Errorf("identity %+v, want %+v", got.Identity, want)
	}
	// It vouches for no organization, so it carries no grant and no role.
	if si := got.SignIn; si.Provider != "forge.example" || si.Org.Kind != 0 || si.Org.ID != "" || len(si.Groups) != 0 || !si.At.Equal(clock) {
		t.Errorf("sign-in %+v", si)
	}
	if !got.Started.Equal(clock.Add(-time.Minute)) {
		t.Errorf("started %v: signing out everywhere must end a sign-in in progress", got.Started)
	}
	// Its token is kept with the session, to read what they may do there.
	if want := hosttoken.Encode(oauthclient.Token{Access: "tok"}); got.HostToken != want {
		t.Errorf("kept %q, want %q", got.HostToken, want)
	}
	// Used once.
	if w := s.get("/auth/host/forge.example/callback?code=good&state=" + state); w.Code != http.StatusBadRequest || len(s.signed) != 1 {
		t.Errorf("a second return: %d, signed in %d times", w.Code, len(s.signed))
	}
}

func TestSignInRefused(t *testing.T) {
	t.Parallel()

	again := "This sign-in has expired or was started in another browser. Sign in with Forge again."
	failed := "/connect|Mergepace couldn't sign you in with Forge."
	for name, c := range map[string]struct {
		change func(s *site)
		path   string // with STATE for the sign-in's state
		code   int
		body   string
	}{
		"no sign-in started here": {func(s *site) { s.pending = nil }, "forge.example/callback?code=good&state=STATE", http.StatusBadRequest, "|" + again},
		"another state":           {nil, "forge.example/callback?code=good&state=other", http.StatusBadRequest, "|" + again},
		"no state":                {nil, "forge.example/callback?code=good", http.StatusBadRequest, "|" + again},
		"started for another host": {nil, "other.example/callback?code=good&state=STATE", http.StatusBadRequest,
			"|This sign-in has expired or was started in another browser. Sign in with Other again."},
		"a company's sign-in": {func(s *site) { s.pending = []byte(`{"o":"org","p":"p","s":"x"}`) }, "forge.example/callback?code=good&state=x", http.StatusBadRequest, "|" + again},
		"a host not listed":   {nil, "gone.example/callback?code=good&state=STATE", http.StatusNotFound, "404 page not found\n"},
		"cancelled": {nil, "forge.example/callback?error=access_denied&error_description=OUTSIDE+TEXT&state=STATE", http.StatusForbidden,
			"/connect|The sign-in was cancelled on Forge. Try again."},
		"a wrong code": {nil, "forge.example/callback?code=bad&state=STATE", http.StatusBadGateway, failed},
		"no code":      {nil, "forge.example/callback?state=STATE", http.StatusBadGateway, failed},
		"an identity it can't read": {func(s *site) {
			s.who = func(string) (oauthclient.Identity, error) { return oauthclient.Identity{}, errors.New("down") }
		}, "forge.example/callback?code=good&state=STATE", http.StatusBadGateway, failed},
		"no stable ID": {func(s *site) {
			s.who = func(string) (oauthclient.Identity, error) { return oauthclient.Identity{Login: "ana"}, nil }
		}, "forge.example/callback?code=good&state=STATE", http.StatusBadGateway, failed},
		"a session that can't be saved": {func(s *site) { s.err = errors.New("Try again.") }, "forge.example/callback?code=good&state=STATE",
			http.StatusServiceUnavailable, "/connect|Try again."},
	} {
		s := newSite(t)
		state := s.start(t, "forge.example", "/connect")
		if c.change != nil {
			c.change(s)
		}
		w := s.get("/auth/host/" + strings.Replace(c.path, "STATE", state, 1))
		if w.Code != c.code || !strings.HasPrefix(w.Body.String(), c.body) || strings.Contains(w.Body.String(), "OUTSIDE") {
			t.Errorf("%s: %d %q, want %d %q", name, w.Code, w.Body, c.code, c.body)
		}
		if len(s.signed) != 0 {
			t.Errorf("%s: signed in", name)
		}
	}
}

func TestNextIsOneOfItsOwnPages(t *testing.T) {
	t.Parallel()

	s := newSite(t)
	state := s.start(t, "forge.example", "https://evil.example/")
	if w := s.get("/auth/host/forge.example/callback?code=good&state=" + state); w.Header().Get("Location") != "/" {
		t.Errorf("went to %q", w.Header().Get("Location"))
	}
}

func TestButtons(t *testing.T) {
	t.Parallel()

	s := newSite(t)
	got := s.h.Buttons("/a?b=c")
	if len(got) != 2 || got[0] != (Button{"Forge", "/login/host/forge.example?next=%2Fa%3Fb%3Dc"}) || got[1].Title != "Other" {
		t.Errorf("buttons %+v", got)
	}
	// Without a database to keep the session in, nothing is offered.
	s.memoryOnly = true
	if got := s.h.Buttons(""); got != nil {
		t.Errorf("buttons without a database: %+v", got)
	}
	if w := s.get("/login/host/forge.example"); w.Code != http.StatusNotFound {
		t.Errorf("start without a database: %d", w.Code)
	}
	if got := (*Handler)(nil).Buttons(""); got != nil {
		t.Errorf("buttons with no hosts: %+v", got)
	}
}

func TestSignedIn(t *testing.T) {
	t.Parallel()

	h := newSite(t).h
	with := func(id int64, providers ...string) *auth.User {
		u := &auth.User{ID: id, Session: &access.Session{}}
		for _, p := range providers {
			u.Session.SignIns = append(u.Session.SignIns, access.SignIn{Provider: p})
		}
		return u
	}
	for want, us := range map[string][]*auth.User{
		"Forge": {with(0, "forge.example")},
		"":      {nil, {}, with(0), with(7, "forge.example"), with(0, "p-company"), with(0, "forge.example", "p-company")},
	} {
		for _, u := range us {
			if got := h.SignedIn(u); got != want {
				t.Errorf("%+v: %q, want %q", u, got, want)
			}
		}
	}
}

func TestShown(t *testing.T) {
	t.Parallel()

	for login, want := range map[string]string{" ana ": "ana", "": "Someone on Forge", "a\xffb": "ab", strings.Repeat("é", 300): strings.Repeat("é", nameMax)} {
		if got := Shown(login, "Someone on Forge"); got != want {
			t.Errorf("%.20q: %.20q, want %.20q", login, got, want)
		}
	}
}

// A link's return proves who the person is on the host to the page that
// confirms it, and signs nobody in; what goes wrong is said on the account
// page.
func TestLink(t *testing.T) {
	t.Parallel()
	begin := func(t *testing.T, s *site) string {
		t.Helper()
		link, listed, problem := s.h.StartLink(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/account/link/host/forge.example", nil), "forge.example")
		to, err := url.Parse(link)
		if !listed || problem != "" || err != nil || to.Host != "example.com" {
			t.Fatalf("start: %q, %v, %q", link, listed, problem)
		}
		return "/auth/host/forge.example/callback?state=" + url.QueryEscape(to.Query().Get("state"))
	}
	s := newSite(t)
	s.account = &auth.User{AccountID: 4}
	w := s.get(begin(t, s) + "&code=good")
	want := auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77", Display: "ana"}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != auth.LinkPath || s.proved == nil || *s.proved != want {
		t.Errorf("back from the host: %d %s, proved %+v", w.Code, w.Header().Get("Location"), s.proved)
	}
	for name, c := range map[string]struct {
		query string
		out   bool // signed out meanwhile
		code  int
	}{
		"cancelled":  {"&error=access_denied", false, http.StatusForbidden},
		"a bad code": {"&code=bad", false, http.StatusBadGateway},
		"signed out": {"&code=good", true, http.StatusBadRequest},
	} {
		s := newSite(t)
		back := begin(t, s)
		if !c.out {
			s.account = &auth.User{AccountID: 4}
		}
		if w := s.get(back + c.query); w.Code != c.code || !strings.HasPrefix(w.Body.String(), "account page|") || s.proved != nil {
			t.Errorf("%s: %d %s, proved %+v", name, w.Code, w.Body.String(), s.proved)
		}
		if len(s.signed) != 0 {
			t.Errorf("%s: signed in %+v", name, s.signed)
		}
	}
	if len(s.signed) != 0 {
		t.Errorf("a link signed in %+v", s.signed)
	}
	if _, listed, _ := s.h.StartLink(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), "gone.example"); listed {
		t.Error("a host that isn't listed can be linked")
	}
}

// A sign-in linked to the account a browser uses with the main host is kept
// beside that session; any other replaces it.
func TestKeptWithTheSession(t *testing.T) {
	t.Parallel()
	main := &auth.User{ID: 1, Login: "octo", AccountID: 4}
	for name, c := range map[string]struct {
		who    *auth.User
		linked bool
		err    error
		code   int
		kept   bool // else signed in anew, unless err
	}{
		"linked":                    {who: main, linked: true, code: http.StatusSeeOther, kept: true},
		"not linked":                {who: main, code: http.StatusSeeOther},
		"signed out":                {linked: true, code: http.StatusSeeOther},
		"signed in with a host too": {who: &auth.User{AccountID: 4}, linked: true, code: http.StatusSeeOther},
		"the database is away":      {who: main, err: errors.New("away"), code: http.StatusServiceUnavailable},
	} {
		s := newSite(t)
		s.account = c.who
		var got auth.AccountSignIn
		s.h.Keep = func(_ context.Context, session string, account int64, a auth.AccountSignIn) (bool, error) {
			if session != "hash" || account != 4 {
				t.Errorf("%s: kept with %s of %d", name, session, account)
			}
			got = a
			return c.linked, c.err
		}
		w := s.get("/auth/host/forge.example/callback?code=good&state=" + url.QueryEscape(s.start(t, "forge.example", "/next")))
		if w.Code != c.code || c.code == http.StatusSeeOther && w.Header().Get("Location") != "/next" {
			t.Errorf("%s: %d %s", name, w.Code, w.Header().Get("Location"))
		}
		if anew := len(s.signed) == 1; anew != (!c.kept && c.err == nil) {
			t.Errorf("%s: signed in anew %v", name, anew)
		}
		if c.kept && (got.Identity.Subject != "77" || got.HostToken == "" || s.rechecked != 4) {
			t.Errorf("%s: kept %+v, rechecked %d", name, got.Identity, s.rechecked)
		}
	}
}
