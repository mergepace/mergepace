package store

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/usage"
)

// levelLauncher is testLauncher at level (LevelOrg or LevelShared) key,
// of the organization fabrikam on github.com.
func levelLauncher(t *testing.T, id, level, key string) launcher.Launcher {
	t.Helper()
	l := testLauncher(t, id, "fabrikam")
	l.Host, l.Level, l.LevelKey = "github.com", level, key
	return l
}

// fabrikamOrg makes appRepo's organization known (orgs), as an installation
// does.
func fabrikamOrg(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ($1, $2, $3)
		ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = EXCLUDED.owner_login`, appRepo.Host, appRepo.OwnerID, appRepo.OwnerLogin); err != nil {
		t.Fatal(err)
	}
}

// shareLauncher shares the launcher id with repos, as migration 0213 does
// for a project's.
func shareLauncher(t *testing.T, db *DB, id string, repos ...LauncherRepo) {
	t.Helper()
	for _, r := range repos {
		if _, err := db.pool.Exec(context.Background(), `INSERT INTO launcher_repos (launcher_id, host, repo_id, repo_name) VALUES ($1, $2, $3, $4)`,
			id, r.Host, r.RepoID, r.Name); err != nil {
			t.Fatal(err)
		}
	}
}

func lockLaunchers(t *testing.T, db *DB, kind, key, lock string) {
	t.Helper()
	if kind == string(levels.Org) {
		key = madeRowKey(t, db, levels.Ref{Kind: levels.Org, ID: key})
	}
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO level_settings (level_kind, level_key, setting, lock, version) VALUES ($1, $2, $3, $4, 1)`,
		kind, key, LaunchersSetting, lock); err != nil {
		t.Fatal(err)
	}
}

func launcherIDs(ls []launcher.Launcher) string {
	var out []string
	for _, l := range ls {
		out = append(out, l.ID)
	}
	return strings.Join(out, ",")
}

