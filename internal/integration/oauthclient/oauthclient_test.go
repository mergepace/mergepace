package oauthclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/pipetest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

type oneAddr struct{ a netip.Addr }

func (r oneAddr) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.a}, nil
}

var clock = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

const (
	appSecret = "app-secret-5f1c9e"
	appID     = "app-id-1"
	redirect  = "https://mergepace.example/auth/callback"
)

// served is one request the fake got.
type served struct {
	method, contentType, auth string
	form                      url.Values
}

// fake starts an OAuth token endpoint that answers with h and a Config
// whose TokenURL reaches it as https://example.com:<port>/oauth/token.
func fake(t *testing.T, h func(w http.ResponseWriter, form url.Values)) (*Config, func() []served) {
	t.Helper()
	return fakeReq(t, func(w http.ResponseWriter, _ *http.Request, form url.Values) { h(w, form) })
}

// fakeReq is fake with a handler that also sees the request's headers.
func fakeReq(t *testing.T, h func(w http.ResponseWriter, r *http.Request, form url.Values)) (*Config, func() []served) {
	t.Helper()
	var mu sync.Mutex
	var got []served
	srv := pipetest.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		mu.Lock()
		got = append(got, served{r.Method, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), form})
		mu.Unlock()
		if r.URL.Path != "/oauth/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h(w, r, form)
	}))
	c := &Config{
		AuthorizeURL: "https://example.com/oauth/authorize",
		TokenURL:     "https://example.com/oauth/token",
		ClientID:     appID,
		ClientSecret: func(context.Context) (string, error) { return appSecret, nil },
		Scopes:       []string{"read_api", "read_user"},
		RedirectURL:  redirect,
		Client: &integration.Client{Name: "test", Title: "The test host",
			Now:  func() time.Time { return clock },
			HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Transport()}},
	}
	return c, func() []served { mu.Lock(); defer mu.Unlock(); return append([]served(nil), got...) }
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func TestNewVerifierAndState(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, f := range []func() string{NewVerifier, NewState, NewNonce, NewVerifier, NewState, NewNonce} {
		v := f()
		if !validVerifier(v) || len(v) != 43 {
			t.Errorf("%q isn't a 43-character PKCE verifier", v)
		}
		if seen[v] {
			t.Errorf("%q came twice", v)
		}
		seen[v] = true
	}
}

