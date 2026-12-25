// Package hosthooks keeps the webhooks of connected groups' repositories
// (docs/design/hosts, "Connecting a host") and takes what they send.
//
// Each repository has one webhook, with a secret of its own made from its
// connection's key (hostconnect.HookSecret). It is added when the group is
// connected, looked at again every day and added back if somebody removed it,
// and taken away when the repository is left out or the group disconnected. A
// repository whose webhook can't be added is kept with why, and tried again.
// A group with nothing happening for Quiet (no event, no change and no visit
// to the Connect a group page) is left alone until something does.
package hosthooks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/safe"
)

// ReceivePath is where the hosts send events: {host} is the config ID.
const ReceivePath = "/webhooks/host/{host}"

// Every is the pace of Run.
const Every = time.Minute

const (
	// batch is the repositories one Run looks at, and atOnce how many of
	// them at a time.
	batch, atOnce = 100, 6
	// held is how long a repository taken by one server copy is left to it.
	held = 10 * time.Minute
	// again is when a webhook in place is looked at next, and retry when one
	// that couldn't be added is tried next.
	again, retry = 24 * time.Hour, time.Hour
	// Quiet is how long a group may have nothing happen before its webhooks
	// are left alone: the next event or visit starts them again.
	Quiet = 7 * 24 * time.Hour
	// callFor bounds one repository's calls.
	callFor = 30 * time.Second
	// maxBody bounds an event, and readFor how long it may take to arrive.
	maxBody = 5 << 20
	readFor = 10 * time.Second
)

// Hooks is a host's webhooks, as one connection reaches them.
type Hooks interface {
	EnsureWebhook(ctx context.Context, repoID, hookURL string, secret []byte, replace bool) (wrote bool, err error)
	// RemoveWebhook takes away every webhook repoID has at hookURL.
	RemoveWebhook(ctx context.Context, repoID, hookURL string) error
}

// Host is one code host with connected groups.
type Host struct {
	ID string // its config ID
	// Open is its webhooks reached with an access token.
	Open func(token string) (Hooks, error)
	// EventRepo is the ID of the repository an event's body names, "" for
	// none; nothing it says is believed before Check passes.
	EventRepo func(body []byte) string
	// About is what else it names.
	About func(body []byte) codehost.Event
	// Check passes an event sent by a webhook holding secret only.
	Check func(h http.Header, body, secret []byte) error
}

// Due is a repository whose webhook is to be looked at.
type Due struct {
	Host, RepoID, Connection, GroupID string
	New                               bool   // it had none of ours yet
	HookKey                           []byte // its connection's, sealed
}

// Store keeps how each webhook is (store.DB).
type Store interface {
	// TakeDueHostHooks takes up to limit repositories due by now (of the
	// connection with this ID; "" for any connection active since
	// activeSince), leaving them alone until until. Connections that ended
	// have none.
	TakeDueHostHooks(ctx context.Context, connection string, now, until, activeSince time.Time, limit int) ([]Due, error)
	// HostConnectionsActive says something happened at at for the
	// connections with these IDs.
	HostConnectionsActive(ctx context.Context, ids []string, at time.Time) error
	// SetHostHook says how d's webhook is: in place at at (zero: not known
	// to be) or with problem, and when to look next.
	SetHostHook(ctx context.Context, d Due, at time.Time, problem string, next time.Time) error
	// HostHookKeyOfRepo is the connection that has the repository, and its
	// key; ok is false when none has.
	HostHookKeyOfRepo(ctx context.Context, host, repoID string) (k HookKey, ok bool, err error)
}

// HookKey is a connected repository's connection, by ID, with its sealed key,
// and the repository's path on its host.
type HookKey struct {
	Connection, Path string
	Key              []byte
}

// Tokens gives the connections' access tokens (*hosttoken.Keeper).
type Tokens interface {
	Token(ctx context.Context, groupID, host string) (string, error)
}

// Keeper keeps the webhooks of Hosts. A nil one does nothing.
type Keeper struct {
	Hosts []Host
	// PublicURL is this server's own address.
	PublicURL string
	// Store is the database, nil while it isn't connected.
	Store  func() Store
	Tokens Tokens
	Sealer hosttoken.Sealer
	Log    *slog.Logger
	Now    func() time.Time // nil: time.Now
	// Arrived is told of each event that was believed, with its repository's
	// name (hostconnect.RepoName) and what it is about; nil: nobody is. An
	// error has the host told to send it again.
	Arrived func(ctx context.Context, repo string, about codehost.Event) error

	// Blocked answers a request from an address that sent too many bad ones,
	// and says so; Refuse answers a bad one and counts it.
	Blocked func(w http.ResponseWriter, r *http.Request) bool
	Refuse  func(w http.ResponseWriter, r *http.Request, code int, text string)
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) host(id string) (Host, bool) {
	for _, h := range k.Hosts {
		if h.ID == id {
			return h, true
		}
	}
	return Host{}, false
}

func (k *Keeper) store() Store {
	if k == nil || k.Store == nil || k.Tokens == nil || k.Sealer == nil {
		return nil
	}
	return k.Store()
}

// address is where host id's webhooks send to.
func (k *Keeper) address(id string) string {
	return strings.TrimRight(k.PublicURL, "/") + strings.Replace(ReceivePath, "{host}", url.PathEscape(id), 1)
}

// Run looks at the webhooks due now, for a job that runs Every.
func (k *Keeper) Run(ctx context.Context) { k.look(ctx, "") }

// Added looks at the webhooks of the connection with this ID now, as far as
// ctx's time allows; Run does the rest.
func (k *Keeper) Added(ctx context.Context, connection string) {
	for k.look(ctx, connection) == batch && ctx.Err() == nil {
	}
}