func TestLaunchersInForce(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	app := LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID}
	web := LauncherRepo{Name: "fabrikam/web", Host: appRepo.Host, RepoID: "201"}
	inForce := func(r LauncherRepo) string {
		t.Helper()
		ls, err := db.LaunchersInForce(ctx, r)
		if err != nil {
			t.Fatalf("LaunchersInForce(%s): %v", r.Name, err)
		}
		return launcherIDs(ls)
	}

	// Nothing at a level: the repository's own, and no IDs needed.
	if err := db.AddLauncher(ctx, testLauncher(t, "l-own000000001", "fabrikam/app")); err != nil {
		t.Fatal(err)
	}
	if got := inForce(LauncherRepo{Name: "fabrikam/app"}); got != "l-own000000001" {
		t.Fatalf("own = %q", got)
	}

	// The organization's launcher serves every repository without its own.
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, orgKey)
	if err := db.AddLauncher(ctx, org); err != nil {
		t.Fatal(err)
	}
	if got := inForce(web); got != "l-org000000001" {
		t.Fatalf("fabrikam/web = %q, want the organization's", got)
	}
	if got := inForce(app); got != "l-own000000001" {
		t.Fatalf("fabrikam/app = %q, want its own", got)
	}
	got, _ := db.LaunchersInForce(ctx, web)
	if len(got) != 1 || got[0].Level != launcher.LevelOrg || got[0].LevelKey != orgKey || got[0].Repo != "fabrikam" || len(got[0].Sealed) == 0 {
		t.Fatalf("the organization's launcher read back: %+v", got)
	}
	// Its secret is stored once: one row, at its level.
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launchers WHERE id = $1`, org.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("%d rows, %v", rows, err)
	}
	// Another organization's repository isn't served by it.
	if got := inForce(LauncherRepo{Name: "other/web", Host: "github.com", RepoID: "900"}); got != "" {
		t.Fatalf("other/web = %q", got)
	}
	// Without the repository's ID, which list is in force can't be told.
	if _, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/web"}); !errors.Is(err, ErrLauncherLevelsUnknown) {
		t.Fatalf("no ID: %v", err)
	}

	// The launchers shared with a repository replace the organization's
	// as a whole.
	for _, id := range []string{"l-shared000001", "l-shared000002"} {
		if err := db.AddLauncher(ctx, levelLauncher(t, id, launcher.LevelShared, orgKey)); err != nil {
			t.Fatal(err)
		}
		shareLauncher(t, db, id, web)
	}
	if got := inForce(web); got != "l-shared000001,l-shared000002" {
		t.Fatalf("fabrikam/web with shared launchers = %q, want the shared ones only", got)
	}
	// A repository they aren't shared with keeps the organization's.
	if got := inForce(LauncherRepo{Name: "fabrikam/api", Host: "github.com", RepoID: "202"}); got != "l-org000000001" {
		t.Fatalf("fabrikam/api = %q", got)
	}

	// The organization locks the list: its list is in force everywhere.
	lockLaunchers(t, db, "org", orgKey, "locked")
	for _, r := range []LauncherRepo{app, web} {
		if got := inForce(r); got != "l-org000000001" {
			t.Fatalf("%s under the organization's lock = %q", r.Name, got)
		}
	}
	// The repository's own launchers stay its own: none of them was
	// changed or removed.
	if own, _ := db.RepoLaunchers(ctx, "fabrikam/app"); launcherIDs(own) != "l-own000000001" {
		t.Fatalf("own = %q", launcherIDs(own))
	}
}

func TestLaunchersInForceLockWithoutLaunchers(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	if err := db.AddLauncher(ctx, testLauncher(t, "l-own000000001", "fabrikam/app")); err != nil {
		t.Fatal(err)
	}
	// A lock at the organization with no launcher there: no list below
	// may be used, so nothing is in force (and no ID means no answer).
	lockLaunchers(t, db, "org", OrgKey(appRepo.Host, appRepo.OwnerID), "locked")
	if _, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/app"}); !errors.Is(err, ErrLauncherLevelsUnknown) {
		t.Fatalf("no ID: %v", err)
	}
	ls, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID})
	if err != nil || len(ls) != 0 {
		t.Fatalf("in force = %q, %v; want none", launcherIDs(ls), err)
	}
}

func TestLaunchersInForceTwoOrganizationsOfOneName(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '999', 'FABRIKAM')`); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, levelLauncher(t, "l-org000000001", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))); err != nil {
		t.Fatal(err)
	}
	_, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID})
	if !errors.Is(err, ErrLauncherLevelsUnknown) {
		t.Fatalf("err = %v, want ErrLauncherLevelsUnknown", err)
	}
}

