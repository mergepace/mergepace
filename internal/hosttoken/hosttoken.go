// Package hosttoken keeps a person's own sign-in with a code host for as long
// as their web session lasts, and renews it one at a time
// (docs/design/hosts, "One refresh at a time"): what they may do on that host
// is read there live, with their own identity.
//
// An access token ends after a while and is renewed with a refresh token. A
// host may replace that refresh token on every use, so using one twice ends
// the sign-in. The pair is therefore kept in the database, sealed, and
// renewed under its row's lock: whoever comes second finds a fresh one.
package hosttoken

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// ErrSignInAgain: there is no sign-in to use (none was kept, it can't be
// opened, or the host refused to renew it). Only the person can fix it, by
// signing in with the host again.
var ErrSignInAgain = oauthclient.ErrSignInAgain

const (
	// early is how long before its end an access token is renewed, so one
	// handed out doesn't end during the call it is for.
	early = time.Minute
	// renewFor bounds one renewal, waiting for the row's lock included.
	renewFor = 15 * time.Second
	// callFor bounds the call to the host made under the lock.
	callFor = 10 * time.Second
)

// ID names the pair a web session (by its hash, as the database keeps it)
// has for host (its config ID).
func ID(session, host string) string { return session + ":" + host }

// SealID is what the pair named id is sealed for (secret.Sealer.Seal's id).
func SealID(id string) string { return "host-token:" + id }

// kept is the pair as it is sealed.
type kept struct {
	Access  string    `json:"a"`
	Refresh string    `json:"r,omitempty"`
	Expiry  time.Time `json:"e,omitzero"`
}

// Encode is t as it is kept, to be sealed at once. It holds the tokens as
// they are: never log or store it unsealed.
func Encode(t oauthclient.Token) string {
	b, err := json.Marshal(kept{t.Access, t.Refresh, t.Expiry})
	if err != nil {
		return "" // never: three plain fields
	}
	return string(b)
}

// Store is where the sealed pairs are kept (store.DB).
type Store interface {
	// HostToken reads the pair named id; ok is false when there is none.
	HostToken(ctx context.Context, id string) (sealed []byte, ok bool, err error)
	// RenewHostToken hands the pair named id to renew with its row locked,
	// and saves what it gives back: a new sealed pair, or nil for no change.
	// With drop, the pair is deleted. renew's error is returned. It answers
	// false, without calling renew, when there is no such pair.
	RenewHostToken(ctx context.Context, id string, renew func(sealed []byte) (next []byte, drop bool, err error)) (bool, error)
}

// Sealer seals and opens the pairs (secret.Sealer).
type Sealer interface {
	Seal(id, plain string) []byte
	Open(id string, sealed []byte) (string, error)
}

// Keeper gives a session's access token for a host, renewing it when it is
// about to end.
type Keeper struct {
	Store  Store
	Sealer Sealer
	// Flow is how host signs people in, to renew with; ok is false for a
	// host this server doesn't list.
	Flow func(host string) (oauthclient.Config, bool)
	Now  func() time.Time // nil: time.Now

	// turn lets one renewal at a time through: each holds a database
	// connection during its call to the host, and a server copy has few.
	once sync.Once
	turn chan struct{}
}

// Token is the access token the web session named by its hash has for host.
// An error that is ErrSignInAgain means the person signs in with the host
// again; any other may pass, and the pair is kept. Never log, show or save
// the token.
func (k *Keeper) Token(ctx context.Context, session, host string) (string, error) {
	flow, ok := k.Flow(host)
	if !ok || session == "" {
		return "", ErrSignInAgain
	}
	id := ID(session, host)
	sealed, ok, err := k.Store.HostToken(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrSignInAgain
	}
	pair, err := k.open(id, sealed)
	if err != nil {
		return "", err
	}
	if k.fresh(pair) {
		return pair.Access, nil
	}
	k.once.Do(func() { k.turn = make(chan struct{}, 1) })
	select {
	case k.turn <- struct{}{}:
		defer func() { <-k.turn }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	// A renewal that began is finished whether or not the person waits for
	// the page: the host may have replaced the refresh token already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewFor)
	defer cancel()
	found, err := k.Store.RenewHostToken(ctx, id, func(sealed []byte) (next []byte, drop bool, err error) {
		if pair, err = k.open(id, sealed); err != nil {
			return nil, false, err
		}
		if k.fresh(pair) {
			return nil, false, nil // renewed while this one waited
		}
		callCtx, cancel := context.WithTimeout(ctx, callFor)
		defer cancel()
		t, err := flow.Refresh(callCtx, pair.Refresh)
		if err != nil {
			return nil, errors.Is(err, ErrSignInAgain), err
		}
		pair = kept{t.Access, t.Refresh, t.Expiry}
		return k.Sealer.Seal(SealID(id), Encode(t)), false, nil
	})
	switch {
	case err != nil:
		return "", err
	case !found:
		return "", ErrSignInAgain
	}
	return pair.Access, nil
}

// open is the pair sealed as id. One that doesn't open was sealed with a key
// this server no longer has: signing in again makes another.
func (k *Keeper) open(id string, sealed []byte) (kept, error) {
	plain, err := k.Sealer.Open(SealID(id), sealed)
	var pair kept
	if err != nil || json.Unmarshal([]byte(plain), &pair) != nil || pair.Access == "" {
		return kept{}, ErrSignInAgain
	}
	return pair, nil
}

// fresh is whether pair's access token can still be used. One whose end the
// host didn't say is used until the host refuses it.
func (k *Keeper) fresh(pair kept) bool {
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	return pair.Expiry.IsZero() || now().Add(early).Before(pair.Expiry)
}
