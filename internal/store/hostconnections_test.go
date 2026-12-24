package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// connectSite is a database with an organization that the code account 4 on
// forge.example is linked to, and an account signed in with that host.
type connectSite struct {
	*DB
	org     string
	account int64
	by      workspaces.Person
	pair    []byte
	key     []byte
}

func newConnectSite(t *testing.T) *connectSite {
	t.Helper()
	db, ctx := testDB(t), context.Background()
	s := &connectSite{DB: db, by: workspaces.Person{ID: "77", Login: "ana"}}
	sealer := hostTokenSealer(t)
	s.pair, s.key = sealer.Seal("p", "pair"), sealer.Seal("k", "key")
	var err error
	if s.account, err = db.SaveSignIn(ctx, hostSession("a", s.pair, time.Now().UTC()), 20); err != nil {
		t.Fatal(err)
	}
	o, err := db.MakeWorkspace(ctx, "Acme", "acme", s.by)
	if err != nil {
		t.Fatal(err)
	}
	s.org = o.ID
	if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "forge.example", OwnerID: "4", Login: "acme"}, s.by); err != nil {
		t.Fatal(err)
	}
	return s
}

// group is the connection of the group with this ID and these repositories.
func (s *connectSite) group(id string, repos ...string) hostconnect.Connection {
	c := hostconnect.Connection{Host: "forge.example", GroupID: id, GroupPath: "acme/" + id, OwnerID: "4", Account: s.account, Login: "ana",
		Made: time.Unix(1_800_000_000, 0).UTC()}
	for _, r := range repos {
		c.Repos = append(c.Repos, hostconnect.Repo{ID: r, Path: "acme/" + id + "/" + r})
	}
	return c
}

func (s *connectSite) save(t *testing.T, c hostconnect.Connection) {
	t.Helper()
	if err := s.SaveHostConnection(context.Background(), c, s.pair, s.key); err != nil {
		t.Fatal(err)
	}
}

// ofRepo is the group that has a repository, "" for none.
func (s *connectSite) ofRepo(t *testing.T, repo string) string {
	t.Helper()
	c, ok, err := s.HostConnectionOfRepo(context.Background(), "forge.example", repo)
	if err != nil || ok != (c.GroupID != "") {
		t.Fatalf("connection of %s: %+v, %v, %v", repo, c, ok, err)
	}
	return c.GroupID
}

func TestHostConnectionSavedAndRead(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	want := s.group("5", "70", "71")
	s.save(t, want)
	s.save(t, s.group("6", "80"))
	got, err := s.HostConnections(ctx, "forge.example", "4")
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	got[0].Made = got[0].Made.UTC()
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("read %+v, want %+v", got[0], want)
	}
	if s.ofRepo(t, "71") != "5" || s.ofRepo(t, "80") != "6" || s.ofRepo(t, "99") != "" {
		t.Error("a repository's connection is wrong")
	}
	if c, ok, err := s.HostConnectionOfRepo(ctx, "other.example", "71"); ok || err != nil {
		t.Errorf("the same ID on another host: %+v, %v", c, err)
	}
	if ok, err := s.DeleteHostConnection(ctx, want.ID()); !ok || err != nil || s.ofRepo(t, "71") != "" || s.ofRepo(t, "80") != "6" {
		t.Errorf("disconnected: %v, %v", ok, err)
	}
	if ok, err := s.DeleteHostConnection(ctx, want.ID()); ok || err != nil {
		t.Errorf("disconnected twice: %v, %v", ok, err)
	}
}

func TestHostConnectionRefused(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	s.save(t, s.group("5", "70"))
	unlinked := s.group("6", "80")
	unlinked.OwnerID = "9"
	for name, c := range map[string]struct {
		conn hostconnect.Connection
		pair []byte
		want error
	}{
		"a group whose owner isn't linked":   {unlinked, s.pair, hostconnect.ErrNotLinked},
		"a repository of another connection": {s.group("6", "80", "70"), s.pair, hostconnect.ErrRepoTaken},
		"no repository":                      {s.group("6"), s.pair, hostconnect.ErrRepos},
		"a pair that isn't sealed":           {s.group("6", "80"), []byte("plain"), nil},
	} {
		err := s.SaveHostConnection(ctx, c.conn, c.pair, s.key)
		if err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if s.ofRepo(t, "80") != "" || s.ofRepo(t, "70") != "5" {
			t.Errorf("%s: something was saved", name)
		}
	}
}