func TestSharedStartsAndBroken(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))
	if err := db.AddLauncher(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-own000000001", "fabrikam/app")); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i, s := range []launcher.Start{
		{ID: "s-0000000001", Repo: "fabrikam/app", LauncherID: org.ID, At: at.Add(-3 * time.Hour)},
		{ID: "s-0000000002", Repo: "fabrikam/web", LauncherID: org.ID, At: at.Add(-time.Hour)},
		{ID: "s-0000000003", Repo: "fabrikam/api", LauncherID: org.ID, At: at.Add(-30 * time.Minute)},
		{ID: "s-0000000004", Repo: "fabrikam/app", LauncherID: "l-own000000001", At: at.Add(-time.Minute)},
	} {
		s.Role, s.Result = launcher.RoleBuilder, launcher.ResultSent
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	got, err := db.SharedStarts(ctx, []string{org.ID, org.ID, ""}, at.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range got {
		ids = append(ids, s.Repo+" "+s.ID)
	}
	if strings.Join(ids, ",") != "fabrikam/api s-0000000003,fabrikam/web s-0000000002" {
		t.Fatalf("shared starts = %v", ids)
	}
	if none, err := db.SharedStarts(ctx, nil, at); err != nil || none != nil {
		t.Fatalf("no IDs: %v, %v", none, err)
	}
	// A start through it, in any repository of the organization, finds
	// its tier as a repository's own launcher's start does.
	if tier, ok, err := db.StartTier(ctx, "fabrikam/web", "s-0000000002"); err != nil || !ok || tier != "standard" {
		t.Fatalf("StartTier = %q, %v, %v", tier, ok, err)
	}

	// Broken for every repository using it, once.
	if ok, err := db.SetSharedBroken(ctx, org.ID, launcher.BrokenReason); err != nil || !ok {
		t.Fatalf("SetSharedBroken = %v, %v", ok, err)
	}
	if ok, _ := db.SetSharedBroken(ctx, org.ID, launcher.BrokenReason); ok {
		t.Fatal("saved broken twice")
	}
	ls, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/web", Host: appRepo.Host, RepoID: "201"})
	if err != nil || len(ls) != 1 || ls[0].Broken != launcher.BrokenReason {
		t.Fatalf("in force = %+v, %v", ls, err)
	}
	// It never marks a repository's own launcher.
	if ok, _ := db.SetSharedBroken(ctx, "l-own000000001", "x"); ok {
		t.Fatal("marked a repository's own launcher")
	}
	if ok, err := db.SetSharedBroken(ctx, org.ID, ""); err != nil || !ok {
		t.Fatalf("working again = %v, %v", ok, err)
	}
}

func TestLevelLaunchersAreCountedAndListedApart(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))
	if err := db.AddLauncher(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-own000000001", "fabrikam/app")); err != nil {
		t.Fatal(err)
	}
	// Not one of a repository's own, nor a repository to run by itself.
	if own, _ := db.RepoLaunchers(ctx, "fabrikam"); len(own) != 0 {
		t.Fatalf("RepoLaunchers(fabrikam) = %v", launcherIDs(own))
	}
	repos, err := db.LauncherRepos(ctx)
	if err != nil || strings.Join(repos, ",") != "fabrikam/app" {
		t.Fatalf("LauncherRepos = %v, %v", repos, err)
	}
	owners, err := db.LauncherOwners(ctx)
	if err != nil || strings.Join(owners, ",") != "fabrikam" {
		t.Fatalf("LauncherOwners = %v, %v", owners, err)
	}
	// A save keeps it at its level: it can't become a repository's.
	moved := org
	moved.Level, moved.LevelKey, moved.Repo = "", "", "fabrikam/app"
	if err := db.SaveLauncher(ctx, moved); err == nil {
		t.Fatal("a launcher at a level was saved as a repository's")
	}
	other := org
	other.LevelKey = OrgKey("github.com", "555")
	if err := db.SaveLauncher(ctx, other); err == nil {
		t.Fatal("a launcher was moved to another organization's level")
	}
	// The organization's rename takes its launchers with it.
	if _, err := db.RenameHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "fabrikam-new"); err != nil {
		t.Fatal(err)
	}
	all, err := db.LoadLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range all {
		if l.ID == org.ID && l.Repo != "fabrikam-new" {
			t.Fatalf("after the rename it keeps %q", l.Repo)
		}
	}
	// A paused one makes no kicks.
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET paused = true WHERE id = $1`, org.ID); err != nil {
		t.Fatal(err)
	}
	if owners, err := db.LauncherOwners(ctx); err != nil || len(owners) != 0 {
		t.Fatalf("LauncherOwners with it paused = %v, %v", owners, err)
	}
}

func TestLauncherLevelsMigration(t *testing.T) {
	t.Parallel()

	db := emptyDB(t)
	ctx := context.Background()
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	for _, n := range names {
		if n >= "migrations/0111" {
			continue
		}
		b, _ := fs.ReadFile(migrations, n)
		before[n] = &fstest.MapFile{Data: b}
	}
	if err := db.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, host, repo_id) VALUES
		('l-known0000001', 'fabrikam/app', 'webhook', 'builder', 'https://x.example.com', '\x01', now(), 'github.com', '200'),
		('l-noid00000001', 'fabrikam/web', 'webhook', 'builder', 'https://x.example.com', '\x01', now(), '', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	rows, err := db.pool.Query(ctx, `SELECT id, level_kind, level_key FROM launchers ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, kind, key string
		if err := rows.Scan(&id, &kind, &key); err != nil {
			t.Fatal(err)
		}
		got = append(got, id+" "+kind+" "+key)
	}
	if want := "l-known0000001 repo github.com:200,l-noid00000001 repo "; strings.Join(got, ",") != want {
		t.Fatalf("after the migration: %q, want %q", strings.Join(got, ","), want)
	}
}

