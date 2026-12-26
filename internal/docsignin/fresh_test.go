package docsignin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// memory is one saved connection, sealed as plain JSON.
type memory struct {
	mu      sync.Mutex
	c       store.Connection
	refused int
}

func (m *memory) LevelConnection(context.Context, string, string, string) (store.Connection, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.c, true, nil
}

func (m *memory) SetConnectionSecret(_ context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != m.c.ID || string(before) != string(m.c.SealedSecret) {
		return false, nil
	}
	m.c.SealedSecret, m.c.SecretsSet, m.c.ChangedBy, m.c.Changed = sealed, set, by, at
	return true, nil
}

func (m *memory) MarkConnectionRefused(context.Context, string, time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refused++
	return nil
}

func sealedOf(secrets map[string]string) []byte { b, _ := json.Marshal(secrets); return b }

// keeper renews against x's fake; refresh answers each refresh call.
func keeper(t *testing.T, x *fixture, now time.Time, refresh http.HandlerFunc) (*docsignin.Keeper, *memory, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	x.f.Serve(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		refresh(w, r)
	})
	tok := integration.SignedInTokens{Access: "OLDACCESS", Refresh: "fakerefresh", Expiry: now.Add(30 * time.Second)}
	secrets := map[string]string{"sign_in": tok.Encode()}
	m := &memory{c: store.Connection{ID: "c-1", Level: "org", LevelID: "host.example:5", Integration: "docs",
		SealedSecret: sealedOf(secrets), ChangedBy: "ana", Changed: now.Add(-time.Hour)}}
	k := &docsignin.Keeper{Handler: x.h, Store: func() docsignin.RenewStore { return m },
		Open: func(_ context.Context, c store.Connection) (map[string]string, error) {
			out := map[string]string{}
			return out, json.Unmarshal(c.SealedSecret, &out)
		},
		Seal: func(_ context.Context, _ store.Connection, s map[string]string) ([]byte, error) {
			return sealedOf(s), nil
		},
		Now: func() time.Time { return now }}
	return k, m, &calls
}

func renewed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"access_token":"NEWACCESS","token_type":"Bearer","expires_in":3600}`))
}

// An access token about to end is renewed once however many reads ask at
// once, saved sealed, and who changed the connection stays as it was.
func TestFreshRenewsOneAtATime(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	now := kitNow
	k, m, calls := keeper(t, x, now, renewed)
	start := m.c
	opened, _ := k.Open(context.Background(), start)
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := k.Fresh(context.Background(), start, opened)
			if err != nil {
				t.Error(err)
				return
			}
			tok, _ := integration.DecodeSignedIn(s["sign_in"])
			got[i] = tok.Access
		}()
	}
	wg.Wait()
	for _, a := range got {
		if a != "NEWACCESS" {
			t.Errorf("reads got %v", got)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("%d renewals, want 1", calls.Load())
	}
	saved, _ := k.Open(context.Background(), m.c)
	tok, _ := integration.DecodeSignedIn(saved["sign_in"])
	if tok.Access != "NEWACCESS" || tok.Refresh != "fakerefresh" || m.c.ChangedBy != "ana" || !m.c.Changed.Equal(now.Add(-time.Hour)) {
		t.Errorf("saved %v, changed by %s at %v", tok.Expiry, m.c.ChangedBy, m.c.Changed)
	}
	// Fresh now: no call.
	if _, err := k.Fresh(context.Background(), m.c, saved); err != nil || calls.Load() != 1 {
		t.Errorf("a fresh token was renewed again: %v, %d", err, calls.Load())
	}
}

// A renewal the service refuses marks the connection refused and gives the
// secrets as they were (the read is refused and says so); no token is in an
// error.
func TestFreshRefusedMarksTheConnection(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	now := kitNow
	k, m, _ := keeper(t, x, now, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	opened, _ := k.Open(context.Background(), m.c)
	s, err := k.Fresh(context.Background(), m.c, opened)
	tok, _ := integration.DecodeSignedIn(s["sign_in"])
	if err != nil || tok.Access != "OLDACCESS" || m.refused != 1 {
		t.Errorf("refused renewal: %v, %v, marked %d", err, tok.Access, m.refused)
	}
	// Google down: an error in plain words, nothing saved, no token in it.
	k2, m2, _ := keeper(t, x, now, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "fakerefresh", http.StatusBadGateway) })
	before := string(m2.c.SealedSecret)
	opened, _ = k2.Open(context.Background(), m2.c)
	if _, err := k2.Fresh(context.Background(), m2.c, opened); err == nil || strings.Contains(err.Error(), "fakerefresh") || strings.Contains(err.Error(), "OLDACCESS") {
		t.Errorf("down: %v", err)
	}
	if string(m2.c.SealedSecret) != before {
		t.Error("a failed renewal saved something")
	}
}

// A connection of a source this server signs in to none, or with no
// sign-in kept, is given as it is.
func TestFreshLeavesOthersAlone(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	now := kitNow
	k, m, calls := keeper(t, x, now, renewed)
	other := m.c
	other.Integration = "notion"
	opened, _ := k.Open(context.Background(), m.c)
	if s, err := k.Fresh(context.Background(), other, opened); err != nil || s["sign_in"] != opened["sign_in"] {
		t.Errorf("another source: %v", err)
	}
	if _, err := k.Fresh(context.Background(), m.c, map[string]string{"service_account": "{}"}); err != nil || calls.Load() != 0 {
		t.Errorf("no sign-in kept: %v, %d calls", err, calls.Load())
	}
}

// kitNow is the shared fake's clock (integrationtest), which stamps the
// renewed token's end: the keeper's clock is the same one.
var kitNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// A renewal that failed for a reason other than a refusal is told apart
// (ErrTryLater): the same fixed error, whatever the service answered.
func TestFreshFailureIsTryLater(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	k, m, _ := keeper(t, x, kitNow, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "fakerefresh", http.StatusBadGateway) })
	opened, _ := k.Open(context.Background(), m.c)
	_, err := k.Fresh(context.Background(), m.c, opened)
	if !errors.Is(err, docconnect.ErrTryLater) || strings.Contains(err.Error(), "fakerefresh") || strings.Contains(err.Error(), "OLDACCESS") {
		t.Errorf("down: %v", err)
	}
}
