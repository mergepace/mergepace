package main

import (
	"context"
	"log/slog"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/groupconnect"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// hostSignIns is "Sign in with …" for the hosts in cfg's hosts: list that
// sign people in with an OAuth app, and "Connect a group" for the same ones.
// Both nil without any, or without sign-in on this server. A host whose
// secret isn't set is left out, saying so in the log: the rest of the server
// works without it. shareHostSignIns gives them the database.
func hostSignIns(cfg config.Config, sessions *auth.Sessions, getenv func(string) string, log *slog.Logger) (*hostsignin.Handler, *groupconnect.Handler) {
	if sessions == nil {
		return nil, nil
	}
	var hosts []hostsignin.Host
	var groups []groupconnect.Host
	var hooks []hosthooks.Host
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
		app := gitlab.SignInApp{ClientID: h.AppID, RedirectURL: sessions.PublicURL() + hostsignin.CallbackPath(h.ID),
			ClientSecret: func(context.Context) (string, error) { return getenv(h.SecretEnv), nil }}
		hosts = append(hosts, hostsignin.Host{ID: h.ID, Title: a.Info().Title, URL: h.URL, Identity: a.Identity, Flow: a.SignIn(app)})
		app.RedirectURL = sessions.PublicURL() + groupconnect.CallbackPath(h.ID)
		groups = append(groups, groupconnect.Host{ID: h.ID, Title: a.Info().Title, Flow: a.Connect(app), Identity: a.Identity, Owns: a.OwnsGroup,
			Groups: func(ctx context.Context, token string) ([]groupconnect.Group, error) {
				list, err := a.ConnectableGroups(ctx, token)
				out := make([]groupconnect.Group, len(list))
				for i, g := range list {
					out[i] = groupconnect.Group{ID: g.ID, Path: g.Path, TopID: g.TopID, TopPath: g.TopPath}
				}
				return out, err
			},
			Repos: func(ctx context.Context, token, groupID string) ([]hostconnect.Repo, error) {
				list, err := a.GroupRepos(ctx, token, groupID)
				out := make([]hostconnect.Repo, len(list))
				for i, r := range list {
					out[i] = hostconnect.Repo{ID: r.ID, Path: r.Path}
				}
				return out, err
			}})
		hooks = append(hooks, hosthooks.Host{ID: h.ID, EventRepo: gitlab.EventRepo, About: gitlab.EventAbout, Check: a.CheckEvent,
			Open: func(token string) (hosthooks.Hooks, error) {
				return gitlab.New(gitlab.Config{ID: h.ID, BaseURL: h.URL, Token: func(context.Context) (string, error) { return token, nil }})
			}})
	}
	if len(hosts) == 0 {
		return nil, nil
	}
	return &hostsignin.Handler{Hosts: hosts, Sessions: sessions, Log: log}, &groupconnect.Handler{Hosts: groups, Sessions: sessions, Log: log,
		Hooks: &hosthooks.Keeper{Hosts: hooks, PublicURL: sessions.PublicURL(), Log: log}}
}

// shareHostSignIns gives m's hosts the database, where people's sign-ins with
// them and their connected groups are kept, sealed by sealer.
func shareHostSignIns(m *web.MoreSignIns, conn func() *store.DB, sealer *secret.Sealer) {
	if m.Hosts == nil || m.Groups == nil {
		return
	}
	k, ok := m.Groups.Hooks.(*hosthooks.Keeper)
	if !ok {
		return
	}
	connect := func(host string) (oauthclient.Config, bool) {
		for _, h := range m.Groups.Hosts {
			if h.ID == host {
				return h.Flow, true
			}
		}
		return oauthclient.Config{}, false
	}
	m.Groups.GroupTokens = &hosttoken.Keeper{Store: hostTokensDB(func() hosttoken.Store {
		if db := conn(); db != nil {
			return db.HostConnectionTokens()
		}
		return nil
	}), Sealer: sealer, Flow: connect}
	k.Tokens, k.Sealer = m.Groups.GroupTokens, sealer
	k.Store = func() hosthooks.Store {
		if db := conn(); db != nil {
			return db
		}
		return nil
	}
	m.Hooks = k
	m.Groups.Sealer = sealer
	m.Groups.Tokens = &hosttoken.Keeper{Store: hostTokensDB(func() hosttoken.Store {
		if db := conn(); db != nil {
			return db
		}
		return nil
	}), Sealer: sealer, Flow: m.Hosts.Flow}
	m.Hosts.Keep = func(ctx context.Context, session string, account int64, a auth.AccountSignIn) (bool, error) {
		db := conn()
		if db == nil {
			return false, errNoDB
		}
		host := a.Identity.Provider
		return db.AddHostSignIn(ctx, session, account, a.Identity, a.SignIn, sealer.Seal(hosttoken.SealID(hosttoken.ID(session, host)), a.HostToken))
	}
	m.Groups.Store = func() groupconnect.Store {
		if db := conn(); db != nil {
			return db
		}
		return nil
	}
}

// hostTokensDB is token pairs in whichever database is connected now, nil for
// none.
type hostTokensDB func() hosttoken.Store

func (conn hostTokensDB) HostToken(ctx context.Context, id string) ([]byte, bool, error) {
	db := conn()
	if db == nil {
		return nil, false, errNoDB
	}
	return db.HostToken(ctx, id)
}

func (conn hostTokensDB) RenewHostToken(ctx context.Context, id string, renew func([]byte) ([]byte, bool, error)) (bool, error) {
	db := conn()
	if db == nil {
		return false, errNoDB
	}
	return db.RenewHostToken(ctx, id, renew)
}

// jobHostHooks looks at the connected repositories' webhooks. Its saved rows
// have this name: keep it the same between versions.
const jobHostHooks = "host webhooks"

// registerHostHooks runs k as a due-work job in requests mode; in always mode
// it is a loop, as every job is.
func registerHostHooks(k *hosthooks.Keeper, due *duework.Scheduler, mode duework.Mode) error {
	if due == nil || mode != duework.Requests {
		return nil
	}
	return due.Register(pass(jobHostHooks, hosthooks.Every, k.Run))
}
