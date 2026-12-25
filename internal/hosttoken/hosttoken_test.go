package hosttoken

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

var clock = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

// memory is a Store with one lock for all its rows.
type memory struct {
	read, renewing sync.Mutex
	rows           map[string][]byte
	saveErr        error
}

func (m *memory) HostToken(_ context.Context, id string) ([]byte, bool, error) {
	m.read.Lock()
	v := m.rows[id]
	m.read.Unlock()
	return v, v != nil, nil
}

func (m *memory) RenewHostToken(ctx context.Context, id string, renew func([]byte) ([]byte, bool, error)) (bool, error) {
	m.renewing.Lock()
	defer m.renewing.Unlock()
	v, ok, _ := m.HostToken(ctx, id)
	if !ok {
		return false, nil
	}
	next, drop, err := renew(v)
	m.read.Lock()
	defer m.read.Unlock()
	switch {
	case drop:
		delete(m.rows, id)
	case err == nil && next != nil && m.saveErr != nil:
		return true, m.saveErr
	case err == nil && next != nil:
		m.rows[id] = next
	}
	return true, err
}

// plain is a Sealer that only binds a value to its ID.
type plain struct{}

func (plain) Seal(id, s string) []byte { return []byte(id + "|" + s) }

func (plain) Open(id string, b []byte) (string, error) {
	s, ok := strings.CutPrefix(string(b), id+"|")
	if !ok {
		return "", errors.New("sealed for another row")
	}
	return s, nil
}

// forge is a host whose refresh tokens (r1, r2, ...) each work once.
type forge struct {
	mu     sync.Mutex
	calls  int
	valid  string // the refresh token that works now
	status int    // when set, answered instead
}