// A new launcher at an organization or a shared one is sealed with its
// organization's key from the start, as a repository's is, and never with
// the server key in its place (#3587).
func TestSealLauncherSecretAtALevel(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	for _, l := range []launcher.Launcher{
		levelLauncher(t, "l-org", launcher.LevelOrg, "github.com:"+appRepo.OwnerID),
		levelLauncher(t, "l-shared", launcher.LevelShared, "github.com:"+appRepo.OwnerID),
		testLauncher(t, "l-repo", "Fabrikam/app"),
	} {
		sealed, err := SealLauncherSecret(ctx, hosted, l, "new-s3cret")
		if err != nil {
			t.Fatalf("%s: %v", l.ID, err)
		}
		l.Sealed = sealed
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
		if plain, err := hosted.OpenContext(ctx, l.ID, sealed); err != nil || plain != "new-s3cret" {
			t.Errorf("%s: %q, %v", l.ID, plain, err)
		}
	}
	id, _, found, err := db.OrgKey(ctx, "fabrikam")
	if !found || err != nil {
		t.Fatalf("fabrikam's key: %v, %v", found, err)
	}
	all, err := db.LoadLaunchers(ctx)
	if err != nil || len(all) != 3 {
		t.Fatalf("launchers: %d, %v", len(all), err)
	}
	for _, l := range all {
		if l.Sealed[0] != 2 || hex.EncodeToString(l.Sealed[1:1+secret.KeyIDSize]) != id {
			t.Errorf("%s isn't sealed with fabrikam's key", l.ID)
		}
	}
	if left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10); len(left) != 0 || err != nil {
		t.Errorf("left for the re-seal: %+v, %v", left, err)
	}
	// A launcher at a level that names no organization: refused, not
	// sealed with the server key.
	bad := levelLauncher(t, "l-bad", launcher.LevelOrg, "github.com:1")
	for _, repo := range []string{"", "fabrikam/app"} {
		bad.Repo = repo
		if b, err := SealLauncherSecret(ctx, hosted, bad, "x"); err == nil || b != nil {
			t.Errorf("repo %q: sealed without its organization", repo)
		}
	}
	if _, err := SealLauncherSecret(ctx, nil, bad, "x"); err == nil {
		t.Error("sealed without a sealer")
	}
}