// look does one batch, and says how many it took.
func (k *Keeper) look(ctx context.Context, connection string) int {
	store := k.store()
	if store == nil {
		return 0
	}
	now := k.now()
	due, err := store.TakeDueHostHooks(ctx, connection, now, now.Add(held), now.Add(-Quiet), batch)
	if err != nil {
		k.Log.Warn("host webhooks: couldn't read which are due", "err", err)
		return 0
	}
	each(due, func(d Due) {
		at, problem, next := now, "", now.Add(again)
		if err := k.ensure(ctx, d); err != nil && ctx.Err() != nil {
			at, next = time.Time{}, now // out of time, not refused: Run goes on with it
		} else if err != nil {
			// The adapters' errors are in plain words and hold no secret.
			at, problem, next = time.Time{}, err.Error(), now.Add(retry)
		}
		// Saved whether or not the time is up.
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := store.SetHostHook(save, d, at, problem, next); err != nil {
			k.Log.Warn("host webhooks: couldn't save how one is", "host", d.Host, "err", err)
		}
	})
	return len(due)
}

func (k *Keeper) ensure(ctx context.Context, d Due) error {
	host, ok := k.host(d.Host)
	if !ok {
		return errors.New("This server doesn't list that code host any more. Whoever runs it can add it back.")
	}
	key, err := k.Sealer.Open(hostconnect.HookKeySealID(d.Connection), d.HookKey)
	if err != nil {
		return errors.New("Mergepace can't read this group's webhook key any more. Disconnect the group, then connect it again.")
	}
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	token, err := k.Tokens.Token(ctx, d.GroupID, d.Host)
	switch {
	case errors.Is(err, oauthclient.ErrSignInAgain):
		return errors.New("Mergepace lost its access to this group. Connect it again.")
	case err != nil:
		k.Log.Warn("host webhooks: no token for a group just now", "host", d.Host, "err", err)
		return errors.New("Mergepace couldn't use this group's connection just now.")
	}
	hooks, err := host.Open(token)
	if err != nil {
		return err
	}
	// One left from an earlier connection has another secret, which the host
	// never shows: a new one is always written.
	_, err = hooks.EnsureWebhook(ctx, d.RepoID, k.address(d.Host), hostconnect.HookSecret(key, d.RepoID), d.New)
	return err
}

// Remove takes the webhooks of repos away with token, as far as ctx's time
// allows, and says how many are left. Those send nothing Mergepace takes.
func (k *Keeper) Remove(ctx context.Context, id, token string, repos []hostconnect.Repo) (left int) {
	host, ok := k.host(id)
	if k.store() == nil || !ok || len(repos) == 0 {
		return 0
	}
	hooks, err := host.Open(token)
	if token == "" || err != nil {
		return len(repos)
	}
	var stay atomic.Int64
	each(repos, func(r hostconnect.Repo) {
		if err := hooks.RemoveWebhook(ctx, r.ID, k.address(id)); err != nil {
			stay.Add(1)
			k.Log.Info("host webhooks: one is left", "host", id, "err", err)
		}
	})
	return int(stay.Load())
}

// each runs do for every item, atOnce at a time, and waits. A panic in one
// item is caught and logged, so the others still finish and the server stays.
func each[T any](items []T, do func(T)) {
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for _, item := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			safe.Do("host webhooks", func() { do(item) })
		})
	}
	wg.Wait()
}

// Receive takes one event. It is believed only when it carries the secret of
// the very repository it names, on a connected group; anything else is
// refused, always in the same words.
func (k *Keeper) Receive(w http.ResponseWriter, r *http.Request) {
	if k.Blocked(w, r) {
		return
	}
	host, ok := k.host(r.PathValue("host"))
	if !ok {
		// Counted like any bad request, so an address can't try host names
		// for ever.
		k.Refuse(w, r, http.StatusNotFound, "This server doesn't list that code host.")
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(readFor))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		k.Refuse(w, r, http.StatusBadRequest, "Couldn't read the payload.")
		return
	}
	store := k.store()
	if store == nil {
		http.Error(w, "The database isn't connected. Send it again.", http.StatusServiceUnavailable)
		return
	}
	const refused = "This webhook isn't one Mergepace added."
	repo := host.EventRepo(body)
	if repo == "" {
		k.Refuse(w, r, http.StatusUnauthorized, refused)
		return
	}
	found, ok, err := store.HostHookKeyOfRepo(r.Context(), host.ID, repo)
	if err != nil {
		k.Log.Warn("host webhooks: couldn't read a repository's connection", "host", host.ID, "err", err)
		http.Error(w, "Mergepace couldn't check it just now. Send it again.", http.StatusServiceUnavailable)
		return
	}
	if ok {
		key, err := k.Sealer.Open(hostconnect.HookKeySealID(found.Connection), found.Key)
		secret := hostconnect.HookSecret(key, repo)
		ok = err == nil && len(secret) > 0 && host.Check(r.Header, body, secret) == nil
	}
	if !ok {
		k.Refuse(w, r, http.StatusUnauthorized, refused)
		return
	}
	// Its group isn't quiet now, so its webhooks are looked at again.
	if err := store.HostConnectionsActive(r.Context(), []string{found.Connection}, k.now()); err != nil {
		k.Log.Warn("host webhooks: couldn't save that a group had an event", "host", host.ID, "err", err)
	}
	if k.Arrived != nil {
		if err := k.Arrived(r.Context(), hostconnect.RepoName(host.ID, found.Path), host.About(body)); err != nil {
			k.Log.Warn("host webhooks: couldn't act on an event", "host", host.ID, "err", err)
			http.Error(w, "Mergepace couldn't act on it just now. Send it again.", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