func TestAuthURL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := fake(t, nil)
		c.AuthorizeURL = "https://example.com/oauth/authorize?keep=1"
		state, verifier := NewState(), NewVerifier()
		raw, err := c.AuthURL(state, verifier)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(raw)
		if u.Scheme != "https" || u.Host != "example.com" || u.Path != "/oauth/authorize" {
			t.Errorf("address %s, want the authorize page", raw)
		}
		sum := sha256.Sum256([]byte(verifier))
		want := map[string]string{
			"keep": "1", "response_type": "code", "client_id": appID, "redirect_uri": redirect,
			"scope": "read_api read_user", "state": state,
			"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256",
		}
		q := u.Query()
		for k, v := range want {
			if q.Get(k) != v {
				t.Errorf("%s = %q, want %q", k, q.Get(k), v)
			}
		}
		if strings.Contains(raw, verifier) {
			t.Error("the authorize address holds the verifier itself")
		}
		if q.Has("client_secret") || strings.Contains(raw, appSecret) {
			t.Error("the authorize address holds the app's secret")
		}
		if q.Has("nonce") {
			t.Error("AuthURL sent a nonce it wasn't given")
		}

		// With a nonce (an OpenID Connect sign-in), it is sent as it is; a
		// nonce already in the page's address is replaced or dropped.
		nonce := NewNonce()
		withNonce := *c
		withNonce.AuthorizeURL = "https://example.com/oauth/authorize?nonce=planted"
		raw, err = withNonce.AuthURLNonce(state, verifier, nonce)
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := url.Parse(raw); u.Query()["nonce"] == nil || len(u.Query()["nonce"]) != 1 || u.Query().Get("nonce") != nonce || u.Query().Get("state") != state {
			t.Errorf("with a nonce: %s", raw)
		}
		if raw, err := withNonce.AuthURLNonce(state, verifier, ""); err != nil || strings.Contains(raw, "nonce=") {
			t.Errorf("no nonce: %s, %v; want no nonce parameter", raw, err)
		}
		for name, bad := range map[string]string{"short": "abc", "long": strings.Repeat("a", 513), "bad letter": strings.Repeat("a", 20) + "&x=1"} {
			if got, err := c.AuthURLNonce(state, verifier, bad); err == nil || got != "" {
				t.Errorf("%s nonce: %q, %v; want refused", name, got, err)
			}
		}

		// A loopback http:// return address is allowed (a server on one's own
		// computer).
		local := *c
		local.RedirectURL = "http://127.0.0.1:8080/auth/callback"
		if _, err := local.AuthURL(state, verifier); err != nil {
			t.Errorf("loopback return address: %v", err)
		}

		// Refused, fail closed.
		for name, f := range map[string]func(c *Config) (string, string){
			"http authorize page": func(c *Config) (string, string) { c.AuthorizeURL = "http://example.com/a"; return state, verifier },
			"no client ID":        func(c *Config) (string, string) { c.ClientID = ""; return state, verifier },
			"http return address": func(c *Config) (string, string) {
				c.RedirectURL = "http://mergepace.example/cb"
				return state, verifier
			},
			"relative return address":  func(c *Config) (string, string) { c.RedirectURL = "/cb"; return state, verifier },
			"short state":              func(c *Config) (string, string) { return "abc", verifier },
			"short verifier":           func(c *Config) (string, string) { return state, "abc" },
			"verifier with bad letter": func(c *Config) (string, string) { return state, strings.Repeat("a", 42) + "+" },
		} {
			cc := *c
			s, v := f(&cc)
			if got, err := cc.AuthURL(s, v); err == nil || got != "" {
				t.Errorf("%s: %q, %v; want refused", name, got, err)
			}
		}
	})
}

func TestExchange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, got := fake(t, func(w http.ResponseWriter, form url.Values) {
			writeJSON(w, 200, `{"access_token":"at-1","token_type":"Bearer","refresh_token":"rt-1","expires_in":7200,"scope":"read_api"}`)
		})
		verifier := NewVerifier()
		tok, err := c.Exchange(context.Background(), "the-code", verifier)
		if err != nil {
			t.Fatal(err)
		}
		if tok.Access != "at-1" || tok.Refresh != "rt-1" || !tok.Expiry.Equal(clock.Add(2*time.Hour)) || tok.IDToken != "" {
			t.Errorf("token %q %q %v %q", tok.Access, tok.Refresh, tok.Expiry, tok.IDToken)
		}
		reqs := got()
		if len(reqs) != 1 {
			t.Fatalf("%d requests, want 1", len(reqs))
		}
		r := reqs[0]
		if r.method != http.MethodPost || r.contentType != "application/x-www-form-urlencoded" {
			t.Errorf("sent %s %s", r.method, r.contentType)
		}
		for k, v := range map[string]string{
			"grant_type": "authorization_code", "code": "the-code", "code_verifier": verifier,
			"client_id": appID, "client_secret": appSecret, "redirect_uri": redirect,
		} {
			if r.form.Get(k) != v {
				t.Errorf("sent %s = %q, want %q", k, r.form.Get(k), v)
			}
		}

		// An app with no secret (PKCE alone) sends none.
		pub := *c
		pub.ClientSecret = nil
		if _, err := pub.Exchange(context.Background(), "code-2", verifier); err != nil {
			t.Fatal(err)
		}
		if r := got()[1]; r.form.Has("client_secret") {
			t.Error("an app with no secret sent client_secret")
		}

		// Refused before anything is sent.
		before := len(got())
		if _, err := c.Exchange(context.Background(), "", verifier); !errors.Is(err, ErrSignInAgain) {
			t.Errorf("no code: %v, want ErrSignInAgain", err)
		}
		if _, err := c.Exchange(context.Background(), "the-code", "short"); err == nil {
			t.Error("a bad verifier was sent")
		}
		noClient := *c
		noClient.Client = nil
		if _, err := noClient.Exchange(context.Background(), "the-code", verifier); err == nil {
			t.Error("no client: no error")
		}
		httpToken := *c
		httpToken.TokenURL = strings.Replace(c.TokenURL, "https://", "http://", 1)
		if _, err := httpToken.Exchange(context.Background(), "the-code", verifier); err == nil {
			t.Error("an http:// token address was used")
		}
		if n := len(got()); n != before {
			t.Errorf("%d requests sent for refused calls", n-before)
		}
	})
}