// Two repositories using one launcher at a level can't both check its limit
// and record a start at once: the lock lets one in at a time (#3586).
func TestWithLauncherLockSerializes(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	var mu sync.Mutex
	inside, most, runs := 0, 0, 0
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := db.WithLauncherLock(ctx, "l-org000000001", func(context.Context) error {
				mu.Lock()
				inside++
				most = max(most, inside)
				mu.Unlock()
				runtime.Gosched() // holds the lock while the others run into it
				mu.Lock()
				inside--
				runs++
				mu.Unlock()
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if most != 1 || runs != 6 {
		t.Fatalf("at most %d inside at once, %d runs; want 1 and 6", most, runs)
	}

	// Another launcher's lock isn't held up, and an error from fn comes back.
	boom := errors.New("boom")
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- db.WithLauncherLock(ctx, "l-org000000001", func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	if err := db.WithLauncherLock(ctx, "l-org000000002", func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("other launcher's lock: %v, want boom", err)
	}
	// The same launcher waits until ctx ends.
	giveUp, cancel := context.WithCancel(ctx)
	defer cancel()
	late := make(chan error, 1)
	go func() {
		late <- db.WithLauncherLock(giveUp, "l-org000000001", func(context.Context) error { return nil })
	}()
	if !waitForAdvisoryWaiters(t, db, late, 1) {
		t.Fatalf("took a lock another holder has: %v", <-late)
	}
	cancel()
	if err := <-late; err == nil {
		t.Fatal("took a lock another holder has")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A code host limit reported by a run of a launcher at a level, in any
// repository, holds the launcher (#3586).
func TestSharedCodeHostLimits(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))
	if err := db.AddLauncher(ctx, org); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 11, 0, 0, 0, time.UTC)
	for _, s := range []launcher.Start{
		{ID: "s-0000000001", Repo: "fabrikam/app", LauncherID: org.ID, At: at},
		{ID: "s-0000000002", Repo: "fabrikam/web", LauncherID: org.ID, At: at},
		{ID: "s-0000000003", Repo: "fabrikam/web", LauncherID: "l-own000000001", At: at},
	} {
		s.Role, s.Result = launcher.RoleBuilder, launcher.ResultSent
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	add := func(repo, id, start, resets string, received time.Time) {
		t.Helper()
		r := usage.Report{Repo: repo, ReportID: id, StartID: start, Kind: "final", End: usage.EndCodeHostLimit, ResetsAt: resets, Tokens: usage.Tokens{Read: num(1)}}
		if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: received}); err != nil {
			t.Fatal(err)
		}
	}
	add("fabrikam/web", "a", "s-0000000002", "2026-11-01T12:30:00Z", at) // another repository's run
	add("fabrikam/app", "b", "s-0000000001", "2026-11-01T11:45:00Z", at) // an earlier reset
	add("fabrikam/web", "c", "s-0000000003", "2026-11-01T18:00:00Z", at) // a launcher not shared
	got, err := db.SharedCodeHostLimits(ctx, []string{org.ID, org.ID, ""}, at.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[org.ID].Equal(time.Date(2026, 11, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("limits = %v, want the shared launcher held until 12:30", got)
	}
	if got, _ := db.SharedCodeHostLimits(ctx, []string{org.ID}, at.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("reports before since counted: %v", got)
	}
	if got, err := db.SharedCodeHostLimits(ctx, nil, at); err != nil || got != nil {
		t.Fatalf("no IDs = %v, %v", got, err)
	}
}

// "Pause here" (#221, #4421): a repository pauses a launcher from its
// organization or project for itself only.
func TestSetPausedHere(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, orgKey)
	if err := db.AddLauncher(ctx, org); err != nil {
		t.Fatal(err)
	}
	a := LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID}
	b := LauncherRepo{Name: "fabrikam/web", Host: appRepo.Host, RepoID: webRepo.RepoID}
	paused := func(r LauncherRepo) map[string]bool {
		t.Helper()
		ls, err := db.LaunchersInForce(ctx, r)
		if err != nil {
			t.Fatalf("LaunchersInForce(%s): %v", r.Name, err)
		}
		out := map[string]bool{}
		for _, l := range ls {
			out[l.ID] = l.Paused
		}
		return out
	}

	if ok, err := db.SetPausedHere(ctx, a, org.ID, "octo", true); err != nil || !ok {
		t.Fatalf("pause here = %v, %v", ok, err)
	}
	if ok, err := db.SetPausedHere(ctx, a, org.ID, "octo", true); err != nil || ok {
		t.Fatalf("pause here again = %v, %v; want no change", ok, err)
	}
	if got := paused(a); len(got) != 1 || !got[org.ID] {
		t.Fatalf("A's launchers in force: %v, want the organization's paused", got)
	}
	if got := paused(b); len(got) != 1 || got[org.ID] {
		t.Fatalf("B's launchers in force: %v, want the organization's running", got)
	}
	// The launcher itself stays running at its level.
	var atLevel bool
	if err := db.pool.QueryRow(ctx, `SELECT paused FROM launchers WHERE id = $1`, org.ID).Scan(&atLevel); err != nil || atLevel {
		t.Fatalf("paused at its level: %v, %v", atLevel, err)
	}
	var by string
	if err := db.pool.QueryRow(ctx, `SELECT paused_by FROM launcher_paused_here WHERE repo_key = $1`, RepoKey(a.Host, a.RepoID)).Scan(&by); err != nil || by != "octo" {
		t.Fatalf("paused by %q, %v", by, err)
	}

	// No lock blocks it: under a locked list, pausing here is allowed.
	lockLaunchers(t, db, "org", orgKey, "locked")
	if ok, err := db.SetPausedHere(ctx, b, org.ID, "octo", true); err != nil || !ok {
		t.Fatalf("pause here under a lock = %v, %v", ok, err)
	}
	if got := paused(b); !got[org.ID] {
		t.Fatalf("B under the lock: %v, want paused", got)
	}

	// Resuming here takes only the repository's pause away: a launcher
	// paused at its level stays paused.
	if ok, err := db.SetPausedHere(ctx, a, org.ID, "octo", false); err != nil || !ok {
		t.Fatalf("resume here = %v, %v", ok, err)
	}
	if got := paused(a); got[org.ID] {
		t.Fatalf("A after resuming here: %v, want running", got)
	}
	if ok, err := db.SetLauncherPaused(ctx, "fabrikam", org.ID, true); err != nil || !ok {
		t.Fatalf("pause at its level = %v, %v", ok, err)
	}
	if ok, err := db.SetPausedHere(ctx, b, org.ID, "octo", false); err != nil || !ok {
		t.Fatalf("resume here = %v, %v", ok, err)
	}
	if got := paused(b); !got[org.ID] {
		t.Fatalf("B after resuming here: %v, want still paused at its level", got)
	}
	if ok, err := db.SetPausedHere(ctx, b, org.ID, "octo", false); err != nil || ok {
		t.Fatalf("resume here again = %v, %v; want no change", ok, err)
	}
}

func TestSetPausedHereRefused(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))
	for _, l := range []launcher.Launcher{org, testLauncher(t, "l-own000000001", "fabrikam/app"), testLauncher(t, "l-other0000001", "fabrikam/web")} {
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddLauncher(ctx, levelLauncher(t, "l-shared000001", launcher.LevelShared, OrgKey(appRepo.Host, appRepo.OwnerID))); err != nil {
		t.Fatal(err)
	}
	shareLauncher(t, db, "l-shared000001", LauncherRepo{Name: "fabrikam/web", Host: appRepo.Host, RepoID: webRepo.RepoID})
	if err := db.AddLauncher(ctx, levelLauncher(t, "l-elsewhere001", launcher.LevelOrg, OrgKey("github.com", "999"))); err != nil {
		t.Fatal(err)
	}
	a := LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID}
	for name, tc := range map[string]struct {
		r    LauncherRepo
		id   string
		want error
	}{
		"its own launcher":                        {a, "l-own000000001", ErrPauseHereOwn},
		"another repository's launcher":           {a, "l-other0000001", ErrPauseHereNotInForce},
		"the organization's, replaced by its own": {a, org.ID, ErrPauseHereNotInForce},
		"shared with another repository only":     {a, "l-shared000001", ErrPauseHereNotInForce},
		"another organization's":                  {a, "l-elsewhere001", ErrPauseHereNotInForce},
		"no such launcher":                        {a, "l-gone00000001", ErrPauseHereNotInForce},
		"the repository's ID unknown":             {LauncherRepo{Name: "fabrikam/app"}, org.ID, ErrLauncherLevelsUnknown},
	} {
		for _, pause := range []bool{true, false} {
			ok, err := db.SetPausedHere(ctx, tc.r, tc.id, "octo", pause)
			if !errors.Is(err, tc.want) || ok {
				t.Errorf("%s (pause %v): %v, %v; want %v", name, pause, ok, err, tc.want)
			}
		}
	}
	for _, err := range []error{ErrPauseHereOwn, ErrPauseHereNotInForce} {
		if !strings.Contains(err.Error(), "instead") && !strings.Contains(err.Error(), "Reload") {
			t.Errorf("%q doesn't say what to do instead", err)
		}
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launcher_paused_here`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows after refusals, %v", n, err)
	}
}

// Removing the launcher, or the organization's data, leaves no pause
// here behind.
func TestPausedHereGoesWithItsLauncher(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	for _, id := range []string{"l-org000000001", "l-org000000002"} {
		if err := db.AddLauncher(ctx, levelLauncher(t, id, launcher.LevelOrg, orgKey)); err != nil {
			t.Fatal(err)
		}
	}
	a := LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID}
	b := LauncherRepo{Name: "fabrikam/web", Host: appRepo.Host, RepoID: webRepo.RepoID}
	for _, r := range []LauncherRepo{a, b} {
		for _, id := range []string{"l-org000000001", "l-org000000002"} {
			if _, err := db.SetPausedHere(ctx, r, id, "octo", true); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launcher_paused_here`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := rows(); n != 4 {
		t.Fatalf("%d rows, want 4", n)
	}
	if ok, err := db.DeleteLauncher(ctx, "fabrikam", "l-org000000001"); err != nil || !ok {
		t.Fatalf("DeleteLauncher = %v, %v", ok, err)
	}
	if n := rows(); n != 2 {
		t.Fatalf("%d rows after removing a launcher, want 2", n)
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
	if n := rows(); n != 0 {
		t.Fatalf("%d rows after deleting the organization's data, want 0", n)
	}
}

// LaunchersInForceHere keeps "paused at its level" apart from "paused
// here" (#4423), which LaunchersInForce merges.
func TestLaunchersInForceHere(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	org := levelLauncher(t, "l-org000000001", launcher.LevelOrg, orgKey)
	other := levelLauncher(t, "l-org000000002", launcher.LevelOrg, orgKey)
	other.Paused = true // paused at its own level
	for _, l := range []launcher.Launcher{org, other} {
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	a := LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID}
	if ok, err := db.SetPausedHere(ctx, a, org.ID, "octo", true); err != nil || !ok {
		t.Fatalf("SetPausedHere = %v, %v", ok, err)
	}
	got, err := db.LaunchersInForceHere(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Launchers) != 2 {
		t.Fatalf("launchers = %d, want 2", len(got.Launchers))
	}
	for _, l := range got.Launchers {
		if l.ID == org.ID && l.Paused {
			t.Errorf("%s: Paused is the level's own, not this repository's", l.ID)
		}
		if l.ID == other.ID && !l.Paused {
			t.Errorf("%s: paused at its level, shown as not paused", l.ID)
		}
	}
	if !got.PausedHere[org.ID] || got.PausedHere[other.ID] || len(got.PausedHere) != 1 {
		t.Errorf("PausedHere = %v, want only %s", got.PausedHere, org.ID)
	}
}

// #6272: Set up again of a launcher at an organization or a project adds
// the new one at the same level and removes the old one with its sealed
// secret in one step; a second replace of the same launcher finds it gone
// and adds nothing.
func TestAddLauncherCheckedReplacesAtALevel(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	orgKey := OrgKey(appRepo.Host, appRepo.OwnerID)
	old := levelLauncher(t, "l-old00000001", launcher.LevelOrg, orgKey)
	if err := db.AddLauncher(ctx, old); err != nil {
		t.Fatal(err)
	}
	now := levelLauncher(t, "l-new00000001", launcher.LevelOrg, orgKey)
	now.CreatedBy = "lead"
	if err := db.AddLauncherChecked(ctx, now, old.ID); err != nil {
		t.Fatal(err)
	}
	in, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "fabrikam/app", Host: appRepo.Host, RepoID: appRepo.RepoID})
	if err != nil || launcherIDs(in) != now.ID || in[0].Level != launcher.LevelOrg || in[0].LevelKey != orgKey || in[0].Repo != "fabrikam" {
		t.Fatalf("in force %+v, %v; want only the new one, at the organization", in, err)
	}
	var secrets int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM connections WHERE launcher_id = $1 OR id = $1`, old.ID).Scan(&secrets); err != nil || secrets != 0 {
		t.Fatalf("the old launcher's sealed secret: %d left, %v", secrets, err)
	}
	again := levelLauncher(t, "l-new00000002", launcher.LevelOrg, orgKey)
	if err := db.AddLauncherChecked(ctx, again, old.ID); !errors.Is(err, ErrLauncherGone) {
		t.Fatalf("a second replace: %v, want ErrLauncherGone", err)
	}
	if all, err := db.LoadLaunchers(ctx); err != nil || launcherIDs(all) != now.ID {
		t.Fatalf("launchers %s, %v; want only %s", launcherIDs(all), err, now.ID)
	}
}