func (f *forge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	w.Header().Set("Content-Type", "application/json")
	switch {
	case f.status != 0:
		w.WriteHeader(f.status)
	case r.PostFormValue("grant_type") != "refresh_token" || r.PostFormValue("refresh_token") != f.valid:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"invalid_grant"}`)
	default:
		f.valid += "+"
		io.WriteString(w, `{"access_token":"new","token_type":"Bearer","expires_in":7200,"refresh_token":"`+f.valid+`"}`)
	}
}

// newKeeper keeps, for session s on forge.example, a pair that ends at ends
// and is renewed at f with r1.
func newKeeper(t *testing.T, f *forge, ends time.Time) (*Keeper, *memory) {
	t.Helper()
	f.valid = "r1"
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	flow := oauthclient.Config{TokenURL: srv.URL + "/token", ClientID: "app", RotatesRefresh: true,
		RedirectURL: "https://mergepace.example/back",
		Client: &integration.Client{Name: "test", Title: "Forge", Retries: -1, Now: func() time.Time { return clock },
			HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Client().Transport}}}
	id := ID("s", "forge.example")
	m := &memory{rows: map[string][]byte{id: plain{}.Seal(SealID(id), Encode(oauthclient.Token{Access: "old", Refresh: "r1", Expiry: ends}))}}
	return &Keeper{Store: m, Sealer: plain{}, Now: func() time.Time { return clock },
		Flow: func(host string) (oauthclient.Config, bool) { return flow, host == "forge.example" }}, m
}

func TestTokenStillGoodIsUsed(t *testing.T) {
	t.Parallel()

	for _, ends := range []time.Time{clock.Add(time.Hour), {}} {
		f := &forge{}
		k, _ := newKeeper(t, f, ends)
		if got, err := k.Token(t.Context(), "s", "forge.example"); got != "old" || err != nil || f.calls != 0 {
			t.Errorf("ends %v: %q, %v after %d calls; want the kept one", ends, got, err, f.calls)
		}
	}
}

// Many requests at once find the token about to end: one renews it and the
// others use what it got, so no refresh token is used twice.
func TestTokenIsRenewedOnce(t *testing.T) {
	t.Parallel()

	f := &forge{}
	k, _ := newKeeper(t, f, clock.Add(early))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := k.Token(t.Context(), "s", "forge.example"); got != "new" || err != nil {
				t.Errorf("%q, %v", got, err)
			}
		})
	}
	wg.Wait()
	if f.calls != 1 {
		t.Errorf("renewed %d times", f.calls)
	}
}

// A person leaving the page doesn't stop a renewal that may already have
// used up the refresh token.
func TestRenewalOutlivesItsRequest(t *testing.T) {
	t.Parallel()

	k, _ := newKeeper(t, &forge{}, clock)
	ctx, cancel := context.WithCancel(t.Context())
	k.Store = leaving{k.Store, cancel}
	if got, err := k.Token(ctx, "s", "forge.example"); got != "new" || err != nil || ctx.Err() == nil {
		t.Errorf("%q, %v", got, err)
	}
}

func TestSignInAgain(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		session, host string
		change        func(f *forge, m *memory)
		kept          int
	}{
		"refused by the host": {"s", "forge.example", func(f *forge, _ *memory) { f.valid = "other" }, 0},
		"another session":     {"x", "forge.example", nil, 1},
		"no session":          {"", "forge.example", nil, 1},
		"a host not listed":   {"s", "gone.example", nil, 1},
		"one that doesn't open": {"s", "forge.example", func(_ *forge, m *memory) {
			m.rows[ID("s", "forge.example")] = plain{}.Seal(SealID("another"), `{"a":"theirs"}`)
		}, 1},
	} {
		f := &forge{}
		k, m := newKeeper(t, f, clock)
		if c.change != nil {
			c.change(f, m)
		}
		if got, err := k.Token(t.Context(), c.session, c.host); got != "" || !errors.Is(err, ErrSignInAgain) {
			t.Errorf("%s: %q, %v; want sign in again", name, got, err)
		}
		if len(m.rows) != c.kept {
			t.Errorf("%s: %d pairs kept, want %d", name, len(m.rows), c.kept)
		}
	}
}

// A host that is down gives no token and loses nothing: it works once the
// host is back.
func TestHostDownKeepsTheSignIn(t *testing.T) {
	t.Parallel()

	f := &forge{status: http.StatusBadGateway}
	k, _ := newKeeper(t, f, clock)
	if got, err := k.Token(t.Context(), "s", "forge.example"); got != "" || err == nil || errors.Is(err, ErrSignInAgain) {
		t.Fatalf("%q, %v; want an error that may pass", got, err)
	}
	f.status = 0
	if got, err := k.Token(t.Context(), "s", "forge.example"); got != "new" || err != nil {
		t.Errorf("once it is back: %q, %v", got, err)
	}
}

// The host answered but the new pair couldn't be saved: the old refresh
// token is used up, so no token is given and the person signs in again.
func TestUnsavedRenewalFailsClosed(t *testing.T) {
	t.Parallel()

	k, m := newKeeper(t, &forge{}, clock)
	m.saveErr = errors.New("database down")
	if got, err := k.Token(t.Context(), "s", "forge.example"); got != "" || !errors.Is(err, m.saveErr) {
		t.Fatalf("%q, %v; want no token", got, err)
	}
	m.saveErr = nil
	if got, err := k.Token(t.Context(), "s", "forge.example"); got != "" || !errors.Is(err, ErrSignInAgain) {
		t.Errorf("next: %q, %v; want sign in again", got, err)
	}
}

// leaving is a Store whose person leaves the page as a renewal begins.
type leaving struct {
	Store
	leave func()
}

func (l leaving) RenewHostToken(ctx context.Context, id string, renew func([]byte) ([]byte, bool, error)) (bool, error) {
	l.leave()
	return l.Store.RenewHostToken(ctx, id, renew)
}

// counting is a Store that says how many renewals ran at once: each would
// hold a database connection.
type counting struct {
	Store
	now, most atomic.Int32
}

func (c *counting) RenewHostToken(ctx context.Context, id string, renew func([]byte) ([]byte, bool, error)) (bool, error) {
	n := c.now.Add(1)
	defer c.now.Add(-1)
	for m := c.most.Load(); n > m && !c.most.CompareAndSwap(m, n); m = c.most.Load() {
	}
	runtime.Gosched()
	return c.Store.RenewHostToken(ctx, id, renew)
}

func TestOneRenewalAtATime(t *testing.T) {
	t.Parallel()

	k, _ := newKeeper(t, &forge{}, clock)
	c := &counting{Store: k.Store}
	k.Store = c
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { _, _ = k.Token(t.Context(), "s", "forge.example") })
	}
	wg.Wait()
	if got := c.most.Load(); got != 1 {
		t.Errorf("%d renewals at once", got)
	}

	// Waiting for a turn ends with the request.
	k, _ = newKeeper(t, &forge{}, clock)
	k.once.Do(func() { k.turn = make(chan struct{}, 1) })
	k.turn <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := k.Token(ctx, "s", "forge.example"); got != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("%q, %v", got, err)
	}
}