func TestExchangeIDToken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// An OpenID Connect service sends an ID token with the access token:
		// it is kept as it came, for the identity adapter to check.
		c, _ := fake(t, func(w http.ResponseWriter, form url.Values) {
			writeJSON(w, 200, `{"access_token":"at-1","token_type":"Bearer","id_token":"h.p.s","expires_in":3600}`)
		})
		tok, err := c.Exchange(context.Background(), "the-code", NewVerifier())
		if err != nil {
			t.Fatal(err)
		}
		if tok.IDToken != "h.p.s" || tok.Access != "at-1" {
			t.Errorf("token: ID token %q, access %q", tok.IDToken, tok.Access)
		}
	})
}

func TestRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var answer atomic.Value
		c, got := fake(t, func(w http.ResponseWriter, form url.Values) {
			writeJSON(w, 200, answer.Load().(string))
		})
		ctx := context.Background()

		// A rotating service's new pair is answered.
		c.RotatesRefresh = true
		answer.Store(`{"access_token":"at-2","token_type":"bearer","refresh_token":"rt-2","expires_in":"3600"}`)
		tok, err := c.Refresh(ctx, "rt-1")
		if err != nil || tok.Access != "at-2" || tok.Refresh != "rt-2" || !tok.Expiry.Equal(clock.Add(time.Hour)) {
			t.Fatalf("rotating refresh: %q %q %v, %v", tok.Access, tok.Refresh, tok.Expiry, err)
		}
		r := got()[0]
		for k, v := range map[string]string{"grant_type": "refresh_token", "refresh_token": "rt-1", "client_id": appID, "client_secret": appSecret} {
			if r.form.Get(k) != v {
				t.Errorf("sent %s = %q, want %q", k, r.form.Get(k), v)
			}
		}
		if r.form.Has("code_verifier") || r.form.Has("code") {
			t.Error("a refresh sent a code or a verifier")
		}

		// A rotating service that answers without a new refresh token, or with
		// the old one again, fails closed.
		for _, body := range []string{
			`{"access_token":"at-3","token_type":"bearer","expires_in":3600}`,
			`{"access_token":"at-3","token_type":"bearer","refresh_token":"rt-1"}`,
		} {
			answer.Store(body)
			tok, err := c.Refresh(ctx, "rt-1")
			if !errors.Is(err, ErrSignInAgain) || tok.Access != "" {
				t.Errorf("rotating refresh answered %s: token %q, err %v; want ErrSignInAgain and no token", body, tok.Access, err)
			}
		}

		// A service that doesn't rotate keeps the refresh token it was given.
		c.RotatesRefresh = false
		answer.Store(`{"access_token":"at-4","token_type":"Bearer"}`)
		tok, err = c.Refresh(ctx, "rt-1")
		if err != nil || tok.Access != "at-4" || tok.Refresh != "rt-1" || !tok.Expiry.IsZero() {
			t.Errorf("non-rotating refresh: %q %q %v, %v", tok.Access, tok.Refresh, tok.Expiry, err)
		}

		n := len(got())
		if _, err := c.Refresh(ctx, ""); !errors.Is(err, ErrSignInAgain) || len(got()) != n {
			t.Errorf("no refresh token: %v (sent %d)", err, len(got())-n)
		}
	})
}

