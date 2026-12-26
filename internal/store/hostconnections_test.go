package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsource"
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
	if _, err := s.SaveHostConnection(context.Background(), c, s.pair, s.key, s.by); err != nil {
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
	got, err := s.HostConnections(ctx, "forge.example", []string{"4"})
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
	if ok, err := s.DeleteHostConnection(ctx, want.ID(), s.by); !ok || err != nil || s.ofRepo(t, "71") != "" || s.ofRepo(t, "80") != "6" {
		t.Errorf("disconnected: %v, %v", ok, err)
	}
	if ok, err := s.DeleteHostConnection(ctx, want.ID(), s.by); ok || err != nil {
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
		_, err := s.SaveHostConnection(ctx, c.conn, c.pair, s.key, s.by)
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
	if _, err := s.SaveHostConnection(ctx, again, s.pair, hostTokenSealer(t).Seal("k", "another key"), s.by); err != nil {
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
			return s.DeleteCompanyAccount(context.Background(), s.account, time.Now().UTC())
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
// linked to another account: the connection would go with it. The link is
// refused, saying what to do, and nothing moves or is deleted.
func TestHostConnectionKeepsItsAccount(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	octo, err := s.SaveSignIn(ctx, session("gh", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	req := LinkRequest{Account: octo, Identity: hostSession("a", nil, now).Identity, Move: true, Now: now}
	if _, err := s.CheckLink(ctx, req); err != nil {
		t.Fatalf("an account that connected nothing: %v", err)
	}
	c := s.group("5", "70")
	s.save(t, c)
	if _, err := s.CheckLink(ctx, req); !errors.Is(err, ErrIdentityElsewhereConnected) {
		t.Fatalf("check: %v", err)
	}
	_, err = s.LinkIdentity(ctx, req)
	if !errors.Is(err, ErrIdentityElsewhere) || !errors.Is(err, ErrIdentityElsewhereConnected) ||
		!strings.Contains(err.Error(), "press Disconnect on its Connect a group page") || strings.Contains(err.Error(), "GitHub") {
		t.Fatalf("link: %v", err)
	}
	if n := countRows(t, s.DB, `SELECT count(*) FROM identities WHERE account_id = $1`, s.account); n != 1 {
		t.Error("the refused identity moved")
	}
	if _, ok, err := s.HostHookKey(ctx, c.ID()); !ok || err != nil || s.ofRepo(t, "70") != "5" {
		t.Errorf("the connection went (%v, %v)", ok, err)
	}
}

// Connecting and disconnecting are in the organization's history, by whoever
// did it; deleting their account takes their name out of it and off what they
// made, by their ID on their host, never GitHub's account with that number.
func TestHostConnectionHistory(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	s.by = workspaces.Person{ID: hostconnect.PersonID("forge.example", "77"), Login: "ana"}
	mine, err := s.MakeWorkspace(ctx, "Mine", "mine", s.by)
	if err != nil {
		t.Fatal(err)
	}
	c := s.group("5", "70", "71")
	s.save(t, c)
	if _, err := s.DeleteHostConnection(ctx, c.ID(), s.by); err != nil {
		t.Fatal(err)
	}
	history := func() (out []string) {
		t.Helper()
		rows, err := s.pool.Query(ctx, `SELECT by_login || ': ' || summary FROM audit WHERE level_key = $1 AND what LIKE 'group %' ORDER BY id`, s.org)
		if err != nil {
			t.Fatal(err)
		}
		if out, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got, want := history(), []string{"ana: Connected acme/5 on forge.example (repositories: 2).", "ana: Disconnected acme/5 on forge.example."}; !reflect.DeepEqual(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}
	if err := s.DeleteCompanyAccount(ctx, s.account, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, line := range history() {
		if !strings.HasPrefix(line, DeletedAccount+": ") {
			t.Errorf("after deleting the account: %q", line)
		}
	}
	got, err := s.WorkspaceByID(ctx, mine.ID)
	if err != nil || got.MadeBy.Login != DeletedAccount {
		t.Errorf("made by %+v, %v", got.MadeBy, err)
	}
	// The site's own was made by GitHub's account 77: another person.
	if got, err := s.WorkspaceByID(ctx, s.org); err != nil || got.MadeBy.Login != "ana" {
		t.Errorf("another person's organization: made by %+v, %v", got.MadeBy, err)
	}
}

func TestHostPicksAreTakenOnceInTime(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC()
	keep := func(id string, expires time.Time) {
		t.Helper()
		if err := db.KeepHostPicks(ctx, id, []byte(id), now, expires); err != nil {
			t.Fatal(err)
		}
	}
	keep("late", now.Add(-time.Second))
	if _, ok, err := db.TakeHostPicks(ctx, "late", now); ok || err != nil {
		t.Errorf("expired: %v, %v", ok, err)
	}
	keep("swept", now.Add(-time.Second))
	keep("good", now.Add(time.Minute))
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM host_connect_picks`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d kept, %v; want the expired one swept", left, err)
	}
	if got, ok, err := db.TakeHostPicks(ctx, "good", now); !ok || err != nil || string(got) != "good" {
		t.Errorf("taken %q, %v, %v", got, ok, err)
	}
	if _, ok, err := db.TakeHostPicks(ctx, "good", now); ok || err != nil {
		t.Errorf("taken twice: %v, %v", ok, err)
	}
}

// A repository's webhook is looked at when it is due, by one server copy;
// changing the group keeps how those that stay are, and answers those left
// out; a connection that ended has none due.
func TestHostHooks(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	c := s.group("5", "70", "71")
	s.save(t, c)
	take := func(connection string, at time.Time) map[string]hosthooks.Due {
		t.Helper()
		list, err := s.TakeDueHostHooks(ctx, connection, at, at.Add(10*time.Minute), time.Time{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]hosthooks.Due{}
		for _, d := range list {
			out[d.RepoID] = d
		}
		return out
	}
	missing := func() []hostconnect.Missing {
		t.Helper()
		m, err := s.HostHooksMissing(ctx, "forge.example", []string{"4"})
		if err != nil {
			t.Fatal(err)
		}
		return m["5"]
	}
	if got := take("another", now); len(got) != 0 {
		t.Errorf("another connection's: %v", got)
	}
	due := take(c.ID(), now)
	want := hosthooks.Due{Host: "forge.example", RepoID: "70", Connection: c.ID(), GroupID: "5", New: true, HookKey: s.key}
	if len(due) != 2 || !reflect.DeepEqual(due["70"], want) {
		t.Fatalf("due: %+v, want 71 and %+v", due, want)
	}
	if again := take("", now); len(again) != 0 {
		t.Errorf("handed out twice: %v", again)
	}
	set := func(d hosthooks.Due, at time.Time, problem string, next time.Time) {
		t.Helper()
		if err := s.SetHostHook(ctx, d, at, problem, next); err != nil {
			t.Fatal(err)
		}
	}
	if got := missing(); len(got) != 2 {
		t.Errorf("before any is added, missing %v", got)
	}
	set(due["70"], now, "", now.Add(24*time.Hour))
	set(due["71"], time.Time{}, "The host said no.", now.Add(time.Hour))
	if got := missing(); !reflect.DeepEqual(got, []hostconnect.Missing{{Path: "acme/5/71", Why: "The host said no."}}) {
		t.Errorf("missing %v", got)
	}
	if got := take("", now.Add(time.Hour)); len(got) != 1 || !got["71"].New {
		t.Errorf("an hour later: %v", got)
	}

	out, err := s.SaveHostConnection(ctx, s.group("5", "70", "72"), s.pair, s.key, s.by)
	if err != nil || !reflect.DeepEqual(out, []hostconnect.Repo{{ID: "71", Path: "acme/5/71"}}) {
		t.Fatalf("left out %v, %v", out, err)
	}
	if got := take("", now); len(got) != 2 || got["70"].New || !got["72"].New {
		t.Errorf("after a change: %+v; want 70 as it was and 72 new", got)
	}
	set(due["71"], now, "", now) // left out meanwhile: nothing to say it on

	if k, ok, err := s.HostHookKeyOfRepo(ctx, "forge.example", "72"); k.Connection != c.ID() || k.Path != "acme/5/72" || string(k.Key) != string(s.key) || !ok || err != nil {
		t.Errorf("the key: %q of %q, %v, %v", k.Connection, k.Path, ok, err)
	}
	if paths, err := s.ConnectedPaths(ctx, "forge.example", []string{"72", "71", "70", "99"}); err != nil || !slices.Equal(paths, []string{"acme/5/70", "acme/5/72"}) {
		t.Errorf("connected: %q, %v; want neither the one left out nor one nobody has", paths, err)
	}
	if paths, err := s.ConnectedPaths(ctx, "other.example", []string{"70"}); err != nil || len(paths) != 0 {
		t.Errorf("another host's repository 70: %q, %v", paths, err)
	}
	if _, ok, err := s.HostHookKeyOfRepo(ctx, "forge.example", "71"); ok || err != nil {
		t.Errorf("a repository left out has a key: %v, %v", ok, err)
	}
	if _, err := s.HostConnectionTokens().RenewHostToken(ctx, c.ID(), func([]byte) ([]byte, bool, error) { return nil, true, nil }); err != nil {
		t.Fatal(err)
	}
	if got := take("", now.Add(48*time.Hour)); len(got) != 0 {
		t.Errorf("a connection that ended has %v due", got)
	}
}

// A group with nothing happening since activeSince has no webhook due unless
// it is asked for by name; connecting it, an event or a visit wakes it, and a
// burst of them writes once an hour.
func TestQuietGroupsAreLeftAlone(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	c := s.group("5", "70")
	s.save(t, c)
	made := c.Made // when it was connected: active then
	week := 7 * 24 * time.Hour
	due := func(connection string, now time.Time) int {
		t.Helper()
		// Taken for no time at all, so each call sees them due again.
		list, err := s.TakeDueHostHooks(ctx, connection, now, now, now.Add(-week), 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if got := due("", made.Add(week)); got != 1 {
		t.Errorf("a week after connecting: %d due, want 1", got)
	}
	later := made.Add(week + time.Hour)
	if got := due("", later); got != 0 {
		t.Errorf("quiet for over a week: %d due, want none", got)
	}
	if got := due(c.ID(), later); got != 1 {
		t.Errorf("asked for by name: %d due, want 1", got)
	}
	active := func(at time.Time) {
		t.Helper()
		if err := s.HostConnectionsActive(ctx, []string{c.ID(), "another"}, at); err != nil {
			t.Fatal(err)
		}
	}
	active(later)
	if got := due("", later.Add(week)); got != 1 {
		t.Errorf("after an event: %d due, want 1", got)
	}
	// Within the hour: nothing written, so it is a week from the first.
	active(later.Add(30 * time.Minute))
	if got := due("", later.Add(week+time.Minute)); got != 0 {
		t.Errorf("a second event in the hour moved it: %d due", got)
	}
	// Connecting it again wakes it too.
	c.Made = later.Add(3 * week)
	s.save(t, c)
	if got := due("", c.Made.Add(time.Hour)); got != 1 {
		t.Errorf("connected again: %d due, want 1", got)
	}
	if err := s.HostConnectionsActive(ctx, nil, later); err != nil {
		t.Errorf("none: %v", err)
	}
}

// Two organizations here have an owner called acme, one on GitHub and one on
// another host. Connecting that host's changes nothing for GitHub's: whose it
// is, its key, its repositories and what deleting the other one takes.
func TestOwnersWithOneNameOnTwoHosts(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme')`)
	theirs, err := s.MakeWorkspace(ctx, "Theirs", "theirs", workspaces.Person{ID: alice.ID, Login: alice.Login})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LinkWorkspaceSource(ctx, theirs.ID, workspaces.Account{Host: "github.com", OwnerID: "100"}, workspaces.Person{ID: alice.ID, Login: alice.Login}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.TakeOnRepo(ctx, "acme/app", now, true); err != nil {
		t.Fatalf("take on: %v, %v", ok, err)
	}
	if _, _, err := s.AddOrgKey(ctx, "acme", "key-theirs", []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		var org string
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(org_id_of_login('acme')::text, 'nobody')`).Scan(&org); err != nil || org != theirs.ID {
			t.Errorf("%s: acme is %s, %v; want GitHub's", when, org, err)
		}
		if id, _, ok, err := s.OrgKey(ctx, "acme"); id != "key-theirs" || !ok || err != nil {
			t.Errorf("%s: its key is %q, %v, %v", when, id, ok, err)
		}
		if err := s.pool.QueryRow(ctx, `SELECT coalesce((SELECT org_id::text FROM org_repos WHERE repo = 'acme/app'), 'none')`).Scan(&org); err != nil || org != theirs.ID {
			t.Errorf("%s: its repository is %s's, %v", when, org, err)
		}
	}
	check("before")
	c := s.group("5", "70")
	s.save(t, c)
	check("connected")
	var org string
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(org_id_of_login('forge.example:acme')::text, 'nobody')`).Scan(&org); err != nil || org != s.org {
		t.Errorf("the other host's acme is %s, %v; want its own organization", org, err)
	}

	asked, err := s.DeleteWorkspaceWithData(ctx, s.org, s.by, now)
	if err != nil || len(asked) != 1 || asked[0].Org != "forge.example:acme" {
		t.Fatalf("deletions asked: %+v, %v", asked, err)
	}
	for range 200 {
		d, ok, err := s.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !ok || !d.Finished.IsZero() {
			break
		}
	}
	check("the other one deleted")
	if s.ofRepo(t, "70") != "" {
		t.Error("the other one's connection is left")
	}
}

// A connected repository is found by its path in any case, on its own host
// only, and never when two repositories could be meant.
func TestConnectedRepoByPath(t *testing.T) {
	t.Parallel()
	s, ctx := newConnectSite(t), context.Background()
	s.save(t, s.group("5", "70", "71"))
	twice := s.group("6", "80", "81")
	twice.Repos[1].Path = "ACME/6/80"
	s.save(t, twice)
	for _, c := range []struct{ host, path, repo string }{
		{"forge.example", "acme/5/71", "71"},
		{"forge.example", "Acme/5/71", "71"},
		{"other.example", "acme/5/71", ""},
		{"forge.example", "acme/5", ""},
		{"forge.example", "acme/6/80", ""},
	} {
		want := hostsource.Found{}
		if c.repo != "" {
			want = hostsource.Found{RepoID: c.repo, GroupID: "5", OwnerID: "4"}
		}
		if got, ok, err := s.ConnectedRepo(ctx, c.host, c.path); err != nil || got != want || ok != (c.repo != "") {
			t.Errorf("%s on %s: %+v, %v, %v; want %+v", c.path, c.host, got, ok, err, want)
		}
	}
}

// queryCounter counts the statements a pool sends.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}
func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Reading an owner's groups asks the database the same number of times for
// one group as for many.
func TestHostConnectionsReadInTheSameQueries(t *testing.T) {
	t.Parallel()
	s := newConnectSite(t)
	cfg := s.pool.p.Config()
	n := &queryCounter{}
	cfg.ConnConfig.Tracer = n
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	counted := &DB{pool: poolRef{p: pool}}
	read := func(want int) int64 {
		t.Helper()
		n.n.Store(0)
		got, err := counted.HostConnections(context.Background(), "forge.example", []string{"4"})
		if err != nil || len(got) != want {
			t.Fatalf("%d groups, %v; want %d", len(got), err, want)
		}
		return n.n.Load()
	}
	s.save(t, s.group("50", "501", "502"))
	one := read(1)
	for _, id := range []string{"51", "52", "53", "54"} {
		s.save(t, s.group(id, id+"1", id+"2"))
	}
	if many := read(5); many != one {
		t.Errorf("one group took %d statements, five took %d", one, many)
	}
}

// A person who made an organization, or was granted Admin on one, is its
// Admin; at most two come back.
func TestAdminWorkspaces(t *testing.T) {
	t.Parallel()
	s := newConnectSite(t)
	ctx := context.Background()
	got, err := s.AdminWorkspaces(ctx, s.by, s.account)
	if err != nil || len(got) != 1 || got[0].ID != s.org {
		t.Fatalf("their maker: %+v, %v", got, err)
	}
	other := workspaces.Person{ID: "88", Login: "bo"}
	if got, err := s.AdminWorkspaces(ctx, other, s.account+100); err != nil || len(got) != 0 {
		t.Fatalf("someone else: %+v, %v", got, err)
	}
	if got, err := s.AdminWorkspaces(ctx, workspaces.Person{}, s.account+100); err != nil || len(got) != 0 {
		t.Fatalf("no one: %+v, %v", got, err)
	}
	for _, name := range []string{"Two", "Three"} {
		if _, err := s.MakeWorkspace(ctx, name, strings.ToLower(name), s.by); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.AdminWorkspaces(ctx, s.by, s.account); err != nil || len(got) != 2 {
		t.Fatalf("three made: %d, %v", len(got), err)
	}
}

// A person's sign-ins on another host are found from their user ID on the main
// one, through the account both are on.
func TestLinkedAccounts(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC()
	github := func(user, issuer string) int64 {
		t.Helper()
		id, _ := strconv.ParseInt(user, 10, 64)
		account, err := db.SaveSignIn(ctx, auth.SavedSession{ID: issuer + user, User: auth.User{ID: id, Login: "u" + user}, Token: hostTokenSealer(t).Seal("t", "token"), Created: now,
			Expires: now.Add(time.Hour), Identity: auth.Identity{Provider: auth.ProviderGitHub, Issuer: issuer, Subject: user, Display: "u" + user}}, 20)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	link := func(account int64, host, subject string) {
		t.Helper()
		if _, err := db.LinkIdentity(ctx, LinkRequest{Account: account, Now: now, Identity: auth.Identity{Provider: host, Issuer: "https://" + host, Subject: subject, Display: "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	one, two := github("1", "https://github.com"), github("77", "https://github.com")
	link(one, "forge.example", "77")
	link(one, "forge.example", "78")
	link(one, "other.example", "9")
	link(two, "forge.example", "1")
	for _, c := range []struct {
		user int64
		host string
		want []string
	}{{1, "forge.example", []string{"77", "78"}}, {1, "other.example", []string{"9"}}, {77, "forge.example", []string{"1"}}, {77, "other.example", nil}, {5, "forge.example", nil}} {
		if got, err := db.LinkedAccounts(ctx, c.user, c.host); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%d on %s: %q, %v; want %q", c.user, c.host, got, err, c.want)
		}
	}
	for _, c := range []struct {
		host     string
		accounts []string
		want     []int64
	}{{"forge.example", []string{"77", "78"}, []int64{1}}, {"forge.example", []string{"1", "77"}, []int64{1, 77}}, {"other.example", []string{"77"}, nil}, {"forge.example", nil, nil}} {
		if got, err := db.LinkedUsers(ctx, c.host, c.accounts); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("who linked %q on %s: %v, %v; want %v", c.accounts, c.host, got, err, c.want)
		}
	}
	github("1", "https://github.moved.example")
	if got, err := db.LinkedAccounts(ctx, 1, "forge.example"); err == nil {
		t.Errorf("a user on two accounts: %q", got)
	}
}
