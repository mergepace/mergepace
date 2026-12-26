package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

func testConnection(id, levelID string, now time.Time) Connection {
	return Connection{ID: id, Level: "repo", LevelID: levelID, Integration: "fake", Repo: "acme/app",
		Options: map[string]string{"team": "ABC"}, Scope: map[string]string{"teams": "ABC\nDEF"},
		Audience: ConnectionAudienceAdmins, AddedBy: "octo", At: now, ChangedBy: "octo", Changed: now}
}

// A connection keeps its options, scope and sealed secrets; a secret set
// meanwhile isn't lost; removing it removes its secrets.
func TestConnectionsRoundTrip(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sealer, err := secret.NewSealer("connections test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	c := testConnection("c-1", "github.com:41", now)
	c.SealedSecret = sealer.Seal(c.ID, `{"token":"t0p"}`)
	c.SecretsSet = map[string]SecretSet{"token": {At: now, By: "octo"}}
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := db.AddConnection(ctx, testConnection("c-2", "github.com:41", now)); !errors.Is(err, ErrConnectionTaken) {
		t.Errorf("a second connection to the same integration: %v", err)
	}
	got, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got.Options["team"] != "ABC" || got.Scope["teams"] != "ABC\nDEF" || got.Audience != "admins" || len(got.MayServe) != 0 ||
		!got.SecretsSet["token"].At.Equal(now) || got.SecretsSet["token"].By != "octo" || got.Repo != "acme/app" {
		t.Errorf("got %+v", got)
	}
	if plain, err := sealer.Open(got.ID, got.SealedSecret); err != nil || plain != `{"token":"t0p"}` {
		t.Errorf("open: %q, %v", plain, err)
	}
	var raw string
	if err := db.pool.QueryRow(ctx, `SELECT encode(sealed_secret, 'escape') FROM connections`).Scan(&raw); err != nil || strings.Contains(raw, "t0p") {
		t.Errorf("the plain secret is stored: %v", err)
	}
	if _, ok, _ := db.LevelConnection(ctx, "org", "github.com:41", "fake"); ok {
		t.Error("found at another level")
	}

	// Options change; secrets don't.
	got.Options = map[string]string{"team": "XYZ"}
	if ok, err := db.UpdateConnection(ctx, got); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// A secret set from what was read before: refused once another was
	// set meanwhile.
	newer := sealer.Seal(c.ID, `{"token":"two"}`)
	if ok, err := db.SetConnectionSecret(ctx, c.ID, got.SealedSecret, newer, nil, "octo", now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := db.SetConnectionSecret(ctx, c.ID, got.SealedSecret, sealer.Seal(c.ID, `{"token":"three"}`), nil, "octo", now); err != nil || ok {
		t.Errorf("a secret set over one changed meanwhile: %v, %v", ok, err)
	}
	if _, err := db.SetConnectionSecret(ctx, c.ID, newer, []byte("plain"), nil, "octo", now); err == nil {
		t.Error("an unsealed secret was saved")
	}
	list, err := db.LevelConnections(ctx, "repo", "github.com:41")
	if err != nil || len(list) != 1 || list[0].Options["team"] != "XYZ" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if plain, _ := sealer.Open(c.ID, list[0].SealedSecret); plain != `{"token":"two"}` {
		t.Errorf("secret = %q", plain)
	}

	if gone, ok, err := db.DeleteConnection(ctx, "repo", "github.com:41", "fake", false); err != nil || !ok || gone.ID != "c-1" {
		t.Fatal(gone, ok, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM connections`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left: %d, %v", n, err)
	}
	if ok, _ := db.UpdateConnection(ctx, got); ok {
		t.Error("a removed connection was updated")
	}
	if ok, _ := db.SetConnectionSecret(ctx, c.ID, nil, newer, nil, "octo", now); ok {
		t.Error("a removed connection got a secret")
	}
}

// What mustn't be saved is refused: a wider audience, too many or
// malformed repositories served, an unsealed secret.
func TestConnectionRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now()
	for _, change := range []func(*Connection){
		func(c *Connection) { c.Audience = "everyone" },
		func(c *Connection) { c.MayServe = []string{"acme"} },
		func(c *Connection) { c.MayServe = []string{"acme/web", "ACME/web"} },
		func(c *Connection) { c.MayServe = []string{"acme/web/x"} },
		func(c *Connection) { c.MayServe = []string{"acme/ web"} },
		func(c *Connection) {
			c.MayServe = make([]string, MaxMayServe+1)
			for i := range c.MayServe {
				c.MayServe[i] = fmt.Sprintf("acme/r%d", i)
			}
		},
		func(c *Connection) { c.SealedSecret = []byte("plain") },
		func(c *Connection) { c.ID = "l-1" },
		func(c *Connection) { c.Integration = "Bad Name" },
	} {
		c := testConnection("c-1", "github.com:41", now)
		change(&c)
		if err := db.AddConnection(ctx, c); err == nil {
			t.Errorf("%+v was added", c)
		}
	}
}

// Two adds at once can't pass the level's cap.
func TestConnectionsCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now()
	for i := range MaxLevelConnections - 1 {
		c := testConnection(fmt.Sprintf("c-%d", i), "github.com:41", now)
		c.Integration = fmt.Sprintf("fake%d", i)
		if err := db.AddConnection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			c := testConnection(fmt.Sprintf("c-x%d", i), "github.com:41", now)
			c.Integration = fmt.Sprintf("extra%d", i)
			errs[i] = db.AddConnection(ctx, c)
		})
	}
	wg.Wait()
	full := 0
	for _, err := range errs {
		if errors.Is(err, ErrConnectionsFull) {
			full++
		} else if err != nil {
			t.Error(err)
		}
	}
	if full != len(errs)-1 {
		t.Errorf("%d of %d adds refused as full, want all but one", full, len(errs))
	}
	// Another level isn't counted.
	if err := db.AddConnection(ctx, testConnection("c-other", "github.com:99", now)); err != nil {
		t.Error(err)
	}
}

// An organization's connections are among the sealed secrets deleted
// before the total is counted, and the secret stages end with the access
// keys cancelled (#346).
func TestOrgDeleteConnectionsWithSecrets(t *testing.T) {
	t.Parallel()
	conns := 0
	for _, st := range orgDeleteStages[:orgDeleteSecretStages] {
		if st.table == "connections" {
			conns++
		}
	}
	if conns != 2 {
		t.Errorf("%d connections stages among the secret stages, want 2 (by level key and by name)", conns)
	}
	if last := orgDeleteStages[orgDeleteSecretStages-1]; last.table != "agent_tokens" || last.cancel == "" {
		t.Errorf("the secret stages end with %s, not the access keys cancelled: update orgDeleteSecretStages", last.table)
	}
}

// A connection comes into use with its first call that worked; changes and
// secrets decided while it wasn't in use are refused once it is. "Revoke
// the secret" removes its secrets and records whether it was in use then,
// and a secret set from before the revoke is refused.
func TestConnectionInUseAndRevoked(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sealer, err := secret.NewSealer("connections test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	c := testConnection("c-1", "github.com:41", now)
	c.SealedSecret = sealer.Seal(c.ID, `{"token":"t0p"}`)
	c.MayServe = []string{"acme/app"}
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	read := func() Connection {
		t.Helper()
		got, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got
	}
	unused := read()
	if unused.InUse() || unused.FirstUsed != nil || unused.RevokedAt != nil || len(unused.MayServe) != 1 || !unused.Serves("ACME/App") || unused.Serves("acme/web") {
		t.Fatalf("new: %+v", unused)
	}
	// "may serve" is saved by UpdateConnection.
	unused.MayServe = nil
	if ok, err := db.UpdateConnection(ctx, unused); err != nil || !ok {
		t.Fatal(ok, err)
	}
	unused.MayServe = []string{"acme/app"}
	if ok, err := db.UpdateConnection(ctx, unused); err != nil || !ok || len(read().MayServe) != 1 {
		t.Fatal(ok, err)
	}

	used := now.Add(time.Minute)
	if err := db.MarkConnectionUsed(ctx, c.ID, "task source", used); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkConnectionUsed(ctx, c.ID, "notifier", used.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkConnectionUsed(ctx, c.ID, "late", used.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	inUse := read()
	if !inUse.InUse() || !inUse.FirstUsed.Equal(used) || !inUse.LastUsed.Equal(used.Add(time.Minute)) || inUse.LastUsedBy != "notifier" {
		t.Fatalf("after use: first %v last %v by %q", inUse.FirstUsed, inUse.LastUsed, inUse.LastUsedBy)
	}
	// Decided while it wasn't in use: refused now.
	if ok, err := db.UpdateConnection(ctx, unused); err != nil || ok {
		t.Errorf("a change decided before it came into use: %v, %v", ok, err)
	}
	if ok, err := db.SetConnectionSecretWhile(ctx, c.ID, unused.SealedSecret, sealer.Seal(c.ID, `{"token":"x"}`), nil, "ana", now, false, nil); err != nil || ok {
		t.Errorf("a secret decided before it came into use: %v, %v", ok, err)
	}
	if ok, err := db.UpdateConnection(ctx, inUse); err != nil || !ok {
		t.Errorf("a change decided in use: %v, %v", ok, err)
	}

	// Revoked from an older read: refused; from the current one: done.
	if _, ok, err := db.RevokeConnectionSecret(ctx, c.ID, []byte("old"), "ana", now); err != nil || ok {
		t.Errorf("revoked from an older read: %v, %v", ok, err)
	}
	at := now.Add(2 * time.Hour)
	got, ok, err := db.RevokeConnectionSecret(ctx, c.ID, inUse.SealedSecret, "ana", at)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got.SealedSecret != nil || len(got.SecretsSet) != 0 || !got.RevokedAt.Equal(at) || got.RevokedBy != "ana" || !got.RevokedInUse || got.ChangedBy != "ana" {
		t.Errorf("revoked: %+v", got)
	}
	// A new secret decided before the revoke is refused.
	if ok, err := db.SetConnectionSecretWhile(ctx, c.ID, nil, sealer.Seal(c.ID, `{"token":"y"}`), nil, "ana", now, true, nil); err != nil || ok {
		t.Errorf("a secret decided before the revoke: %v, %v", ok, err)
	}
	if ok, err := db.SetConnectionSecretWhile(ctx, c.ID, nil, sealer.Seal(c.ID, `{"token":"y"}`), nil, "ana", now, true, got.RevokedAt); err != nil || !ok {
		t.Errorf("a secret after the revoke: %v, %v", ok, err)
	}
	if _, ok, err := db.RevokeConnectionSecret(ctx, "c-gone", nil, "ana", at); err != nil || ok {
		t.Errorf("revoking a removed connection: %v, %v", ok, err)
	}

	// Revoked while not in use: recorded so.
	c2 := testConnection("c-2", "github.com:42", now)
	if err := db.AddConnection(ctx, c2); err != nil {
		t.Fatal(err)
	}
	got, ok, err = db.RevokeConnectionSecret(ctx, c2.ID, nil, "octo", at)
	if err != nil || !ok || got.RevokedInUse || got.InUse() || got.RevokedAt == nil {
		t.Errorf("revoked while not in use: %+v %v %v", got, ok, err)
	}
}

// The read and write log keeps its rows by organization, newest first,
// and prunes rows older than 90 days and beyond the organization's cap,
// without touching another organization's.
func TestConnectionLog(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	use := func(org, id string, at time.Time, entry string) ConnectionUse {
		return ConnectionUse{Org: org, ConnectionID: id, Repo: org + "/app", Integration: "fake", At: at, Caller: "page", By: "octo",
			Method: "GET", Target: "tracker.example:443", ReachKey: "projects", ReachEntry: entry, Outcome: "ok", Status: 200}
	}
	if err := db.AddConnectionUse(ctx, ConnectionUse{Org: "acme"}); err == nil {
		t.Error("a row without its connection was added")
	}
	old := use("Acme", "c-1", now.Add(-91*24*time.Hour), "OLD")
	if err := db.addConnectionUse(ctx, old, 3); err != nil {
		t.Fatal(err)
	}
	if err := db.addConnectionUse(ctx, use("other", "c-9", now.Add(-time.Hour), "KEEP"), 3); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if err := db.addConnectionUse(ctx, use("acme", "c-1", now.Add(time.Duration(i)*time.Minute), fmt.Sprintf("E%d", i)), 3); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.ConnectionLog(ctx, "c-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	for _, u := range got {
		entries = append(entries, u.ReachEntry)
	}
	// The 91-day-old row is gone by age, then E0 by the cap of 3.
	if strings.Join(entries, ",") != "E3,E2,E1" {
		t.Errorf("acme's log: %v, want E3,E2,E1", entries)
	}
	if u := got[0]; u.Org != "acme" || u.Caller != "page" || u.By != "octo" || u.Target != "tracker.example:443" || u.Status != 200 || u.Outcome != "ok" || !u.At.Equal(now.Add(3*time.Minute)) {
		t.Errorf("row: %+v", u)
	}
	var n int64
	if err := db.pool.QueryRow(ctx, `SELECT n FROM connection_log_counts WHERE org = 'acme'`).Scan(&n); err != nil || n != 3 {
		t.Errorf("acme's count: %d, %v", n, err)
	}
	if other, err := db.ConnectionLog(ctx, "c-9", 10); err != nil || len(other) != 1 {
		t.Errorf("another organization's log: %+v, %v", other, err)
	}
}

// launcherSecretRows is each launcher's ID with where its secret is kept:
// "conn" (its connection), "old" (launchers.secret) or "none".
func launcherSecretRows(t *testing.T, db *DB) string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT l.id,
		CASE WHEN c.id IS NOT NULL AND l.secret IS NULL THEN 'conn' WHEN c.id IS NULL AND l.secret IS NOT NULL THEN 'old'
			WHEN c.id IS NULL THEN 'none' ELSE 'both' END
		FROM launchers l LEFT JOIN connections c ON c.launcher_id = l.id ORDER BY l.id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var id, where string
		err := r.Scan(&id, &where)
		return id + " " + where, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, ",")
}

// Migration 0114 moves every launcher's sealed secret onto its connection
// as it is (the bytes copied, never opened), and clears the old value;
// launchers at a repository, an organization and a project still start
// with their secret after it. Run again it changes nothing, and what it
// can't move keeps its old value, listed by MoveLauncherSecrets.
func TestLauncherSecretsMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	for _, n := range names {
		// The setup below runs today's code, which needs organizations
		// made in Mergepace (0158, which reads only tables from before
		// 0114), named workspaces (0197, which reads only 0158's).
		if n >= "migrations/0114" && !strings.HasSuffix(n, "_orgs_made_in_mergepace.sql") && n != workspacesMigration {
			continue
		}
		b, _ := fs.ReadFile(migrations, n)
		before[n] = &fstest.MapFile{Data: b}
	}
	if err := db.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	fabrikamOrg(t, db)
	sealed := map[string][]byte{}
	for _, l := range []struct{ id, repo, kind, key, host, repoID string }{
		{"l-repo", "fabrikam/app", "repo", "github.com:200", "github.com", "200"},
		{"l-org", "fabrikam", "org", orgKey, "github.com", ""},
		{"l-project", "fabrikam", "project", p.ID, "github.com", ""},
	} {
		sealed[l.id] = s.Seal(l.id, "s3cret-of-"+l.id)
		if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, host, repo_id, level_kind, level_key)
			VALUES ($1, $2, 'webhook', 'builder', 'https://hooks.example.com/start', $3, now(), 'octo', $4, $5, $6, $7)`,
			l.id, l.repo, sealed[l.id], l.host, l.repoID, l.kind, l.key); err != nil {
			t.Fatal(err)
		}
	}
	// Bytes that can't be a sealed secret: not moved.
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES
		('l-bad', 'fabrikam/api', 'webhook', 'builder', 'https://hooks.example.com/start', '\x09626164', now())`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	if got, want := launcherSecretRows(t, db), "l-bad old,l-org conn,l-project conn,l-repo conn"; got != want {
		t.Fatalf("after the migration: %s, want %s", got, want)
	}
	// The bytes are the same: nothing was opened or sealed again.
	for id, want := range sealed {
		var got []byte
		if err := db.pool.QueryRow(ctx, `SELECT sealed_secret FROM connections WHERE launcher_id = $1 AND id = $1 AND level = $2`, id, LauncherConnectionLevel).Scan(&got); err != nil || string(got) != string(want) {
			t.Errorf("%s: moved bytes differ (%v)", id, err)
		}
	}
	// Each still starts with its secret (the launcher kinds open l.Sealed
	// bound to l.ID), wherever it serves from.
	opened := func(ls []launcher.Launcher, want string) {
		t.Helper()
		if len(ls) != 1 || ls[0].ID != want {
			t.Fatalf("in force: %q, want %s", launcherIDs(ls), want)
		}
		if plain, err := s.Open(ls[0].ID, ls[0].Sealed); err != nil || plain != "s3cret-of-"+want {
			t.Errorf("%s's secret after the move: %v", want, err)
		}
	}
	for _, c := range []struct {
		r    LauncherRepo
		want string
	}{
		{LauncherRepo{Name: "fabrikam/app", Host: "github.com", RepoID: "200"}, "l-repo"},
		{LauncherRepo{Name: "fabrikam/web", Host: "github.com", RepoID: webRepo.RepoID}, "l-project"},
		{LauncherRepo{Name: "fabrikam/other", Host: "github.com", RepoID: "299"}, "l-org"},
	} {
		ls, err := db.LaunchersInForce(ctx, c.r)
		if err != nil {
			t.Fatal(err)
		}
		opened(ls, c.want)
	}
	// Run again: nothing changes.
	var changed time.Time
	if err := db.pool.QueryRow(ctx, `SELECT max(changed) FROM connections`).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	b, _ := fs.ReadFile(migrations, "migrations/0114_launcher_secrets_connections.sql")
	if _, err := db.pool.Exec(ctx, string(b)); err != nil {
		t.Fatalf("running the migration again: %v", err)
	}
	var again time.Time
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT max(changed), count(*) FROM connections`).Scan(&again, &n); err != nil || !again.Equal(changed) || n != 3 {
		t.Fatalf("run again: %d connections, changed %v (was %v), %v", n, again, changed, err)
	}
	if got, want := launcherSecretRows(t, db), "l-bad old,l-org conn,l-project conn,l-repo conn"; got != want {
		t.Fatalf("after running it again: %s, want %s", got, want)
	}
	// What is left is listed by ID only.
	moved, left, err := db.MoveLauncherSecrets(ctx)
	if err != nil || moved != 0 || strings.Join(left, ",") != "l-bad" {
		t.Fatalf("MoveLauncherSecrets = %d, %v, %v", moved, left, err)
	}
}

// A launcher saved the old way by a server copy not updated yet is moved
// at the next start; one whose connection holds other bytes isn't, and is
// listed by ID; one already moved only has its old value cleared.
func TestMoveLauncherSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	kept := testLauncher(t, "l-kept", "acme/app")
	if err := db.SaveLauncher(ctx, kept); err != nil {
		t.Fatal(err)
	}
	other := testLauncher(t, "l-other", "acme/app")
	if err := db.SaveLauncher(ctx, other); err != nil {
		t.Fatal(err)
	}
	late := testLauncher(t, "l-late", "acme/app")
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by) VALUES ($1, 'acme/app', 'webhook', 'builder', $2, $3, $4, 'octo')`,
		late.ID, late.URL, late.Sealed, late.Created); err != nil {
		t.Fatal(err)
	}
	// l-kept: the same bytes left in the old column; l-other: other bytes.
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET secret = $2 WHERE id = $1`, kept.ID, kept.Sealed); err != nil {
		t.Fatal(err)
	}
	newer := testLauncher(t, "l-other", "acme/app")
	newer.Sealed[len(newer.Sealed)-1] ^= 1
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET secret = $2 WHERE id = $1`, other.ID, newer.Sealed); err != nil {
		t.Fatal(err)
	}
	moved, left, err := db.MoveLauncherSecrets(ctx)
	if err != nil || moved != 1 || strings.Join(left, ",") != "l-other" {
		t.Fatalf("MoveLauncherSecrets = %d, %v, %v", moved, left, err)
	}
	if got, want := launcherSecretRows(t, db), "l-kept conn,l-late conn,l-other both"; got != want {
		t.Fatalf("after the move: %s, want %s", got, want)
	}
	// l-other's connection is as it was: the old value is never read.
	ls, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if l.ID == other.ID && string(l.Sealed) != string(other.Sealed) {
			t.Error("l-other's secret came from the old value")
		}
		if l.ID == late.ID && string(l.Sealed) != string(late.Sealed) {
			t.Error("l-late's secret wasn't moved as it was")
		}
	}
	// Saving it again keeps the new secret and clears the old value.
	if err := db.SaveLauncher(ctx, other); err != nil {
		t.Fatal(err)
	}
	if moved, left, err := db.MoveLauncherSecrets(ctx); err != nil || moved != 0 || len(left) != 0 {
		t.Fatalf("again = %d, %v, %v", moved, left, err)
	}
}

// A launcher's secret is its connection's: saved, replaced and read back
// there, never in launchers.secret, never among a level's own
// integrations; deleting the launcher, by any path, deletes it.
func TestLauncherSecretInConnections(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.Host, a.RepoID = "github.com", "41"
	if err := db.AddLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	var old []byte
	var conn []byte
	var set []byte
	if err := db.pool.QueryRow(ctx, `SELECT l.secret, c.sealed_secret, c.secrets_set FROM launchers l JOIN connections c ON c.launcher_id = l.id WHERE l.id = $1`, a.ID).Scan(&old, &conn, &set); err != nil {
		t.Fatal(err)
	}
	if old != nil || string(conn) != string(a.Sealed) || !strings.Contains(string(set), `"by": "octo"`) {
		t.Fatalf("stored: old %x, connection %x, set %s", old, conn, set)
	}
	if strings.Contains(string(set), "s3cret") {
		t.Fatal("the secret is in secrets_set")
	}
	// Replaced on save; nothing else holds it.
	b := testLauncher(t, a.ID, "acme/app")
	b.Host, b.RepoID = a.Host, a.RepoID
	b.Sealed[len(b.Sealed)-1] ^= 1
	if err := db.SaveLauncher(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil || len(got) != 1 || string(got[0].Sealed) != string(b.Sealed) {
		t.Fatalf("read back: %+v, %v", got, err)
	}
	// Not one of the repository's own integrations.
	if cs, err := db.LevelConnections(ctx, "repo", RepoKey(a.Host, a.RepoID)); err != nil || len(cs) != 0 {
		t.Fatalf("the repository's integrations: %+v, %v", cs, err)
	}
	// A connection with a launcher's ID that isn't the launcher's is never
	// changed.
	if _, err := db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, added_by, at, changed) VALUES ('l-cccccccccccc', 'repo', 'github.com:9', 'fake', 'octo', now(), now())`); err != nil {
		t.Fatal(err)
	}
	c := testLauncher(t, "l-cccccccccccc", "acme/app")
	if err := db.AddLauncher(ctx, c); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("added over another connection: %v", err)
	}
	if ls, _ := db.RepoLaunchers(ctx, "acme/app"); len(ls) != 1 {
		t.Fatalf("the refused launcher was kept: %d", len(ls))
	}
	// Deleting the launcher deletes its secret.
	if ok, err := db.DeleteLauncher(ctx, "acme/app", a.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE launcher_id IS NOT NULL OR id = $1`, a.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d secrets left, %v", n, err)
	}
}

// Deleting a project leaves the launchers its repositories share as they
// are (#806: a project holds no launchers); deleting an organization's
// data deletes its launchers' secrets, the shared ones' too.
func TestLauncherSecretsDeletedWithProjectAndOrg(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	fabrikamOrg(t, db)
	for _, l := range []launcher.Launcher{
		levelLauncher(t, "l-shared", launcher.LevelShared, OrgKey(appRepo.Host, appRepo.OwnerID)),
		levelLauncher(t, "l-org", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID)),
		testLauncher(t, "l-repo", "fabrikam/app"),
		testLauncher(t, "l-zeta", "zeta/app"),
	} {
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	shareLauncher(t, db, "l-shared", LauncherRepo{Name: appRepo.Name, Host: appRepo.Host, RepoID: appRepo.RepoID})
	if err := db.DeleteProject(ctx, p.ID, alice); err != nil {
		t.Fatal(err)
	}
	if got, want := launcherSecretRows(t, db), "l-org conn,l-repo conn,l-shared conn,l-zeta conn"; got != want {
		t.Fatalf("after deleting the project: %s, want %s", got, want)
	}
	var paused bool
	if err := db.pool.QueryRow(ctx, `SELECT paused FROM launchers WHERE id = 'l-shared'`).Scan(&paused); err != nil || paused {
		t.Fatalf("the shared launcher: paused %v, %v; want running", paused, err)
	}
	now := time.Now().UTC()
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "fabrikam", Host: appRepo.Host, OwnerID: appRepo.OwnerID, By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range orgDeleteBatchCap {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE launcher_id <> 'l-zeta'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d of fabrikam's launcher secrets left, %v", n, err)
	}
	if got := launcherSecretRows(t, db); !strings.Contains(got, "l-zeta conn") {
		t.Fatalf("zeta's launcher lost its secret: %s", got)
	}
}

// The re-seals find a launcher's secret on its connection: moving it onto
// its organization's key, and re-sealing it after the server key is
// rotated (bound to the launcher's ID, as the connections' are).
func TestLauncherSecretResealed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	l := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	if err := db.AddLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10)
	if err != nil || len(left) != 1 || left[0].ID != l.ID || left[0].Org != "acme" || string(left[0].Sealed) != string(l.Sealed) {
		t.Fatalf("for the organization's key: %+v, %v", left, err)
	}
	if again, err := db.ServerSealedOrgSecrets(ctx, ServerSealedConnections, "", 10); err != nil || len(again) != 0 {
		t.Fatalf("listed twice: %+v, %v", again, err)
	}
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	plain, err := hosted.OpenContext(ctx, left[0].SealID(), left[0].Sealed)
	if err != nil {
		t.Fatal(err)
	}
	onOrg, err := hosted.SealOrg(ctx, "acme", left[0].SealID(), plain)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ResealOrgSecret(ctx, left[0], onOrg); !ok || err != nil {
		t.Fatalf("ResealOrgSecret = %v, %v", ok, err)
	}
	ls, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil || len(ls) != 1 || string(ls[0].Sealed) != string(onOrg) {
		t.Fatalf("after the re-seal: %+v, %v", ls, err)
	}
	// The server key's re-seal reads it with the connections, by the
	// launcher's ID.
	other := testLauncher(t, "l-bbbbbbbbbbbb", "acme/app")
	if err := db.AddLauncher(ctx, other); err != nil {
		t.Fatal(err)
	}
	vals, err := db.ServerSealedValues(ctx, SealedConnections, "", 10)
	if err != nil || len(vals) != 1 || vals[0].ID != other.ID || string(vals[0].Sealed) != string(other.Sealed) {
		t.Fatalf("server key values: %+v, %v", vals, err)
	}
}

// Removing only a connection not in use checks it in the delete itself:
// one in use (even if it was not when the caller read it) is kept with
// ErrConnectionInUse, a missing one is "none", one not in use goes, and
// without the check one in use goes too (#4223).
func TestDeleteConnectionOnlyUnused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, c := range []Connection{testConnection("c-1", "github.com:41", now), testConnection("c-2", "github.com:42", now), testConnection("c-3", "github.com:43", now)} {
		if err := db.AddConnection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	read, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake")
	if err != nil || !ok || read.InUse() {
		t.Fatal(read, ok, err)
	}
	// It comes into use after the read.
	if err := db.MarkConnectionUsed(ctx, "c-1", "task source", now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.DeleteConnection(ctx, "repo", "github.com:41", "fake", true); !errors.Is(err, ErrConnectionInUse) || ok {
		t.Errorf("in use: %v, %v", ok, err)
	}
	if _, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake"); err != nil || !ok {
		t.Errorf("an in-use connection was removed: %v, %v", ok, err)
	}
	// Revoked while in use counts as in use too.
	if _, ok, err := db.RevokeConnectionSecret(ctx, "c-1", nil, "ana", now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err := db.DeleteConnection(ctx, "repo", "github.com:41", "fake", true); !errors.Is(err, ErrConnectionInUse) || ok {
		t.Errorf("revoked in use: %v, %v", ok, err)
	}
	if gone, ok, err := db.DeleteConnection(ctx, "repo", "github.com:42", "fake", true); err != nil || !ok || gone.ID != "c-2" {
		t.Errorf("not in use: %+v, %v, %v", gone, ok, err)
	}
	if _, ok, err := db.DeleteConnection(ctx, "repo", "github.com:42", "fake", true); err != nil || ok {
		t.Errorf("already removed: %v, %v", ok, err)
	}
	if gone, ok, err := db.DeleteConnection(ctx, "repo", "github.com:41", "fake", false); err != nil || !ok || gone.ID != "c-1" {
		t.Errorf("in use, without the check: %+v, %v, %v", gone, ok, err)
	}
}

// ServingConnections finds the connections at a level to an integration
// that serve a repository, in any case, and no other.
func TestServingConnections(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	add := func(id, level, levelID, integ string, serves ...string) {
		t.Helper()
		c := testConnection(id, levelID, now)
		c.Level, c.Integration, c.Repo, c.MayServe = level, integ, "", serves
		if err := db.AddConnection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	add("c-1", "org", "github.com:5", "confluence", "acme/app", "acme/api")
	add("c-2", "org", "github.com:6", "confluence", "beta/app")
	add("c-3", "org", "github.com:5", "other", "acme/app")
	add("c-4", "repo", "github.com:41", "confluence", "acme/app")
	got, err := db.ServingConnections(ctx, "org", "confluence", "ACME/App")
	if err != nil || len(got) != 1 || got[0].ID != "c-1" {
		t.Fatalf("got %+v %v", got, err)
	}
	if got, err := db.ServingConnections(ctx, "org", "confluence", "acme/none"); err != nil || len(got) != 0 {
		t.Errorf("a repository nothing serves: %+v %v", got, err)
	}
}

// A refused sign-in is saved with its first time, ends with the next call
// that works or a new secret, and never marks a revoked connection.
func TestConnectionSignInRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	sealer, err := secret.NewSealer("connections test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	c := testConnection("c-1", "github.com:41", now)
	c.SealedSecret = sealer.Seal(c.ID, `{"token":"t0p"}`)
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	read := func() Connection {
		t.Helper()
		got, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got
	}
	if got := read(); got.Refused() || got.RefusedAt != nil {
		t.Fatalf("new: refused %v", got.RefusedAt)
	}
	// The first refusal is kept; a later one doesn't move it.
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		if err := db.MarkConnectionRefused(ctx, c.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); !got.Refused() || !got.RefusedAt.Equal(now) {
		t.Fatalf("refused: %v", got.RefusedAt)
	}
	// A call that worked before the refusal doesn't end it; one after does.
	if err := db.MarkConnectionUsed(ctx, c.ID, "references", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.Refused() {
		t.Fatal("an older call that worked ended the refusal")
	}
	if err := db.MarkConnectionUsed(ctx, c.ID, "references", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Refused() || got.RefusedAt != nil {
		t.Fatalf("a call that worked didn't end it: %v", got.RefusedAt)
	}
	// A refusal older than the last call that worked is left out (it
	// raced the call).
	if err := db.MarkConnectionRefused(ctx, c.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Refused() {
		t.Fatal("a refusal before the last call that worked was saved")
	}
	// A new secret ends it.
	later := now.Add(3 * time.Hour)
	if err := db.MarkConnectionRefused(ctx, c.ID, later); err != nil {
		t.Fatal(err)
	}
	got := read()
	sealed := sealer.Seal(c.ID, `{"token":"n3w"}`)
	if ok, err := db.SetConnectionSecret(ctx, c.ID, got.SealedSecret, sealed, nil, "octo", later); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := read(); got.Refused() || got.RefusedAt != nil {
		t.Fatalf("a new secret didn't end it: %v", got.RefusedAt)
	}
	// A revoked connection is never refused.
	if err := db.MarkConnectionRefused(ctx, c.ID, later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.RevokeConnectionSecret(ctx, c.ID, sealed, "octo", later.Add(2*time.Minute)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := db.MarkConnectionRefused(ctx, c.ID, later.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Refused() || got.RefusedAt != nil {
		t.Fatalf("revoked: refused %v", got.RefusedAt)
	}
}

// A connection whose signer left loses its saved sign-in, says since when
// and who (#1366); a sign-in saved meanwhile is kept; a new secret
// (connecting again) or a revoke ends it.
func TestMarkSignerLeft(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	sealer, err := secret.NewSealer("connections test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	c := testConnection("c-1", "github.com:41", now)
	c.SealedSecret = sealer.Seal(c.ID, `{"token":"t0p"}`)
	c.SecretsSet = map[string]SecretSet{"token": {At: now, By: "ana as ana@example.com", ByID: 77}}
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	read := func() Connection {
		t.Helper()
		got, ok, err := db.LevelConnection(ctx, "repo", "github.com:41", "fake")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got
	}
	if got := read(); got.Left() || got.SecretsSet["token"].ByID != 77 {
		t.Fatalf("new: %+v", got)
	}
	// Another secret saved meanwhile: nothing changes.
	if ok, err := db.MarkSignerLeft(ctx, c.ID, []byte("not the saved one"), "ana", now); err != nil || ok {
		t.Fatalf("a changed secret: %v %v", ok, err)
	}
	if ok, err := db.MarkSignerLeft(ctx, c.ID, nil, "ana", now); err != nil || ok {
		t.Fatalf("no secret: %v %v", ok, err)
	}
	if err := db.MarkConnectionRefused(ctx, c.ID, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.MarkSignerLeft(ctx, c.ID, c.SealedSecret, "ana", now.Add(time.Minute)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got := read()
	if !got.Left() || got.SealedSecret != nil || len(got.SecretsSet) != 0 || got.SignerLeft != "ana" ||
		!got.SignerLeftAt.Equal(now.Add(time.Minute)) || got.Refused() || got.RefusedAt != nil {
		t.Fatalf("left: %+v", got)
	}
	// Connecting again ends it.
	sealed := sealer.Seal(c.ID, `{"token":"n3w"}`)
	if ok, err := db.SetConnectionSecret(ctx, c.ID, nil, sealed, nil, "bo", now.Add(time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := read(); got.Left() || got.SignerLeftAt != nil || got.SignerLeft != "" {
		t.Fatalf("connected again: %+v", got)
	}
	// So does a revoke: it is revoked, not left.
	if ok, err := db.MarkSignerLeft(ctx, c.ID, sealed, "bo", now.Add(2*time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err := db.RevokeConnectionSecret(ctx, c.ID, nil, "owner", now.Add(3*time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := read(); got.Left() || got.SignerLeftAt != nil {
		t.Fatalf("revoked: %+v", got)
	}
}
