package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

// auditWhats is the level's audit entries, newest first, as what: summary.
func auditWhats(t *testing.T, db *DB, level levels.Ref) []string {
	t.Helper()
	list, err := db.AuditFor(context.Background(), level, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range list {
		out = append(out, a.By.Login+" "+a.What+": "+a.Summary)
	}
	return out
}

// A rename on the code host keeps the repository's settings and project:
// the names stored with them follow, with one audit entry, and applying
// it again changes nothing more. Nothing is rechecked: its rules are the
// same.
func TestMoveHostRepoRenameKeepsSettings(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveRepo(ctx, appRepo, alice, []Change{{Setting: levels.RiskyFiles, Op: SetValue, Value: []string{"**/billing/**"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
		t.Fatal(err)
	}
	renamed := appRepo
	renamed.Name = "fabrikam/app2"
	for i := range 2 {
		got, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: renamed, OldName: "fabrikam/app"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Renamed != (i == 0) || got.Transferred {
			t.Fatalf("move %d: %+v, want renamed only the first time", i, got)
		}
	}
	c, err := db.ReadChain(ctx, renamed)
	if err != nil {
		t.Fatal(err)
	}
	if c.Project == nil || c.Project.Level.Ref.ID != p.ID {
		t.Fatalf("project after a rename = %+v, want %s", c.Project, p.Name)
	}
	if v := c.Repo.Level.Settings[levels.RiskyFiles].Value; !reflect.DeepEqual(v, []string{"**/billing/**"}) {
		t.Errorf("own risky files after a rename = %v", v)
	}
	repos, err := db.ProjectRepos(ctx, p.ID)
	if err != nil || len(repos) != 1 || repos[0].Name != "fabrikam/app2" {
		t.Errorf("project repositories = %+v, %v; want fabrikam/app2", repos, err)
	}
	var names []string
	rows, _ := db.pool.Query(ctx, `SELECT DISTINCT repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1`, RepoKey(appRepo.Host, appRepo.RepoID))
	names, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if !slices.Equal(names, []string{"fabrikam/app2"}) {
		t.Errorf("names on its own settings = %q", names)
	}
	if got := auditWhats(t, db, repoRef(renamed)); len(got) == 0 || got[0] != "code host repository renamed: fabrikam/app is now fabrikam/app2." || slices.Contains(got[1:], got[0]) {
		t.Errorf("audit = %q, want one rename entry first", got)
	}
	if q := pendingRechecks(t, db); len(q) != 0 {
		t.Errorf("a rename queued rechecks: %q", q)
	}
}

// A transfer to another owner leaves its project and its old
// organization's values and locks, keeps its own values, queues the
// recheck of its open pull requests, and writes the transfer's entry with
// its "Looser:" lines and paused launchers at the repository and both
// organizations, and one at the project it left. Applying it again
// changes nothing more.
func TestMoveHostRepoTransfer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	var kicks atomicCount
	db.OnRechecks(kicks.add)
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.MaxPerHour, 1, 0, "At most 1 merge an hour."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.MaxPerHour, levels.Stricter, 1, "Only stricter below."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveRepo(ctx, appRepo, alice, []Change{{Setting: levels.Label, Op: SetValue, Value: "mine"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
		t.Fatal(err)
	}
	kicks.take()
	moved := Repository{Host: "github.com", OwnerID: "300", RepoID: appRepo.RepoID, OwnerLogin: "acme", Name: "acme/app"}
	server := levels.Level{Ref: levels.Ref{Kind: levels.Server}}
	got, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: moved, OldName: "fabrikam/app", Transferred: true, Paused: 2, Server: &server})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Transferred || got.LeftProject.ID != p.ID || !got.Looser {
		t.Fatalf("transfer = %+v, want transferred, out of %s, looser", got, p.Name)
	}
	for _, want := range []string{"fabrikam/app is now acme/app.", "Transferring acme/app from organization fabrikam to organization acme changes:", "Looser:"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary %q lacks %q", got.Summary, want)
		}
	}
	c, err := db.ReadChain(ctx, moved)
	if err != nil {
		t.Fatal(err)
	}
	if c.Project != nil || c.Org.Level.Ref.ID != OrgKey("github.com", "300") || len(c.Org.Level.Settings) != 0 {
		t.Errorf("after a transfer: project %+v, organization %+v; want none and acme's, with no values", c.Project, c.Org)
	}
	if c.Repo.Level.Settings[levels.Label].Value != "mine" {
		t.Errorf("own label after a transfer = %v, want kept", c.Repo.Level.Settings[levels.Label].Value)
	}
	if repos, err := db.ProjectRepos(ctx, p.ID); err != nil || len(repos) != 0 {
		t.Errorf("project still holds %+v, %v", repos, err)
	}
	var owners []string
	rows, _ := db.pool.Query(ctx, `SELECT DISTINCT owner_id || ' ' || repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1`, RepoKey(appRepo.Host, appRepo.RepoID))
	owners, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if !slices.Equal(owners, []string{"300 acme/app"}) {
		t.Errorf("own settings noted under %q, want the new owner", owners)
	}
	v, _ := db.SettingsVersion(ctx)
	if q := pendingRechecks(t, db); !slices.Equal(q, []string{fmt.Sprintf("repo github.com:200 acme/app@%d", v)}) {
		t.Errorf("rechecks = %q", q)
	}
	if n := kicks.take(); n != 1 {
		t.Errorf("%d kicks, want 1", n)
	}
	oldOrg := orgRef(appRepo)
	newOrg := levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "300"), Name: "acme"}
	for _, l := range []levels.Ref{oldOrg, newOrg} {
		if a := auditWhats(t, db, l); len(a) == 0 || a[0] != "code host repository transferred: "+got.Summary {
			t.Errorf("audit at %s = %q", l.Name, a)
		}
	}
	if a := auditWhats(t, db, repoRef(moved)); len(a) < 2 || !strings.HasPrefix(a[0], "code host launchers paused: Paused: its 2 launchers were set up for the old owner.") ||
		a[1] != "code host repository transferred: "+got.Summary {
		t.Errorf("audit at the repository = %q", a)
	}
	if a := auditWhats(t, db, p.Ref()); len(a) == 0 || !strings.HasPrefix(a[0], "code host repository left: acme/app left project Mobile app") {
		t.Errorf("audit at the project = %q", a)
	}

	// Again (a redelivery): nothing more.
	before := len(auditWhats(t, db, repoRef(moved)))
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
		t.Fatal(err)
	}
	again, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: moved, OldName: "fabrikam/app", OldOwnerID: "100", Transferred: true, Paused: 2, Server: &server})
	if err != nil || again.Transferred || again.Renamed {
		t.Fatalf("again: %+v, %v; want nothing", again, err)
	}
	if n := len(auditWhats(t, db, repoRef(moved))); n != before {
		t.Errorf("again: %d audit entries, want %d", n, before)
	}
	if q := pendingRechecks(t, db); len(q) != 0 {
		t.Errorf("again: rechecks %q", q)
	}
}

