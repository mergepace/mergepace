package main

import (
	"context"
	"log/slog"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/hostsignin"
)

// hostSignIns is "Sign in with …" for the hosts in cfg's hosts: list that
// sign people in with an OAuth app. nil without any, or without sign-in on
// this server. A host whose secret isn't set is left out, saying so in the
// log: the rest of the server works without it.
func hostSignIns(cfg config.Config, sessions *auth.Sessions, getenv func(string) string, log *slog.Logger) *hostsignin.Handler {
	if sessions == nil {
		return nil
	}
	var hosts []hostsignin.Host
	for _, h := range cfg.Hosts() {
		if h.Kind != gitlab.Name {
			continue
		}
		if getenv(h.SecretEnv) == "" {
			log.Warn("hosts: nobody can sign in with this host: the variable its secret_env names isn't set", "host", h.ID, "secret_env", h.SecretEnv)
			continue
		}
		// Signing in needs no connection of the server's own.
		a, err := gitlab.New(gitlab.Config{ID: h.ID, BaseURL: h.URL, Anonymous: true})
		if err != nil {
			log.Warn("hosts: nobody can sign in with this host", "host", h.ID, "err", err)
			continue
		}
		env := h.SecretEnv
		hosts = append(hosts, hostsignin.Host{ID: h.ID, Title: a.Info().Title, URL: h.URL, Identity: a.Identity,
			Flow: a.SignIn(gitlab.SignInApp{ClientID: h.AppID, RedirectURL: sessions.PublicURL() + hostsignin.CallbackPath(h.ID),
				ClientSecret: func(context.Context) (string, error) { return getenv(env), nil }})})
	}
	if len(hosts) == 0 {
		return nil
	}
	return &hostsignin.Handler{Hosts: hosts, Sessions: sessions, Log: log}
}