// onlyStyle is a token endpoint that takes the app's credentials in one
// style only (basic true: HTTP Basic; false: the form body) and refuses
// the other as invalid_client.
func onlyStyle(basic bool, id, secret string) func(http.ResponseWriter, *http.Request, url.Values) {
	return func(w http.ResponseWriter, r *http.Request, form url.Values) {
		u, p, hasBasic := r.BasicAuth()
		inBody := form.Has("client_id") || form.Has("client_secret")
		var ok bool
		if basic {
			uid, _ := url.QueryUnescape(u)
			pw, _ := url.QueryUnescape(p)
			ok = hasBasic && !inBody && uid == id && pw == secret
		} else {
			ok = !hasBasic && r.Header.Get("Authorization") == "" &&
				form.Get("client_id") == id && form.Get("client_secret") == secret
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, `{"error":"invalid_client"}`)
			return
		}
		writeJSON(w, 200, `{"access_token":"at","token_type":"bearer","refresh_token":"rt-new"}`)
	}
}

// With ClientAuth AuthBasic, the exchange and the refresh send the app's
// ID and secret as HTTP Basic and neither in the body; the default sends
// them in the body as before. Each fake takes one style only.
func TestClientAuth(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// A secret and an ID with characters that RFC 6749 form-encodes first.
		const id, secret = "app id:1", "s3cret+/:=" + appSecret
		ctx := context.Background()
		for _, tc := range []struct {
			name       string
			auth       ClientAuth
			fakeBasic  bool
			wantWorked bool
		}{
			{"basic to a basic host", AuthBasic, true, true},
			{"default to a body host", AuthInBody, false, true},
			{"basic to a body host", AuthBasic, false, false},
			{"default to a basic host", AuthInBody, true, false},
		} {
			c, got := fakeReq(t, onlyStyle(tc.fakeBasic, id, secret))
			c.ClientID, c.ClientAuth, c.RotatesRefresh = id, tc.auth, true
			c.ClientSecret = func(context.Context) (string, error) { return secret, nil }
			for call, f := range map[string]func() (Token, error){
				"exchange": func() (Token, error) { return c.Exchange(ctx, "code", NewVerifier()) },
				"refresh":  func() (Token, error) { return c.Refresh(ctx, "rt-old") },
			} {
				tok, err := f()
				if worked := err == nil && tok.Access == "at"; worked != tc.wantWorked {
					t.Errorf("%s, %s: worked %v (%v), want %v", tc.name, call, worked, err, tc.wantWorked)
				}
				if err != nil {
					basic := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id) + ":" + url.QueryEscape(secret)))
					for _, s := range []string{secret, appSecret, basic} {
						if strings.Contains(fmt.Sprintf("%v %+v", err, err), s) {
							t.Errorf("%s, %s: the error holds the secret: %v", tc.name, call, err)
						}
					}
				}
			}
			for _, r := range got() {
				if tc.auth == AuthBasic {
					if !strings.HasPrefix(r.auth, "Basic ") || r.form.Has("client_secret") || r.form.Has("client_id") {
						t.Errorf("%s: sent auth %q and form %v, want Basic and no credentials in the body", tc.name, r.auth, r.form)
					}
				} else if r.auth != "" || r.form.Get("client_secret") != secret {
					t.Errorf("%s: the default sent auth %q and client_secret %q", tc.name, r.auth, r.form.Get("client_secret"))
				}
			}
		}

		// Basic for an app with no secret (PKCE alone): nothing to send as
		// Basic, so the ID goes in the body and no header is sent.
		c, got := fakeReq(t, func(w http.ResponseWriter, r *http.Request, form url.Values) {
			writeJSON(w, 200, `{"access_token":"at","token_type":"bearer"}`)
		})
		c.ClientAuth, c.ClientSecret = AuthBasic, nil
		if _, err := c.Exchange(ctx, "code", NewVerifier()); err != nil {
			t.Fatal(err)
		}
		if r := got()[0]; r.auth != "" || r.form.Get("client_id") != appID || r.form.Has("client_secret") {
			t.Errorf("no secret with Basic: sent auth %q, form %v", r.auth, r.form)
		}

		// An unknown style fails closed: nothing is sent.
		c.ClientAuth = ClientAuth(7)
		c.ClientSecret = func(context.Context) (string, error) { return appSecret, nil }
		n := len(got())
		if _, err := c.Refresh(ctx, "rt-1"); err == nil || strings.Contains(err.Error(), appSecret) {
			t.Errorf("unknown style: %v, want an error without the secret", err)
		}
		if len(got()) != n {
			t.Error("an unknown style still sent the token call")
		}
	})
}