// A transfer Mergepace can't describe (no server level, or nothing stored
// to tell where from) still moves, rechecks, and says it couldn't tell
// what got looser (fail closed): never "Nothing gets looser.".
func TestMoveHostRepoTransferUnknown(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	moved := Repository{Host: "github.com", OwnerID: "300", RepoID: "999", OwnerLogin: "acme", Name: "acme/new"}
	got, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: moved, OldName: "fabrikam/new", Transferred: true})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Transferred || !got.Looser || !strings.Contains(got.Summary, "couldn't tell what got looser") {
		t.Errorf("unknown transfer = %+v", got)
	}
	if q := pendingRechecks(t, db); len(q) != 1 || !strings.HasPrefix(q[0], "repo github.com:999 acme/new@") {
		t.Errorf("rechecks = %q", q)
	}
	if _, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: Repository{Host: "github.com", RepoID: "1", Name: "x/y"}}); err == nil {
		t.Error("a move with no owner ID was applied")
	}
}

// An organization renamed on the code host: its stored name and its
// repositories' names follow, with one audit entry; again, nothing.
func TestRenameHostOrg(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveRepo(ctx, webRepo, alice, []Change{{Setting: levels.Label, Op: SetValue, Value: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'fabrikam')`); err != nil {
		t.Fatal(err)
	}
	names, err := db.HostOrgRepoNames(ctx, "github.com", "100")
	if err != nil || !slices.Equal(names, []string{"fabrikam/app", "fabrikam/web"}) {
		t.Fatalf("repository names = %q, %v", names, err)
	}
	for i := range 2 {
		changed, err := db.RenameHostOrg(ctx, "github.com", "100", "fabrikam", "fabrikam-labs")
		if err != nil || changed != (i == 0) {
			t.Fatalf("rename %d: %v, %v; want changed only the first time", i, changed, err)
		}
	}
	names, err = db.HostOrgRepoNames(ctx, "github.com", "100")
	if err != nil || !slices.Equal(names, []string{"fabrikam-labs/app", "fabrikam-labs/web"}) {
		t.Errorf("repository names after = %q, %v", names, err)
	}
	c, err := db.ReadOrgChain(ctx, "github.com", "100", "")
	if err != nil || c.Org.Level.Ref.Name != "fabrikam-labs" {
		t.Errorf("organization after = %+v, %v", c.Org, err)
	}
	org := levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "100")}
	if a := auditWhats(t, db, org); len(a) == 0 || a[0] != "code host organization renamed: fabrikam is now fabrikam-labs." || slices.Contains(a[1:], a[0]) {
		t.Errorf("audit = %q", a)
	}
	if _, err := db.RenameHostOrg(ctx, "github.com", "100", "", "a/b"); err == nil {
		t.Error("a login with a slash was taken")
	}
}

// An uninstall keeps the organization's settings 30 days; installing it
// again brings them back. Uninstalled for good, they go only once its
// data was deleted after the uninstall, with an audit entry.
func TestUninstalledOrgKept30Days(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	org := orgRef(appRepo)
	if _, err := db.SetSetting(ctx, org, alice, levels.RiskyFiles, []string{"**/auth/**"}, 0, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, org, alice, levels.RiskyFiles, levels.Stricter, 1, "Only stricter below."); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	marked := func() (bool, *time.Time) {
		t.Helper()
		var installed bool
		var at *time.Time
		if err := db.pool.QueryRow(ctx, `SELECT installed, uninstalled_at FROM host_owners WHERE host = 'github.com' AND owner_id = '100'`).Scan(&installed, &at); err != nil {
			t.Fatal(err)
		}
		return installed, at
	}
	// A person's account with no row and no kind: nothing is marked.
	if err := db.UninstallHostOrg(ctx, "github.com", "100", "fabrikam", "", now); err != nil {
		t.Fatal(err)
	}
	if n, err := db.pool.Exec(ctx, `SELECT 1 FROM host_owners`); err != nil || n.RowsAffected() != 0 {
		t.Fatalf("an unknown kind added a row: %v", err)
	}
	if err := db.UninstallHostOrg(ctx, "github.com", "100", "fabrikam", OrgKind("Organization"), now.Add(-40*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A repeated uninstall keeps the first time.
	if err := db.UninstallHostOrg(ctx, "github.com", "100", "fabrikam", "organization", now); err != nil {
		t.Fatal(err)
	}
	if installed, at := marked(); installed || at == nil || now.Sub(*at) < 39*24*time.Hour {
		t.Fatalf("after the uninstall: installed %v at %v", installed, at)
	}
	// Kept: not deleted before its data was.
	if n, err := db.DeleteUninstalledOrgs(ctx, now); err != nil || n != 0 {
		t.Fatalf("deleted %d, %v before the organization's data went", n, err)
	}
	c, err := db.ReadOrgChain(ctx, "github.com", "100", "")
	if err != nil || c.Org.Level.Settings[levels.RiskyFiles].Lock != levels.Stricter {
		t.Fatalf("while uninstalled: %+v, %v; want the lock kept", c.Org, err)
	}
	// Installed again: back.
	back, err := db.InstallHostOrg(ctx, "github.com", "100", "fabrikam", nil)
	if err != nil || !back {
		t.Fatalf("install again: %v, %v", back, err)
	}
	if again, err := db.InstallHostOrg(ctx, "github.com", "100", "fabrikam", nil); err != nil || again {
		t.Fatalf("install twice: %v, %v", again, err)
	}
	if installed, at := marked(); !installed || at != nil {
		t.Fatalf("after installing again: installed %v at %v", installed, at)
	}
	if a := auditWhats(t, db, org); len(a) < 2 || !strings.HasPrefix(a[0], "code host app installed again:") || !strings.HasPrefix(a[1], "code host app uninstalled: Mergepace was uninstalled from fabrikam.") {
		t.Errorf("audit = %q", a)
	}
	// Uninstalled for good 31 days ago, its data deleted since: gone.
	gone := now.Add(-31 * 24 * time.Hour)
	if err := db.UninstallHostOrg(ctx, "github.com", "100", "fabrikam", "organization", gone); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO org_deletes (org, host, owner_id, reason, asked_at, due, finished)
		VALUES ('fabrikam', 'github.com', '100', 'uninstalled', $1, $2, $3)`, gone, gone.Add(30*24*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteUninstalledOrgs(ctx, now.Add(-2*24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("deleted %d, %v at 29 days", n, err)
	}
	if n, err := db.DeleteUninstalledOrgs(ctx, now); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want 1", n, err)
	}
	if n, err := db.DeleteUninstalledOrgs(ctx, now); err != nil || n != 0 {
		t.Fatalf("again: deleted %d, %v", n, err)
	}
	c, err = db.ReadOrgChain(ctx, "github.com", "100", "")
	if err != nil || len(c.Org.Level.Settings) != 0 {
		t.Errorf("after: %+v, %v; want no settings", c.Org, err)
	}
	if a := auditWhats(t, db, org); len(a) == 0 || a[0] != "server settings deleted: fabrikam's settings were deleted: Mergepace was uninstalled from it more than 30 days ago." {
		t.Errorf("audit = %q", a)
	}
}

// Uninstalling the app deletes every launcher secret at the organization
// and shared by its repositories at once and pauses those launchers, with one audit
// entry that names no secret; a repeated uninstall changes nothing more,
// and installing again brings them back paused and without secrets.
// Another organization's launchers and the repository's own keep theirs.
func TestUninstallDeletesLauncherSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '300', 'zeta')`); err != nil {
		t.Fatal(err)
	}
	for _, l := range []launcher.Launcher{
		levelLauncher(t, "l-org", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID)),
		levelLauncher(t, "l-web", launcher.LevelShared, OrgKey(appRepo.Host, appRepo.OwnerID)),
		levelLauncher(t, "l-api", launcher.LevelShared, OrgKey(appRepo.Host, appRepo.OwnerID)),
		levelLauncher(t, "l-zeta", launcher.LevelShared, "github.com:300"),
		levelLauncher(t, "l-zorg", launcher.LevelOrg, "github.com:300"),
		testLauncher(t, "l-repo", "fabrikam/app"),
	} {
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	paused := func() string {
		t.Helper()
		rows, err := db.pool.Query(ctx, `SELECT id FROM launchers WHERE paused ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(ids, ",")
	}
	// A secret still in the old column (saved by a server copy not
	// updated yet) goes too, so moving the secrets never brings it back.
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET secret = '\x01ab'::bytea WHERE id IN ('l-web', 'l-zorg')`); err != nil {
		t.Fatal(err)
	}
	const after = "l-api none,l-org none,l-repo conn,l-web none,l-zeta conn,l-zorg both"
	now := time.Now()
	if err := db.UninstallHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "organization", now); err != nil {
		t.Fatal(err)
	}
	if got := launcherSecretRows(t, db); got != after {
		t.Fatalf("after the uninstall: %s, want %s", got, after)
	}
	if got := paused(); got != "l-api,l-org,l-web" {
		t.Fatalf("paused after the uninstall: %s", got)
	}
	org := orgRef(appRepo)
	a := auditWhats(t, db, org)
	want := "code host launcher secrets deleted: Deleted the secrets of 3 launchers set at fabrikam or shared by its repositories, and paused them: Mergepace was uninstalled from fabrikam. After installing it again, set each secret again, then resume them."
	if len(a) < 2 || a[0] != want || !strings.HasPrefix(a[1], "code host app uninstalled:") {
		t.Fatalf("audit = %q", a)
	}
	// A launcher resumed and given a secret again while uninstalled: a
	// repeated uninstall changes nothing more.
	l := levelLauncher(t, "l-org", launcher.LevelOrg, OrgKey(appRepo.Host, appRepo.OwnerID))
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET paused = false WHERE id = 'l-org'`); err != nil {
		t.Fatal(err)
	}
	if err := db.UninstallHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "organization", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, want := launcherSecretRows(t, db), "l-api none,l-org conn,l-repo conn,l-web none,l-zeta conn,l-zorg both"; got != want {
		t.Fatalf("after a repeated uninstall: %s, want %s", got, want)
	}
	if got := paused(); got != "l-api,l-web" {
		t.Fatalf("paused after a repeated uninstall: %s", got)
	}
	if again := auditWhats(t, db, org); len(again) != len(a) {
		t.Fatalf("a repeated uninstall wrote %d more entries: %q", len(again)-len(a), again)
	}
	// Installed again: the others stay paused and without secrets.
	if back, err := db.InstallHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", nil); err != nil || !back {
		t.Fatalf("install again: %v, %v", back, err)
	}
	if got, want := launcherSecretRows(t, db), "l-api none,l-org conn,l-repo conn,l-web none,l-zeta conn,l-zorg both"; got != want {
		t.Fatalf("after installing again: %s, want %s", got, want)
	}
	if got := paused(); got != "l-api,l-web" {
		t.Fatalf("paused after installing again: %s", got)
	}
	// No entry holds a secret.
	for _, e := range auditWhats(t, db, org) {
		if strings.Contains(e, "s3cret") {
			t.Fatalf("an audit entry holds the secret: %q", e)
		}
	}
}

// The entry for one launcher speaks of it alone.
func TestUninstalledSecretsTextOne(t *testing.T) {
	t.Parallel()
	if got, want := uninstalledSecretsText("fabrikam", 1), "Deleted the secret of 1 launcher set at fabrikam or shared by its repositories, and paused it: Mergepace was uninstalled from fabrikam. After installing it again, set its secret again, then resume it."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// With no launchers at the organization or its projects, an uninstall
// writes no entry about secrets.
func TestUninstallNoLauncherSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	if err := db.AddLauncher(ctx, testLauncher(t, "l-repo", "fabrikam/app")); err != nil {
		t.Fatal(err)
	}
	if err := db.UninstallHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "organization", time.Now()); err != nil {
		t.Fatal(err)
	}
	if a := auditWhats(t, db, orgRef(appRepo)); len(a) != 1 || !strings.HasPrefix(a[0], "code host app uninstalled:") {
		t.Fatalf("audit = %q", a)
	}
	if got := launcherSecretRows(t, db); got != "l-repo conn" {
		t.Fatalf("the repository's launcher: %s", got)
	}
}