// Refused by the host, a connection has no token any more and says since
// when; its repositories stay. Connecting again brings it back, with the
// repositories picked then and the hook key its webhooks already have.
func TestHostConnectionEndsAndIsConnectedAgain(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	c := s.group("5", "70", "71")
	s.save(t, c)
	tokens := s.HostConnectionTokens()
	next := hostTokenSealer(t).Seal("p", "next")
	if found, err := tokens.RenewHostToken(ctx, c.ID(), func([]byte) ([]byte, bool, error) { return next, false, nil }); !found || err != nil {
		t.Fatalf("renew: %v, %v", found, err)
	}
	if got, ok, err := tokens.HostToken(ctx, c.ID()); !ok || err != nil || string(got) != string(next) {
		t.Fatalf("the renewed pair wasn't kept: %v, %v", ok, err)
	}
	if found, err := tokens.RenewHostToken(ctx, c.ID(), func([]byte) ([]byte, bool, error) { return nil, true, hosttoken.ErrSignInAgain }); !found || !errors.Is(err, hosttoken.ErrSignInAgain) {
		t.Fatalf("refused: %v, %v", found, err)
	}
	if _, ok, err := tokens.HostToken(ctx, c.ID()); ok || err != nil {
		t.Errorf("a refused connection still has a token: %v, %v", ok, err)
	}
	if got, ok, err := s.HostConnectionOfRepo(ctx, "forge.example", "70"); !ok || err != nil || got.Ended.IsZero() || len(got.Repos) != 2 {
		t.Errorf("ended: %+v, %v, %v", got, ok, err)
	}

	again := s.group("5", "71", "72")
	if err := s.SaveHostConnection(ctx, again, s.pair, hostTokenSealer(t).Seal("k", "another key")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.HostConnectionOfRepo(ctx, "forge.example", "72"); !ok || err != nil || !got.Ended.IsZero() || !reflect.DeepEqual(got.Repos, again.Repos) {
		t.Errorf("connected again: %+v, %v, %v", got, ok, err)
	}
	if s.ofRepo(t, "70") != "" {
		t.Error("a repository left out is still connected")
	}
	if key, ok, err := s.HostHookKey(ctx, c.ID()); !ok || err != nil || string(key) != string(s.key) {
		t.Errorf("the hook key changed: %v, %v", ok, err)
	}
}

// Unlinking the group's owner, deleting the organization or deleting the
// account that connected it takes the connection and its tokens with it.
func TestHostConnectionGoesWithItsLink(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(s *connectSite) error{
		"unlinked": func(s *connectSite) error {
			return s.UnlinkWorkspaceSource(context.Background(), s.org, workspaces.Account{Host: "forge.example", OwnerID: "4"}, s.by)
		},
		"organization deleted": func(s *connectSite) error { return s.DeleteWorkspace(context.Background(), s.org, s.by) },
		"account deleted": func(s *connectSite) error {
			_, err := s.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, s.account)
			return err
		},
	} {
		s := newConnectSite(t)
		c := s.group("5", "70")
		s.save(t, c)
		if err := end(s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok, err := s.HostHookKey(context.Background(), c.ID()); ok || err != nil || s.ofRepo(t, "70") != "" {
			t.Errorf("%s: the connection is left (%v, %v)", name, ok, err)
		}
	}
}

// An account that connected a group isn't merged away when its sign-in is
// linked to another account: the connection would go with it.
func TestHostConnectionKeepsItsAccount(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	made := func() (yes bool) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
			yes, err = companyAccountMade(ctx, tx, s.account)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if made() {
		t.Error("an account that made nothing")
	}
	s.save(t, s.group("5", "70"))
	if !made() {
		t.Error("the account that connected a group counts as having made nothing")
	}
}
