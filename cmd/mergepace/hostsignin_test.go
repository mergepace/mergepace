package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

func TestHostSignIns(t *testing.T) {
	t.Parallel()

	sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example", GitHubURL: "https://github.com",
		APIURL: "https://api.github.com", HTTP: http.DefaultClient})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{HostList: []config.HostEntry{{Kind: "github"},
		{Kind: "gitlab", URL: "https://gitlab.com/", AppID: "app-1", SecretEnv: "GL_SECRET"},
		{Kind: "gitlab", URL: "https://git.example.com", AppID: "app-2", SecretEnv: "MISSING"}}}
	env := func(name string) string { return map[string]string{"GL_SECRET": "fake"}[name] }
	var log bytes.Buffer
	h, groups := hostSignIns(cfg, sessions, env, slog.New(slog.NewTextHandler(&log, nil)))
	if h == nil || len(h.Hosts) != 1 {
		t.Fatalf("hosts %+v, want gitlab.com alone", h)
	}
	host := h.Hosts[0]
	if host.ID != "gitlab.com" || host.Title != "GitLab" || host.URL != "https://gitlab.com" || host.Flow.ClientID != "app-1" ||
		host.Flow.RedirectURL != "https://mergepace.example/auth/host/gitlab.com/callback" || host.Identity == nil {
		t.Errorf("host %+v", host)
	}
	// Connecting a group comes back elsewhere and asks for more; signing in
	// doesn't.
	if len(groups.Hosts) != 1 {
		t.Fatalf("groups of %+v, want gitlab.com alone", groups.Hosts)
	}
	if g := groups.Hosts[0]; g.ID != "gitlab.com" || g.Flow.RedirectURL != "https://mergepace.example/auth/host/gitlab.com/connected" ||
		!slices.Equal(g.Flow.Scopes, []string{"api"}) || !slices.Equal(host.Flow.Scopes, []string{"read_api"}) {
		t.Errorf("connects with %+v, signs in for %v", g.Flow, host.Flow.Scopes)
	}
	if got, err := host.Flow.ClientSecret(t.Context()); err != nil || got != "fake" {
		t.Errorf("secret read as %q, %v", got, err)
	}
	if out := log.String(); !strings.Contains(out, "git.example.com") || !strings.Contains(out, "MISSING") || strings.Contains(out, "s3cret") {
		t.Errorf("log %q: want the host left out and its variable's name, never a secret", out)
	}
	// Nothing to offer: no hosts besides GitHub, or no sign-in here.
	if h, g := hostSignIns(config.Config{}, sessions, env, slog.Default()); h != nil || g != nil {
		t.Errorf("without hosts: %+v", h)
	}
	if h, g := hostSignIns(cfg, nil, env, slog.Default()); h != nil || g != nil {
		t.Errorf("without sign-in: %+v", h)
	}
}

// savedSignIn is a sessions database that keeps the last sign-in saved.
type savedSignIn struct {
	auth.Backend
	last auth.SavedSession
}

func (b *savedSignIn) SaveSignIn(_ context.Context, s auth.SavedSession, _ int) (int64, error) {
	b.last = s
	return 1, nil
}

// A code host's token pair is saved sealed for its own session and host, as
// hosttoken.Keeper opens it; a sign-in without one saves none.
func TestSignInKeepsHostTokenSealed(t *testing.T) {
	t.Parallel()

	sealer, err := secret.NewSealer(rotNewKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []string{"the pair", ""} {
		sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example"})
		if err != nil {
			t.Fatal(err)
		}
		db := &savedSignIn{}
		sessions.UseDatabase(func() auth.Backend { return db }, sealer)
		_, err = sessions.SignInAccountTo(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), auth.AccountSignIn{
			Identity: auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77"},
			SignIn:   access.SignIn{Provider: "forge.example"}, HostToken: pair}, "/")
		if err != nil || db.last.ID == "" {
			t.Fatalf("session %q, %v", db.last.ID, err)
		}
		if pair == "" {
			if db.last.HostToken != nil {
				t.Errorf("kept %q with no pair", db.last.HostToken)
			}
			continue
		}
		got, err := sealer.Open(hosttoken.SealID(hosttoken.ID(db.last.ID, "forge.example")), db.last.HostToken)
		if err != nil || got != pair || strings.Contains(string(db.last.HostToken), pair) {
			t.Errorf("opened %q, %v; want the pair, sealed", got, err)
		}
	}
}

