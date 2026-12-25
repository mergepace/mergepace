package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// hostServer is a whole server as it starts, one that lists gitlab.com.
func hostServer(t *testing.T, dbURL string, change ...func(*serverInputs)) *serverParts {
	t.Helper()
	ts := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/installations" { // everyone's list on GitHub is empty
			_, _ = w.Write([]byte(`{"installations":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example", GitHubURL: ts.URL, APIURL: ts.URL, HTTP: githubtest.HTTP(ts)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.HostList = []config.HostEntry{{Kind: "github", URL: ts.URL}, {Kind: "gitlab", URL: "https://gitlab.com", AppID: "app-1", SecretEnv: "GL"}}
	env := map[string]string{"MERGEPACE_TOKEN_KEY": rotNewKey, "GL": "fake"}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	in := serverInputs{Cfg: cfg, DatabaseURL: dbURL, SignIn: sessions,
		GH: &github.Client{BaseURL: ts.URL, HTTP: githubtest.HTTP(ts)}, Log: slog.New(slog.DiscardHandler),
		Getenv: func(k string) string { return env[k] }, Background: duework.Requests}
	for _, f := range change {
		f(&in)
	}
	parts, err := buildServer(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if parts.Persister != nil {
		t.Cleanup(parts.Persister.close)
	}
	return parts
}

// hostEvent sends the server an event of gitlab.com's project 70.
func hostEvent(p *serverParts, secret string) (int, string) {
	r := httptest.NewRequest(http.MethodPost, "https://mergepace.example/webhooks/host/gitlab.com",
		strings.NewReader(`{"object_kind":"push","project":{"id":70},"project_id":70}`))
	r.Header.Set("X-Gitlab-Token", secret)
	r.Header.Set("X-Gitlab-Event", "Push Hook")
	w := httptest.NewRecorder()
	p.Handler.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// The server makes its addresses before it has a database. The one for a code
// host's webhooks must be among them: without it an event was answered as a
// person who has to sign in.
func TestHostWebhooksBeforeTheDatabase(t *testing.T) {
	t.Parallel()
	if code, text := hostEvent(hostServer(t, ""), "any"); code != http.StatusServiceUnavailable || !strings.Contains(text, "Send it again") {
		t.Errorf("without a database: %d %s", code, text)
	}
}

// An event of a connected repository is taken from the webhook Mergepace
// added, and from nobody else.
func TestHostWebhooksOnTheWholeServer(t *testing.T) {
	t.Parallel()
	p := hostServer(t, freshDB(t))
	key := connectAcme(t, p)
	if code, text := hostEvent(p, string(hostconnect.HookSecret(key, "70"))); code != http.StatusNoContent {
		t.Errorf("Mergepace's webhook: %d %s", code, text)
	}
	if code, text := hostEvent(p, "another"); code != http.StatusUnauthorized || !strings.Contains(text, "isn't one Mergepace added") {
		t.Errorf("another webhook: %d %s", code, text)
	}
}

// connectAcme connects gitlab.com's group acme, with its projects 70 at
// acme/web and 71 at acme/new, and gives the connection's webhook key.
func connectAcme(t *testing.T, p *serverParts) (key string) {
	t.Helper()
	ctx, db := context.Background(), p.Persister.conn.Load()
	if db == nil {
		t.Fatal("the database isn't connected")
	}
	sealer, by := p.App.Launch.Sealer, workspaces.Person{ID: "77", Login: "ana"}
	now := time.Now().UTC()
	account, err := db.SaveSignIn(ctx, auth.SavedSession{ID: strings.Repeat("a", 64), Created: now, Expires: now.Add(time.Hour), IdleUntil: now.Add(time.Hour),
		Identity: auth.Identity{Provider: "gitlab.com", Issuer: "https://gitlab.com", Subject: "77", Display: "ana"},
		SignIns:  []access.SignIn{{Provider: "gitlab.com", At: now}}, HostToken: sealer.Seal("s", "pair")}, 20)
	if err != nil {
		t.Fatal(err)
	}
	o, err := db.MakeWorkspace(ctx, "Acme", "acme", by)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "gitlab.com", OwnerID: "4", Login: "acme"}, by); err != nil {
		t.Fatal(err)
	}
	c := hostconnect.Connection{Host: "gitlab.com", GroupID: "5", GroupPath: "acme", OwnerID: "4", Account: account, Login: "ana",
		Repos: []hostconnect.Repo{{ID: "70", Path: "acme/web"}, {ID: "71", Path: "acme/new"}}, Made: now}
	key = hostconnect.NewHookKey()
	pair := sealer.Seal(hosttoken.SealID(c.ID()), hosttoken.Encode(oauthclient.Token{Access: "the group's"}))
	if _, err := db.SaveHostConnection(ctx, c, pair, sealer.Seal(hostconnect.HookKeySealID(c.ID()), key), by); err != nil {
		t.Fatal(err)
	}
	return key
}