// A token call is a POST sent once, even after a 503: a code or a
// rotating refresh token works only once.
func TestTokenCallSentOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, got := fake(t, func(w http.ResponseWriter, form url.Values) {
			writeJSON(w, http.StatusServiceUnavailable, `{}`)
		})
		if _, err := c.Refresh(context.Background(), "rt-1"); err == nil {
			t.Fatal("a 503 gave no error")
		}
		if n := len(got()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
}

// Each token call has a 10-second limit, and a caller's sooner deadline is
// kept.
func TestTokenCallLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _ := fake(t, func(w http.ResponseWriter, form url.Values) {
			writeJSON(w, 200, `{"access_token":"at","token_type":"bearer","refresh_token":"rt-2"}`)
		})
		var left time.Duration
		var had bool
		c.called = func(ctx context.Context) {
			dl, ok := ctx.Deadline()
			had, left = ok, time.Until(dl)
		}
		long, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		for name, ctx := range map[string]context.Context{"no deadline": context.Background(), "an hour": long} {
			if _, err := c.Refresh(ctx, "rt-1"); err != nil {
				t.Fatal(err)
			}
			if !had || left > TokenTimeout || left <= 0 {
				t.Errorf("%s: the token call's deadline is %v away (set %v), want at most %v", name, left, had, TokenTimeout)
			}
			if _, err := c.Exchange(ctx, "code", NewVerifier()); err != nil {
				t.Fatal(err)
			}
			if !had || left > TokenTimeout || left <= 0 {
				t.Errorf("%s: the exchange's deadline is %v away (set %v), want at most %v", name, left, had, TokenTimeout)
			}
		}
		// Sooner than TokenTimeout, yet long enough that a busy -race runner
		// doesn't time the call out before it is answered.
		const soon = TokenTimeout - time.Second
		short, cancel2 := context.WithTimeout(context.Background(), soon)
		defer cancel2()
		if _, err := c.Refresh(short, "rt-1"); err != nil {
			t.Fatal(err)
		}
		if left > soon {
			t.Errorf("a caller's %v deadline became %v", soon, left)
		}
		if TokenTimeout != 10*time.Second {
			t.Errorf("TokenTimeout is %v, want the design's 10 seconds", TokenTimeout)
		}
	})
}

