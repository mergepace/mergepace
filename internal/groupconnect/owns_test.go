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
