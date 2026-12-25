package store

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/testdb"
)

// hostSession is a session signed in with a code host, with its sealed pair.
func hostSession(id string, pair []byte, created time.Time) auth.SavedSession {
	return auth.SavedSession{ID: id, Created: created, Expires: created.Add(12 * time.Hour), IdleUntil: created.Add(2 * time.Hour),
		Identity:  auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77", Display: "ana"},
		SignIns:   []access.SignIn{{Provider: "forge.example", At: created}},
		HostToken: pair}
}

func hostTokenSealer(t *testing.T) *secret.Sealer {
	t.Helper()
	s, err := secret.NewSealer(orgKeysTestKey)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The pair is saved with its session and goes with it, however it ends.
func TestHostTokenGoesWithItsSession(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	pair := hostTokenSealer(t).Seal("x", "pair")
	kept := func(session string) bool {
		t.Helper()
		_, ok, err := db.HostToken(ctx, hosttoken.ID(session, "forge.example"))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	var account int64
	for _, id := range []string{"a", "b", "c"} {
		var err error
		if account, err = db.SaveSignIn(ctx, hostSession(id, pair, now), 20); err != nil {
			t.Fatal(err)
		}
		if !kept(id) {
			t.Fatalf("session %s has no pair", id)
		}
	}
	if err := db.DeleteSignIn(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if kept("a") || !kept("b") {
		t.Error("signing out must end its own pair, and only that")
	}
	if _, err := db.EndIdentitySignIns(ctx, account, ghIdentity(1, "octo"), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if kept("b") || kept("c") {
		t.Error("a pair is left after signing out everywhere")
	}
}

// A session whose pair can't be kept isn't made.
func TestHostTokenUnsavedMakesNoSession(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.SaveSignIn(ctx, hostSession("a", []byte("not sealed"), now), 20); err == nil {
		t.Fatal("saved a pair that isn't sealed")
	}
	if _, ok, err := db.LoadSignIn(ctx, "a", now); ok || err != nil {
		t.Errorf("the session is there: %v, %v", ok, err)
	}
}

// Two server copies renew one pair: the second waits for the first and is
// handed what it saved.
func TestRenewHostTokenOneAtATime(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	copies, ctx := []*DB{openTest(t, url), openTest(t, url)}, context.Background()
	s, id := hostTokenSealer(t), hosttoken.ID("a", "forge.example")
	if _, err := copies[0].SaveSignIn(ctx, hostSession("a", s.Seal(id, "old"), time.Now().UTC()), 20); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			found, err := copies[i%2].RenewHostToken(ctx, id, func(sealed []byte) ([]byte, bool, error) {
				got, err := s.Open(id, sealed)
				mu.Lock()
				seen[got]++
				mu.Unlock()
				if err != nil || got == "new" {
					return nil, false, err
				}
				return s.Seal(id, "new"), false, nil
			})
			if !found || err != nil {
				t.Errorf("renew: %v, %v", found, err)
			}
		})
	}
	wg.Wait()
	if seen["old"] != 1 || seen["new"] != 7 {
		t.Errorf("handed out %v, want the old pair once", seen)
	}
}

func TestRenewHostTokenDrops(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	id, pair := hosttoken.ID("a", "forge.example"), hostTokenSealer(t).Seal("x", "pair")
	if _, err := db.SaveSignIn(ctx, hostSession("a", pair, time.Now().UTC()), 20); err != nil {
		t.Fatal(err)
	}
	down, refused := errors.New("down"), errors.New("refused")
	for _, c := range []struct {
		drop bool
		err  error
		left bool
	}{{false, down, true}, {true, refused, false}} {
		found, err := db.RenewHostToken(ctx, id, func([]byte) ([]byte, bool, error) { return nil, c.drop, c.err })
		if !found || !errors.Is(err, c.err) {
			t.Errorf("renew: %v, %v; want %v", found, err, c.err)
		}
		if _, ok, err := db.HostToken(ctx, id); ok != c.left || err != nil {
			t.Errorf("after %v: kept %v, %v; want %v", c.err, ok, err, c.left)
		}
	}
	found, err := db.RenewHostToken(ctx, id, func([]byte) ([]byte, bool, error) {
		t.Error("renewed a pair that is gone")
		return nil, false, nil
	})
	if found || err != nil {
		t.Errorf("a pair that is gone: %v, %v", found, err)
	}
}

// Another code host's sign-in is kept beside a GitHub session of the same
// account, and only there; unlinking it leaves the session without it.
func TestAddHostSignIn(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	sealer := hostTokenSealer(t)
	session := func(id string, user int64) int64 {
		t.Helper()
		account, err := db.SaveSignIn(ctx, auth.SavedSession{ID: id, User: auth.User{ID: user, Login: "u" + id}, Token: sealer.Seal("t", "token"), Created: now,
			Expires: now.Add(time.Hour), Identity: auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: strconv.FormatInt(user, 10), Display: "u" + id}}, 20)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	mine, other := session("mine", 1), session("other", 2)
	forge := auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77", Display: "ana"}
	si, pair := access.SignIn{Provider: "forge.example", Tenant: "https://forge.example", At: now}, sealer.Seal("p", "pair")
	add := func(name, id string, account int64, who auth.Identity, want bool) {
		t.Helper()
		kept, err := db.AddHostSignIn(ctx, id, account, who, si, pair)
		if err != nil || kept != want {
			t.Errorf("%s: %v, %v; want %v", name, kept, err, want)
		}
		if _, ok, err := db.HostToken(ctx, hosttoken.ID(id, "forge.example")); err != nil || ok != want {
			t.Errorf("%s: token kept %v, %v; want %v", name, ok, err, want)
		}
	}
	add("before it is linked", "mine", mine, forge, false)
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: mine, Identity: forge, Now: now}); err != nil {
		t.Fatal(err)
	}
	add("another account's session", "other", other, forge, false)
	add("another account's session, asked for this one", "other", mine, forge, false)
	stranger := forge
	stranger.Subject = "78"
	add("somebody else there", "mine", mine, stranger, false)
	add("no session", "gone", mine, forge, false)
	add("linked", "mine", mine, forge, true)
	add("signed in again", "mine", mine, forge, true)

	list, err := db.AccountIdentities(ctx, mine)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v, %v", list, err)
	}
	if _, err := db.UnlinkIdentity(ctx, mine, list[1].ID, list[0].Identity, now); err != nil {
		t.Fatal(err)
	}
	if s, ok, err := db.LoadSignIn(ctx, "mine", now); !ok || err != nil || s.User.ID != 1 || len(s.SignIns) > 1 {
		t.Errorf("the GitHub session after unlinking: %+v, %v, %v", s, ok, err)
	}
	if _, ok, _ := db.HostToken(ctx, hosttoken.ID("mine", "forge.example")); ok {
		t.Error("the token outlived its unlinked sign-in")
	}
}
