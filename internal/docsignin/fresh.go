package docsignin

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/store"
)

// RenewStore saves renewed tokens (*store.DB is one).
type RenewStore interface {
	LevelConnection(ctx context.Context, level, levelID, integ string) (store.Connection, bool, error)
	SetConnectionSecret(ctx context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time) (bool, error)
	MarkConnectionRefused(ctx context.Context, id string, at time.Time) error
}

var _ RenewStore = (*store.DB)(nil)

const (
	// early is how long before its end an access token is renewed, so one
	// handed out doesn't end during the read it is for.
	early = time.Minute
	// renewFor bounds one renewal, the wait for its turn included.
	renewFor = 15 * time.Second
	// turns is how many locks connections share: renewals of one
	// connection go one at a time, and memory stays bounded however many
	// there are.
	turns = 64
)

// Keeper renews the tokens of the connections made by signing in, one at a
// time for each connection, and saves the new ones sealed, only while the
// saved ones are still those it renewed (so another server copy's renewal
// is never lost: the next read takes it).
type Keeper struct {
	Handler *Handler
	Store   func() RenewStore
	// Open opens a connection's sealed secrets, and Seal seals them for
	// it (its workspace's key on a hosted server).
	Open func(ctx context.Context, c store.Connection) (map[string]string, error)
	Seal func(ctx context.Context, c store.Connection, secrets map[string]string) ([]byte, error)
	Now  func() time.Time // nil: time.Now
	Log  func(msg string, err error)

	locks [turns]sync.Mutex
}

func (k *Keeper) warn(msg string, err error) {
	if k.Log != nil {
		k.Log("connect a doc source: "+msg, err)
	}
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// Fresh is c's secrets, opened, with its sign-in's access token renewed
// when it is about to end. A connection with no sign-in, or of a source
// this server signs in to none, is given as it is. When the service refuses
// the renewal, c is marked refused and given as it is, so the read is
// refused and says so; any other failure is an error in plain words, with
// no token in it.
func (k *Keeper) Fresh(ctx context.Context, c store.Connection, secrets map[string]string) (map[string]string, error) {
	app, ok := k.Handler.App(c.Integration)
	if !ok || k.Store == nil || k.Store() == nil {
		return secrets, nil
	}
	key := app.Spec.SignIn.Secret
	tok, ok := integration.DecodeSignedIn(secrets[key])
	if !ok || k.fresh(tok) {
		return secrets, nil
	}
	mu := &k.locks[turn(c.ID)]
	mu.Lock()
	defer mu.Unlock()
	// A renewal that began is finished whether or not the read still
	// waits: the service may have replaced the refresh token already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewFor)
	defer cancel()
	db := k.Store()
	// Renewed while this one waited, here or by another copy: use that.
	now, found, err := db.LevelConnection(ctx, c.Level, c.LevelID, c.Integration)
	if err != nil {
		k.warn("read the connection", err)
		return nil, docconnect.ErrTryLater
	}
	if !found || now.ID != c.ID {
		return secrets, nil
	}
	if string(now.SealedSecret) != string(c.SealedSecret) {
		again, err := k.Open(ctx, now)
		t, ok := integration.DecodeSignedIn(again[key])
		if err == nil && ok {
			if k.fresh(t) {
				return again, nil
			}
			secrets, tok, c = again, t, now
		}
	}
	got, err := app.Flow.Refresh(ctx, tok.Refresh)
	switch {
	case errors.Is(err, oauthclient.ErrSignInAgain):
		if err := db.MarkConnectionRefused(ctx, c.ID, k.now().UTC()); err != nil && k.Log != nil {
			k.Log("connect a doc source: mark the sign-in refused", err)
		}
		return secrets, nil
	case err != nil:
		// Not a refusal: the saved sign-in is fine and is tried again at
		// the next read. The cause is logged; oauthclient's errors hold
		// no token, code or secret.
		k.warn("renew the sign-in", err)
		return nil, docconnect.ErrTryLater
	}
	next := map[string]string{}
	for name, v := range secrets {
		next[name] = v
	}
	next[key] = integration.SignedInTokens{Access: got.Access, Refresh: got.Refresh, Expiry: got.Expiry}.Encode()
	sealed, err := k.Seal(ctx, c, next)
	if err != nil {
		k.warn("seal the renewed sign-in", err)
		return nil, docconnect.ErrTryLater
	}
	// Who changed the connection and when stay as they were: a renewal
	// changes nothing a person set.
	if _, err := db.SetConnectionSecret(ctx, c.ID, c.SealedSecret, sealed, c.SecretsSet, c.ChangedBy, c.Changed); err != nil && k.Log != nil {
		k.Log("connect a doc source: keep the renewed sign-in", err)
	}
	return next, nil
}

// fresh is whether tok's access token can still be used. One whose end the
// service didn't say is used until the service refuses it.
func (k *Keeper) fresh(tok integration.SignedInTokens) bool {
	return tok.Expiry.IsZero() || k.now().Add(early).Before(tok.Expiry)
}

// turn is the lock of the connection with this ID.
func turn(id string) int {
	h := fnv.New32a()
	h.Write([]byte(id))
	return int(h.Sum32() % turns)
}

// SealJSON is what Keeper's Seal seals: the secrets as one JSON object by
// key, as the integrations API keeps them.
func SealJSON(secrets map[string]string) string {
	b, _ := json.Marshal(secrets)
	return string(b)
}
