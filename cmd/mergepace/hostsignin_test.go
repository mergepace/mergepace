package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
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
	env := func(name string) string { return map[string]string{"GL_SECRET": "s3cret-value"}[name] }
	var log bytes.Buffer
	h := hostSignIns(cfg, sessions, env, slog.New(slog.NewTextHandler(&log, nil)))
	if h == nil || len(h.Hosts) != 1 {
		t.Fatalf("hosts %+v, want gitlab.com alone", h)
	}
	host := h.Hosts[0]
	if host.ID != "gitlab.com" || host.Title != "GitLab" || host.URL != "https://gitlab.com" || host.Flow.ClientID != "app-1" ||
		host.Flow.RedirectURL != "https://mergepace.example/auth/host/gitlab.com/callback" || host.Identity == nil {
		t.Errorf("host %+v", host)
	}
	if got, err := host.Flow.ClientSecret(t.Context()); err != nil || got != "s3cret-value" {
		t.Errorf("secret read as %q, %v", got, err)
	}
	if out := log.String(); !strings.Contains(out, "git.example.com") || !strings.Contains(out, "MISSING") || strings.Contains(out, "s3cret") {
		t.Errorf("log %q: want the host left out and its variable's name, never a secret", out)
	}
	// Nothing to offer: no hosts besides GitHub, or no sign-in here.
	if h := hostSignIns(config.Config{}, sessions, env, slog.Default()); h != nil {
		t.Errorf("without hosts: %+v", h)
	}
	if h := hostSignIns(cfg, nil, env, slog.Default()); h != nil {
		t.Errorf("without sign-in: %+v", h)
	}
}
