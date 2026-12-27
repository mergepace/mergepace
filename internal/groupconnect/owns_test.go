package groupconnect

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// Who owns a group is asked of its own host, as the person signed in there:
// someone not signed in with it, or of a host this server doesn't list,
// owns nothing, and a host that doesn't answer is an error, never a yes.
func TestOwns(t *testing.T) {
	s := newSite(t)
	at := clock
	s.h.Now = func() time.Time { return at }
	ctx := context.Background()
	ask := func(session, host, id string, fresh bool) bool {
		t.Helper()
		yes, err := s.h.Owns(ctx, session, host, id, fresh)
		if err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if !ask("session", "forge.example", "11", true) || ask("session", "forge.example", "21", true) {
		t.Error("ana owns top (11) and only is a Maintainer in lone (21)")
	}
	if ask("session", "main.example", "11", true) || ask("", "forge.example", "11", true) || ask("session", "forge.example", "", true) {
		t.Error("another host, no session or no group is owned")
	}

	// A page uses an answer kept for five minutes; a change never does.
	s.owns = nil
	if !ask("session", "forge.example", "11", false) || ask("session", "forge.example", "11", true) {
		t.Error("the page's answer wasn't kept, or the change used it")
	}
	if ask("session", "forge.example", "11", false) {
		t.Error("the page kept the old answer after a newer one")
	}
	s.owns = []string{"11"}
	at = at.Add(ownsFor)
	if !ask("session", "forge.example", "11", false) {
		t.Error("the kept answer outlived its time")
	}

	at = at.Add(ownsFor)
	s.token = oauthclient.ErrSignInAgain
	if ask("session", "forge.example", "11", false) {
		t.Error("someone who isn't signed in there owns it")
	}
	s.token = errors.New("down")
	if yes, err := s.h.Owns(ctx, "session", "forge.example", "11", true); yes || err == nil {
		t.Errorf("host down: %v, %v; want an error", yes, err)
	}
	if yes, err := (*Handler)(nil).Owns(ctx, "session", "forge.example", "11", true); yes || err != nil {
		t.Errorf("no groups on this server: %v, %v", yes, err)
	}
}

// Kept never asks the host; Refresh reads behind the caller, once for many
// calls, and the answer is then kept.
func TestKeptAndRefresh(t *testing.T) {
	s := newSite(t)
	at := clock
	s.h.Now = func() time.Time { return at }
	if _, known, _ := s.h.Kept("session", "forge.example", "11"); known {
		t.Fatal("an answer kept before any read")
	}
	var queued []func()
	run := func(_ string, fn func()) { queued = append(queued, fn) }
	for range 3 {
		s.h.Refresh(run, "session", "forge.example", "11", time.Minute)
	}
	if len(queued) != 1 {
		t.Fatalf("%d reads started for 3 calls, want 1", len(queued))
	}
	queued[0]()
	yes, known, stale := s.h.Kept("session", "forge.example", "11")
	if !yes || !known || stale {
		t.Errorf("after the read: yes=%v known=%v stale=%v", yes, known, stale)
	}
	at = at.Add(ownsFor + time.Second)
	if _, _, stale := s.h.Kept("session", "forge.example", "11"); !stale {
		t.Error("an old answer isn't stale")
	}
	s.h.Refresh(run, "session", "forge.example", "11", time.Minute)
	if len(queued) != 2 {
		t.Error("a finished read blocks the next one")
	}
}
