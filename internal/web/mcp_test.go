package web

import (
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// connectorSite runs Mergepace with sign-in, the GitHub App and the MCP
// connector against one fake GitHub. octo can write to acme/app; the app
// isn't installed on other/secret.
func connectorSite(t *testing.T) *httptest.Server {
	t.Helper()
	site, _ := connectorApp(t, "write")
	return site
}

// connectorApp is connectorSite with octo's permission on acme/app given,
// and the app.
func connectorApp(t *testing.T, perm string) (*httptest.Server, *Server) {
	t.Helper()
	return countingConnectorApp(t, perm, nil)
}

// countingConnectorApp is connectorApp on countingHost(t, openPullReads).
func countingConnectorApp(t *testing.T, perm string, openPullReads *atomic.Int64) (*httptest.Server, *Server) {
	t.Helper()
	host := countingHost(t, openPullReads)
	t.Cleanup(host.Close)
	proxy := githubtest.Proxy(host)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			r.ParseForm()
			if r.Form.Get("code") != "good" {
				io.WriteString(w, `{"error":"bad_verification_code"}`)
				return
			}
			io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
		case "/user":
			io.WriteString(w, `{"login":"octo","id":1}`)
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7}`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/repos/acme/app/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"`+perm+`","user":{"id":1}}`)
		case "/repos/acme/renamed/installation":
			io.WriteString(w, `{"id":7}`)
		case "/repos/acme/renamed/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"admin","user":{"id":999}}`) // the login now belongs to someone else
		case "/repos/other/secret/installation":
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(gh.Close)

	app := ghapp.New(1, mcpAppKey(t), gh.URL)
	app.HTTP = githubtest.HTTP(gh)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: app.RepoToken}
	s, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	s.Settings = &settings.Store{Base: config.Default()}
	s.Router = &route.Router{Src: client, Leases: store, Config: config.Default(), ConfigFor: byName(s.Settings), Now: time.Now}
	s.App = app
	s.Tokens, _ = agenttoken.NewSigner(testKey)
	site := httptest.NewUnstartedServer(nil)
	public := "http://" + site.Listener.Addr().String()
	s.Auth, err = auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: public, GitHubURL: gh.URL, APIURL: gh.URL, HTTP: githubtest.HTTP(gh)})
	if err != nil {
		t.Fatal(err)
	}
	s.OAuth = oauth.New(public, []byte(testKey))
	s.Auth.ForConnector(s.OAuth) // as cmd/mergepace wires it
	mountApp(t, site, s)
	site.Start()
	t.Cleanup(site.Close)
	return site, s
}

// mcpAppKey is the GitHub App key this file's servers sign with: the
// package's one test key (testkey_test.go).
func mcpAppKey(t *testing.T) *rsa.PrivateKey { return testAppKey(t) }

// #2183: a server with the connector but without its sign-in check
// doesn't start, and Routes says why rather than stopping the process.
func TestConnectorWithoutSignInCheckDoesNotStart(t *testing.T) {
	t.Parallel()
	client := &github.Client{BaseURL: "http://127.0.0.1:1"}
	s, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	s.Router = &route.Router{Src: client, Leases: store, Config: config.Default(), Now: time.Now}
	s.App = ghapp.New(1, mcpAppKey(t), client.BaseURL)
	s.OAuth = oauth.New("http://127.0.0.1:1", []byte(testKey)) // no ForConnector: no sign-in check
	h, err := s.Routes()
	if !errors.Is(err, oauth.ErrNoSignInCheck) || h != nil {
		t.Fatalf("Routes = %v, %v; want no routes and ErrNoSignInCheck", h, err)
	}
	if !strings.Contains(err.Error(), "the connector can't start") {
		t.Errorf("error %q doesn't say what can't start", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Handler served without the connector's sign-in check")
		}
	}()
	s.Handler()
}

func postForm(t *testing.T, u string, v url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func rpc(t *testing.T, site, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, site+"/mcp", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode == http.StatusUnauthorized {
		out = map[string]any{"www": resp.Header.Get("WWW-Authenticate")}
	}
	return resp.StatusCode, out
}
