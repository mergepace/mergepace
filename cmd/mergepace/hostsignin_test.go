package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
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
