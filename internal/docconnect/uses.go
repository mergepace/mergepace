package docconnect

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// UseStore keeps the read and write log and marks connections in use
// (*store.DB is one).
type UseStore interface {
	AddConnectionUse(ctx context.Context, u store.ConnectionUse) error
	MarkConnectionUsed(ctx context.Context, id, caller string, at time.Time) error
}

var _ UseStore = (*store.DB)(nil)

// RefusedStore saves that a connection's source refused its sign-in
// (*store.DB is one). A UseStore that is one too gets each refusal
// Uses.Log sees.
type RefusedStore interface {
	MarkConnectionRefused(ctx context.Context, id string, at time.Time) error
}

var _ RefusedStore = (*store.DB)(nil)

// Uses is where a connection's calls are logged: the store, and warn for
// a row that can't be saved (it never holds a secret).
type Uses struct {
	Store UseStore
	Warn  func(msg string, err error)
}

// Log is an integration.Guard's Log for conn, a connection of org (the
// workspace's or the repository's owner) listed for repo ("" at a
// workspace): every call checked goes to the read and write log, made by
// by when a person is behind it. With inUse, a call that worked puts conn
// in use from then on and ends a refused sign-in, and a call whose answer
// says the sign-in was refused (integration.SignInRefusedStatus) marks
// conn refused, when the store keeps that (RefusedStore); a test by a
// person does neither, as it may try a secret not saved yet. A list a person
// picks from (by, with inUse) is no use: no agent got anything of it. Saved
// even when the call's own context has ended.
func (u Uses) Log(conn store.Connection, org, repo, by string, inUse bool) func(context.Context, integration.Use) {
	return func(ctx context.Context, use integration.Use) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		row := store.ConnectionUse{Org: org, ConnectionID: conn.ID, Repo: repo, Integration: conn.Integration, At: use.At.UTC(),
			Caller: use.Caller, By: by, Method: use.Method, Write: use.Write, Target: use.Target, ReachKey: use.Reach.Key,
			ReachEntry: use.Reach.Entry, For: use.For, Outcome: use.Outcome, Status: use.Status}
		if row.For == "" && use.Level != "" {
			row.For = use.Level // read for the level's own Rules: the log says so
		}
		if err := u.Store.AddConnectionUse(ctx, row); err != nil && u.Warn != nil {
			u.Warn("integrations: read and write log", err)
		}
		if !inUse {
			return
		}
		if use.Outcome == integration.UseOK && by == "" {
			if err := u.Store.MarkConnectionUsed(ctx, conn.ID, use.Caller, use.At.UTC()); err != nil && u.Warn != nil {
				u.Warn("integrations: mark in use", err)
			}
		}
		if rs, ok := u.Store.(RefusedStore); ok && integration.SignInRefusedStatus(use.Status) {
			if err := rs.MarkConnectionRefused(ctx, conn.ID, use.At.UTC()); err != nil && u.Warn != nil {
				u.Warn("integrations: mark sign-in refused", err)
			}
		}
	}
}

// OpenSecrets opens a connection's sealed secrets (a JSON object by key,
// as the integrations API seals them, bound to the connection's ID); none
// when it has none. It returns secret.ErrCantOpen when they can't be
// opened, or another error when their organization's key can't be read
// now.
func OpenSecrets(ctx context.Context, sealer *secret.Sealer, c store.Connection) (map[string]string, error) {
	out := map[string]string{}
	if c.SealedSecret == nil {
		return out, nil
	}
	plain, err := sealer.OpenContext(ctx, c.ID, c.SealedSecret)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return nil, secret.ErrCantOpen
	}
	return out, nil
}
