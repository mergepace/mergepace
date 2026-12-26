package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// #5096: the app removed from one of an organization's two code accounts
// unlinks that code account only: its repositories leave the projects,
// the organization, its other code account, projects and launchers keep
// working, and the page lists the unlinked account for 30 days. A
// delivery sent again changes nothing.
func TestAppRemovalUnlinksOneAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	p, err := db.MakeProject(ctx, "github.com", "1001", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
		('github.com', '1', $1, 'acme/app'), ('github.com', '2', $1, 'beta/api')`, p.ID); err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct{ id, kind, key string }{{"l-org", "org", OrgKey("github.com", "1001")}, {"l-web", "shared", OrgKey("github.com", "1001")}} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, host, repo_id, level_kind, level_key)
			VALUES ($1, 'acme', 'webhook', 'builder', 'https://hooks.example.com/start', 's3cret'::bytea, now(), 'octo', 'github.com', '', $2, $3)`, l.id, l.kind, l.key); err != nil {
			t.Fatal(err)
		}
	}
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	beta, err := hosted.SealOrg(ctx, "beta", "c-beta", "beta-secret")
	if err != nil {
		t.Fatal(err)
	}

	// As the webhook does it: the uninstall first, then the unlink.
	if err := db.UninstallHostOrg(ctx, "github.com", "1001", "acme", "organization", now); err != nil {
		t.Fatal(err)
	}
	acme := workspaces.Account{Host: "github.com", OwnerID: "1001", Login: "acme"}
	got, ok, err := db.UnlinkAccountGone(ctx, acme, "GitHub organization acme", "the app was removed", now)
	if err != nil || !ok || got.ID != o.ID {
		t.Fatalf("UnlinkAccountGone = %+v, %v, %v", got, ok, err)
	}
	if _, linked, err := db.WorkspaceOfAccount(ctx, "github.com", "1001"); err != nil || linked {
		t.Errorf("acme is still linked: %v, %v", linked, err)
	}
	if held, linked, err := db.WorkspaceOfAccount(ctx, "github.com", "1002"); err != nil || !linked || held.ID != o.ID {
		t.Errorf("beta: %+v, %v, %v; want still linked", held, linked, err)
	}
	var repos []string
	rows, err := db.pool.Query(ctx, `SELECT repo_name FROM project_repos WHERE project_id = $1 ORDER BY repo_name`, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repos, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(repos, []string{"beta/api"}) {
		t.Errorf("project holds %v, %v; want only beta/api", repos, err)
	}
	var paused int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launchers WHERE paused OR secret IS NULL`).Scan(&paused); err != nil || paused != 0 {
		t.Errorf("%d launchers of the organization lost their secret, %v", paused, err)
	}
	if plain, err := hostedTestSealer(t, orgKeysTestKey, db).OpenContext(ctx, "c-beta", beta); err != nil || plain != "beta-secret" {
		t.Errorf("beta's secret: %q, %v", plain, err)
	}
	svc := workspaces.Service{Store: db, Now: func() time.Time { return now }}
	list, err := svc.Unlinked(ctx, o.ID)
	want := "GitHub organization acme was disconnected on " + now.Format("2 Jan 2006") + ": the app was removed."
	if err != nil || len(list) != 1 || list[0].Text != want || !list[0].ByCodeHost {
		t.Fatalf("Unlinked = %+v, %v; want %q", list, err, want)
	}
	// Sent again: nothing changes, no second entry.
	if _, ok, err := db.UnlinkAccountGone(ctx, acme, "GitHub organization acme", "the app was removed", now); err != nil || ok {
		t.Errorf("again: %v, %v", ok, err)
	}
	// Listed for 30 days only.
	later := workspaces.Service{Store: db, Now: func() time.Time { return now.Add(workspaces.UnlinkedKeep + time.Hour) }}
	if list, err := later.Unlinked(ctx, o.ID); err != nil || len(list) != 0 {
		t.Errorf("after 30 days: %+v, %v", list, err)
	}
}

// #5096: the app removed from an organization's only code account still
// takes its launchers' secrets, as before organizations.
func TestAppRemovalLastAccountDropsSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, host, repo_id, level_kind, level_key)
		VALUES ('l-org', 'acme', 'webhook', 'builder', 'https://hooks.example.com/start', 's3cret'::bytea, now(), 'octo', 'github.com', '', 'org', $1)`, OrgKey("github.com", "1001")); err != nil {
		t.Fatal(err)
	}
	if err := db.UninstallHostOrg(ctx, "github.com", "1001", "acme", "organization", time.Now()); err != nil {
		t.Fatal(err)
	}
	var paused bool
	if err := db.pool.QueryRow(ctx, `SELECT paused AND secret IS NULL FROM launchers WHERE id = 'l-org'`).Scan(&paused); err != nil || !paused {
		t.Errorf("the launcher kept its secret: %v, %v", paused, err)
	}
}