// No error, and no way of printing a Token, holds a token, the code, the
// verifier, the app's secret or the service's own text, even when the
// service's answers carry them.
func TestNothingLeaks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const planted = "planted-secret-9d2"
		code, verifier, refresh := "code-7a1b3c", NewVerifier(), "rt-old-4e5f"
		answers := []struct {
			status int
			body   string
			again  bool
		}{
			{400, `{"error":"invalid_grant","error_description":"` + planted + ` ` + code + `"}`, true},
			{401, `{"error":"invalid_client","error_description":"` + planted + `"}`, false},
			{400, `{"error":"` + planted + `"}`, false},
			{400, `not json ` + planted, false},
			{200, `{"error":"invalid_scope","error_description":"` + planted + `"}`, false},
			{200, `{"access_token":"` + planted + `","token_type":"mac"}`, false},
			{200, `{"access_token":"` + planted + `"` + planted, false},
			{500, `{"access_token":"` + planted + `"}`, false},
			{403, planted, false},
		}
		for _, a := range answers {
			c, _ := fake(t, func(w http.ResponseWriter, form url.Values) { writeJSON(w, a.status, a.body) })
			c.RotatesRefresh = true
			for _, call := range []func() (Token, error){
				func() (Token, error) { return c.Exchange(context.Background(), code, verifier) },
				func() (Token, error) { return c.Refresh(context.Background(), refresh) },
			} {
				tok, err := call()
				if err == nil {
					t.Errorf("answer %d %s: no error", a.status, a.body)
					continue
				}
				if tok.Access != "" {
					t.Errorf("answer %d %s: a token came with the error", a.status, a.body)
				}
				if errors.Is(err, ErrSignInAgain) != a.again {
					t.Errorf("answer %d %s: ErrSignInAgain %v, want %v", a.status, a.body, !a.again, a.again)
				}
				seen := fmt.Sprintf("%v | %+v | %s", err, err, err.Error())
				for _, s := range []string{planted, code, verifier, refresh, appSecret} {
					if strings.Contains(seen, s) {
						t.Errorf("answer %d %s: the error holds %q: %s", a.status, a.body, s, seen)
					}
				}
			}
		}

		// A secret that can't be read: its cause isn't shown, nothing is sent.
		c, got := fake(t, func(w http.ResponseWriter, form url.Values) { writeJSON(w, 200, `{}`) })
		c.ClientSecret = func(context.Context) (string, error) { return "", errors.New("vault said " + planted) }
		if _, err := c.Exchange(context.Background(), code, verifier); err == nil || strings.Contains(err.Error(), planted) {
			t.Errorf("unreadable secret: %v", err)
		}
		if n := len(got()); n != 0 {
			t.Errorf("%d requests sent without the app's secret", n)
		}

		// Printing or logging a Token hides it.
		tok := Token{Access: planted + "a", Refresh: planted + "r", IDToken: planted + "i", Expiry: clock}
		var logs bytes.Buffer
		slog.New(slog.NewTextHandler(&logs, nil)).Info("token", "t", tok, "p", &tok)
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("token", "t", tok)
		shown := fmt.Sprintf("%v %+v %#v %s %q %v", tok, tok, tok, tok, tok, &tok) + fmt.Sprint(tok) + logs.String()
		if strings.Contains(shown, planted) {
			t.Errorf("a Token shows its tokens: %s", shown)
		}
	})
}

func TestIdentityCheck(t *testing.T) {
	t.Parallel()
	if err := (Identity{ID: "42", Login: "octo"}).Check(); err != nil {
		t.Error(err)
	}
	if err := (Identity{Login: "octo", Name: "Octo"}).Check(); err == nil {
		t.Error("an identity without its stable ID was accepted")
	}
}

// The conformance kit every integration passes, on an exchange.
func TestKit(t *testing.T) {
	t.Parallel()
	spec := integration.Spec{Name: "oauth_kit", Title: "The sign-in service", Area: integration.AreaCodeHost, Docs: "docs/integrations.md"}
	integrationtest.Run(t, spec, func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		f.Answer = func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"access_token":"at","token_type":"bearer","refresh_token":"rt"}`)
		}
		c := Config{
			AuthorizeURL: f.URL + "/oauth/authorize", TokenURL: f.URL + "/oauth/token?m=" + f.Marker,
			ClientID: appID, RedirectURL: redirect, Client: f.Client,
			ClientSecret: func(context.Context) (string, error) { return f.Secret, nil },
		}
		return func(ctx context.Context) (string, error) {
			_, err := c.Exchange(ctx, "code", NewVerifier())
			if err != nil {
				return "", err
			}
			return "Signed in.", nil
		}
	})
}