// With a database, every part that connecting a group and its webhooks needs
// is there; without a listed host, none is.
func TestShareHostSignIns(t *testing.T) {
	t.Parallel()

	sealer, err := secret.NewSealer(rotNewKey)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example"})
	if err != nil {
		t.Fatal(err)
	}
	var m web.MoreSignIns
	cfg := config.Config{HostList: []config.HostEntry{{Kind: "gitlab", URL: "https://gitlab.com", AppID: "app-1", SecretEnv: "GL"}}}
	m.Hosts, m.Groups = hostSignIns(cfg, sessions, func(string) string { return "fake" }, slog.New(slog.DiscardHandler))
	db := &store.DB{}
	shareHostSignIns(&m, func() *store.DB { return db }, sealer)
	u := &auth.User{AccountID: 1, Session: &access.Session{SignIns: []access.SignIn{{Provider: "gitlab.com"}}}}
	if title, page := m.Groups.Offers(u); title != "GitLab" || page != "/connect/host/gitlab.com" {
		t.Errorf("offers %q at %q", title, page)
	}
	k := m.Hooks
	if k == nil || k.Store() == nil || k.Tokens == nil || k.Sealer == nil || len(k.Hosts) != 1 || k.Hosts[0].ID != "gitlab.com" || k.PublicURL != "https://mergepace.example" {
		t.Fatalf("webhooks %+v", k)
	}
	if hooks, err := k.Hosts[0].Open("t"); err != nil || hooks == nil {
		t.Errorf("open: %v", err)
	}
	if groups := m.Groups.GroupTokens.(*hosttoken.Keeper); groups.Flow == nil {
		t.Error("no way to renew a group's access")
	} else if flow, ok := groups.Flow("gitlab.com"); !ok || !slices.Equal(flow.Scopes, []string{"api"}) {
		t.Errorf("a group's access is renewed with %+v", flow.Scopes)
	}
	if m.Hosts.Keep == nil {
		t.Error("a linked sign-in can't be kept with a session")
	}
	// The database isn't connected: nothing half there.
	db = nil
	if k.Store() != nil || m.Groups.Store() != nil {
		t.Error("a store without a database")
	}
	if _, err := m.Groups.GroupTokens.Token(t.Context(), "5", "gitlab.com"); !errors.Is(err, errNoDB) {
		t.Errorf("a token without a database: %v", err)
	}
	if kept, err := m.Hosts.Keep(t.Context(), "h", 1, auth.AccountSignIn{}); kept || !errors.Is(err, errNoDB) {
		t.Errorf("kept without a database: %v, %v", kept, err)
	}

	var none web.MoreSignIns
	shareHostSignIns(&none, func() *store.DB { return nil }, sealer)
	if none.Hooks != nil {
		t.Error("webhooks with no host listed")
	}
}

func TestRegisterHostHooks(t *testing.T) {
	t.Parallel()

	k := &hosthooks.Keeper{}
	_, always := testDueApp(t)
	if err := registerHostHooks(k, always, duework.Always); err != nil || registered(always, jobHostHooks) {
		t.Errorf("in always mode it is a loop, not a job: %v", err)
	}
	_, requests := testDueApp(t)
	if err := registerHostHooks(k, requests, duework.Requests); err != nil || !registered(requests, jobHostHooks) {
		t.Errorf("in requests mode it isn't registered: %v", err)
	}
	if err := registerHostHooks(k, nil, duework.Requests); err != nil {
		t.Errorf("with no scheduler: %v", err)
	}
}
