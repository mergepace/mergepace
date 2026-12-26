package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// docSignIns is "Connect with Google" and its like for the doc sources the
// server file's doc_sign_in: lists (#1256): nil without any, or without
// sign-in on this server. An entry whose source has no sign-in, or whose
// secret isn't set, is left out, saying so in the log: the rest of the
// server works without it, and the source is offered with its key instead.
func docSignIns(cfg config.Config, sessions *auth.Sessions, reg *integration.Registry[sources.DocSource], getenv func(string) string, log *slog.Logger) *docsignin.Handler {
	if sessions == nil || len(cfg.DocSignIns) == 0 {
		return nil
	}
	h := &docsignin.Handler{Sessions: sessions, Log: log}
	for _, e := range cfg.DocSignIns {
		src, ok := reg.Lookup(strings.TrimSpace(e.Source))
		if !ok || src.Spec().SignIn == nil {
			log.Warn("doc sign-in: this source has no sign-in, so it is left out", "source", e.Source)
			continue
		}
		if getenv(e.SecretEnv) == "" {
			log.Warn("doc sign-in: nobody can connect this source by signing in: the variable its secret_env names isn't set", "source", e.Source, "secret_env", e.SecretEnv)
			continue
		}
		spec := src.Spec()
		env := e.SecretEnv
		client := &integration.Client{Name: spec.Name, Title: spec.Title, Health: &integration.Health{}}
		app, err := docsignin.NewApp(spec, e.AppID, func(context.Context) (string, error) { return getenv(env), nil }, sessions.PublicURL(), client)
		if err != nil {
			log.Warn("doc sign-in: this source is left out", "source", e.Source, "err", err)
			continue
		}
		h.Apps = append(h.Apps, app)
	}
	if len(h.Apps) == 0 {
		return nil
	}
	return h
}

// renewDocSignIns has the reference reader renew the tokens of connections
// made by signing in (h's sources) before each read, saving the new ones
// sealed with the workspace's key. Nothing changes without h, or without a
// reader of connections.
func renewDocSignIns(rr *referenceReader, h *docsignin.Handler, sealer *secret.Sealer, log *slog.Logger) {
	if h == nil || rr == nil || rr.docs == nil || sealer == nil {
		return
	}
	k := &docsignin.Keeper{Handler: h,
		Store: func() docsignin.RenewStore {
			if db := rr.conn(); db != nil {
				return db
			}
			return nil
		},
		Open: func(ctx context.Context, c store.Connection) (map[string]string, error) {
			return docconnect.OpenSecrets(ctx, sealer, c)
		},
		Seal: func(ctx context.Context, c store.Connection, secrets map[string]string) ([]byte, error) {
			login, err := workspaceLogin(ctx, rr.conn(), c.LevelID)
			if err != nil {
				return nil, err
			}
			return sealer.SealOrg(ctx, login, c.ID, docsignin.SealJSON(secrets))
		},
		Log: func(msg string, err error) { log.Warn(msg, "err", err) },
	}
	open := rr.docs.Open
	rr.docs.Open = func(ctx context.Context, c store.Connection) (map[string]string, error) {
		secrets, err := open(ctx, c)
		if err != nil {
			return nil, err
		}
		return k.Fresh(ctx, c, secrets)
	}
}

// workspaceLogin is the login of the code account whose level ID (store.OrgKey)
// is levelID: whose key seals the workspace's secrets, as the integrations
// API seals them.
func workspaceLogin(ctx context.Context, db *store.DB, levelID string) (string, error) {
	host, ownerID, ok := strings.Cut(levelID, ":")
	if db == nil || !ok {
		return "", errors.New("no workspace to seal for")
	}
	ws, found, err := db.WorkspaceOfAccount(ctx, host, ownerID)
	if err != nil || !found {
		return "", errors.New("the workspace can't be read just now")
	}
	accounts, err := db.WorkspaceAccounts(ctx, ws.ID)
	if err != nil {
		return "", err
	}
	for _, a := range accounts {
		if a.Host == host && a.OwnerID == ownerID && a.Login != "" {
			return a.Login, nil
		}
	}
	return "", errors.New("the workspace's code account can't be found")
}
