package gitlab

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

const (
	signInToken   = "gloas-signin-access-9d2e"
	signInRefresh = "glrt-signin-refresh-4b7a"
	signInCode    = "code-from-gitlab-61c0"
	signInSecret  = "app-secret-a83f"
	signInReturn  = "https://mergepace.example/auth/gitlab/callback"
)

// signInServer is a GitLab server under the path /gl (a self-managed one
// can live under a path): /gl/api/v4/user answers user for signInToken,
// and /gl/oauth/token answers token. hits counts the calls.
func signInServer(t *testing.T, user func(w http.ResponseWriter), token func(w http.ResponseWriter, form url.Values)) (*Adapter, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/gl/api/v4/user":
			if r.Header.Get("Authorization") != "Bearer "+signInToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"message":"401 Unauthorized `+r.Header.Get("Authorization")+`"}`)
				return
			}
			user(w)
		case r.Method == http.MethodPost && r.URL.Path == "/gl/oauth/token" && token != nil:
			b, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(b))
			token(w, form)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	a, err := New(Config{
		ID: "gl-1", BaseURL: srv.URL + "/gl/",
		Token: func(context.Context) (string, error) { return "", errors.New("no connection") },
		TLS:   &tls.Config{RootCAs: pool},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.http.Retries = -1 // a failed read answers at once in these tests
	return a, &hits
}

func answer(body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) { _, _ = io.WriteString(w, body) }
}

func status(code int, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func app() SignInApp {
	return SignInApp{
		ClientID:     "app-id-1",
		ClientSecret: func(context.Context) (string, error) { return signInSecret, nil },
		RedirectURL:  signInReturn,
	}
}

// noSecret fails t when err, as text or formatted every way, holds a
// token, the code or the application's secret.
func noSecret(t *testing.T, err error) {
	t.Helper()
	for _, s := range []string{err.Error(), fmt.Sprintf("%v %+v %#v", err, err, err)} {
		for _, secret := range []string{signInToken, signInRefresh, signInCode, signInSecret, "Bearer"} {
			if strings.Contains(s, secret) {
				t.Errorf("error %q holds %q", s, secret)
			}
		}
	}
}

func TestSignInPointsAtTheServerWithOnlyTheSignInScope(t *testing.T) {
	t.Parallel()
	a, _ := signInServer(t, answer(`{}`), nil)
	c := a.SignIn(app())
	if want := a.base + "/oauth/authorize"; c.AuthorizeURL != want || !strings.HasSuffix(want, "/gl/oauth/authorize") {
		t.Errorf("authorize address = %q, want %q", c.AuthorizeURL, want)
	}
	if want := a.base + "/oauth/token"; c.TokenURL != want || !strings.HasSuffix(want, "/gl/oauth/token") {
		t.Errorf("token address = %q, want %q", c.TokenURL, want)
	}
	if !slices.Equal(c.Scopes, []string{"read_api"}) {
		t.Errorf("scopes = %v, want only read_api", c.Scopes)
	}
	if !c.RotatesRefresh {
		t.Error("GitLab replaces refresh tokens on every use: RotatesRefresh must be true")
	}
	if c.Client != a.http {
		t.Error("the sign-in must use the adapter's own client")
	}
	if c.ClientID != "app-id-1" || c.RedirectURL != signInReturn || c.ClientSecret == nil {
		t.Errorf("app not carried over: %+v", c)
	}

	// The sign-in page the person is sent to asks for read_api alone.
	raw, err := c.AuthURL(oauthclient.NewState(), oauthclient.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if u.Scheme+"://"+u.Host+u.Path != a.base+"/oauth/authorize" {
		t.Errorf("sign-in page %q isn't the server's", raw)
	}
	if got := u.Query().Get("scope"); got != "read_api" {
		t.Errorf("scope = %q, want read_api", got)
	}

	// A caller changing its copy never changes the next sign-in's scope.
	c.Scopes[0] = "api"
	if got := a.SignIn(app()).Scopes; !slices.Equal(got, []string{"read_api"}) {
		t.Errorf("scopes after a caller's change = %v", got)
	}
}

// Connecting a group is the same sign-in with the one scope that can add
// webhooks, post the check and merge; it never widens the sign-in's own.
func TestConnectAsksForAPI(t *testing.T) {
	t.Parallel()
	a, _ := signInServer(t, answer(`{}`), nil)
	c, in := a.Connect(app()), a.SignIn(app())
	if !slices.Equal(c.Scopes, []string{"api"}) || !slices.Equal(in.Scopes, []string{"read_api"}) {
		t.Errorf("connect asks for %v and signing in for %v", c.Scopes, in.Scopes)
	}
	if c.AuthorizeURL != in.AuthorizeURL || c.TokenURL != in.TokenURL || !c.RotatesRefresh || c.Client != a.http {
		t.Errorf("connect at %+v, want the sign-in's server and client", c)
	}
}

func TestSignInExchangesAndRotatesAtTheServer(t *testing.T) {
	t.Parallel()
	var rotate atomic.Bool
	a, _ := signInServer(t, answer(`{}`), func(w http.ResponseWriter, form url.Values) {
		if form.Get("client_secret") != signInSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		next := signInRefresh
		if form.Get("grant_type") == "refresh_token" && !rotate.Load() {
			next = form.Get("refresh_token") // the same one back: not rotated
		}
		_, _ = io.WriteString(w, `{"access_token":"`+signInToken+`","token_type":"Bearer","refresh_token":"`+next+`","expires_in":7200}`)
	})
	c := a.SignIn(app())
	ctx := context.Background()
	tok, err := c.Exchange(ctx, signInCode, oauthclient.NewVerifier())
	if err != nil {
		t.Fatalf("exchange at the configured server: %v", err)
	}
	if tok.Access != signInToken || tok.Refresh != signInRefresh {
		t.Fatal("exchange answered the wrong tokens")
	}
	// GitLab rotates: a refresh answered with the same refresh token is
	// refused, so the old one is never used again.
	_, err = c.Refresh(ctx, signInRefresh)
	if !errors.Is(err, oauthclient.ErrSignInAgain) {
		t.Fatalf("refresh without a new refresh token = %v, want sign in again", err)
	}
	noSecret(t, err)
	rotate.Store(true)
	if _, err := c.Refresh(ctx, "glrt-older"); err != nil {
		t.Fatalf("refresh with a new refresh token: %v", err)
	}
}

func TestIdentityReadsTheAccount(t *testing.T) {
	t.Parallel()
	a, _ := signInServer(t, answer(`{"id":4211,"username":"ada","name":" Ada Lovelace ","state":"active","email":"ada@example.com"}`), nil)
	got, err := a.Identity(context.Background(), signInToken)
	if err != nil {
		t.Fatal(err)
	}
	if want := (oauthclient.Identity{ID: "4211", Login: "ada", Name: "Ada Lovelace"}); got != want {
		t.Errorf("identity = %+v, want %+v", got, want)
	}
}

func TestIdentityFailsClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		token   string
		user    func(w http.ResponseWriter)
		again   bool // wraps oauthclient.ErrSignInAgain
		noCalls bool
	}{
		"refused token":  {token: "gloas-someone-else", user: answer(`{"id":1,"username":"x","state":"active"}`), again: true},
		"forbidden":      {token: signInToken, user: status(http.StatusForbidden, `{"message":"403 Forbidden `+signInToken+`"}`), again: true},
		"server error":   {token: signInToken, user: status(http.StatusInternalServerError, `{"message":"boom `+signInToken+`"}`)},
		"not json":       {token: signInToken, user: answer(`<html>sign in</html>`)},
		"empty answer":   {token: signInToken, user: answer(``)},
		"no id":          {token: signInToken, user: answer(`{"username":"ada","state":"active"}`)},
		"zero id":        {token: signInToken, user: answer(`{"id":0,"username":"ada","state":"active"}`)},
		"text id":        {token: signInToken, user: answer(`{"id":"4211","username":"ada","state":"active"}`)},
		"no login":       {token: signInToken, user: answer(`{"id":4211,"username":" ","state":"active"}`)},
		"blocked":        {token: signInToken, user: answer(`{"id":4211,"username":"ada","state":"blocked"}`)},
		"awaiting":       {token: signInToken, user: answer(`{"id":4211,"username":"ada","state":"blocked_pending_approval"}`)},
		"no state":       {token: signInToken, user: answer(`{"id":4211,"username":"ada"}`)},
		"no token given": {token: "", user: answer(`{"id":4211,"username":"ada","state":"active"}`), again: true, noCalls: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, hits := signInServer(t, tc.user, nil)
			got, err := a.Identity(context.Background(), tc.token)
			if err == nil {
				t.Fatalf("identity = %+v, want an error", got)
			}
			if got != (oauthclient.Identity{}) {
				t.Errorf("an error came with an identity: %+v", got)
			}
			if errors.Is(err, oauthclient.ErrSignInAgain) != tc.again {
				t.Errorf("sign in again = %v, want %v (%v)", !tc.again, tc.again, err)
			}
			if tc.noCalls && hits.Load() != 0 {
				t.Errorf("%d calls without a token, want none", hits.Load())
			}
			noSecret(t, err)
			if strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "Forbidden") {
				t.Errorf("error %q repeats GitLab's own text", err)
			}
		})
	}
}

func TestSignInErrorsNeverHoldATokenOrSecret(t *testing.T) {
	t.Parallel()
	echo := func(w http.ResponseWriter, form url.Values) {
		// A server that repeats everything it was sent.
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"`+form.Encode()+`"}`)
	}
	a, _ := signInServer(t, status(http.StatusBadGateway, signInToken), echo)
	ctx := context.Background()
	c := a.SignIn(app())
	_, err := c.Exchange(ctx, signInCode, oauthclient.NewVerifier())
	if err == nil {
		t.Fatal("a refused exchange answered no error")
	}
	noSecret(t, err)
	_, err = c.Refresh(ctx, signInRefresh)
	if err == nil {
		t.Fatal("a refused refresh answered no error")
	}
	noSecret(t, err)
	_, err = a.Identity(ctx, signInToken)
	if err == nil {
		t.Fatal("an unreadable identity answered no error")
	}
	noSecret(t, err)
}
