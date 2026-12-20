package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// levelsOn gives app a real database for settings at levels, with
// acme/app (ID 42, owner 100 on app's code host) in project Mobile, and
// returns the database and the project.
func levelsOn(t *testing.T, app *Server) (*store.DB, store.Project) {
	t.Helper()
	db := sharedDB(t)
	app.LevelsDB = func() LevelsStore { return db }
	ctx := context.Background()
	host := app.GitHub.Host()
	who := store.Who{ID: "1", Login: "octo"}
	p, err := db.MakeProject(ctx, host, "100", "acme", "Mobile", who)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, store.Repository{Host: host, OwnerID: "100", RepoID: "42", OwnerLogin: "acme", Name: "acme/app"}, who); err != nil {
		t.Fatal(err)
	}
	return db, p
}

// firstAudit is the newest audit entry at level, as what: summary.
func firstAudit(t *testing.T, db *store.DB, level levels.Ref) string {
	t.Helper()
	list, err := db.AuditFor(context.Background(), level, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		return ""
	}
	return list[0].What + ": " + list[0].Summary
}

// #219: a transfer confirmed with the code host leaves the repository's
// project and its old organization's values, writes the transfer's audit
// entry (what changed, the launchers paused) and queues the recheck of
// its open pull requests; a rename keeps its project, under the new name.
func TestWebhookTransferMovesLevels(t *testing.T) {
	t.Parallel()
	app, base, _, h, _, _ := renameServer(t)
	db, p := levelsOn(t, app)
	ctx := context.Background()
	host := app.GitHub.Host()

	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","owner":{"login":"acme","id":100}},"installation":{"id":7},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if repos, err := db.ProjectRepos(ctx, p.ID); err != nil || len(repos) != 1 || repos[0].Name != "acme/new" {
		t.Fatalf("after a rename the project holds %+v, %v; want acme/new", repos, err)
	}
	repoLevel := levels.Ref{Kind: levels.Repo, ID: store.RepoKey(host, "42")}
	if got := firstAudit(t, db, repoLevel); got != "repository renamed: acme/app is now acme/new." {
		t.Errorf("rename audit = %q", got)
	}

	h.set("other/new", "42")
	body = `{"action":"transferred","repository":{"id":42,"full_name":"other/new","owner":{"login":"other","id":300}},"installation":{"id":7},"changes":{"owner":{"from":{"organization":{"login":"acme","id":100}}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("transferred: %d", code)
	}
	if repos, err := db.ProjectRepos(ctx, p.ID); err != nil || len(repos) != 0 {
		t.Errorf("after a transfer the project holds %+v, %v; want none", repos, err)
	}
	if got := firstAudit(t, db, repoLevel); !strings.HasPrefix(got, "launchers paused: Paused: its launcher was set up for the old owner.") {
		t.Errorf("repository's audit = %q, want its launcher paused", got)
	}
	got := firstAudit(t, db, levels.Ref{Kind: levels.Org, ID: store.OrgKey(host, "100")})
	for _, want := range []string{"repository transferred: acme/new is now other/new.", "Transferring other/new from organization acme to organization other changes:"} {
		if !strings.Contains(got, want) {
			t.Errorf("old organization's audit %q lacks %q", got, want)
		}
	}
	if left := firstAudit(t, db, p.Ref()); !strings.HasPrefix(left, "repository left: other/new left project Mobile") {
		t.Errorf("project's audit = %q", left)
	}
	rc, err := db.TakeRechecks(ctx, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rc {
		found = found || r.Kind == levels.Repo && r.Key == store.RepoKey(host, "42") && r.Name == "other/new"
	}
	if !found {
		t.Errorf("rechecks queued = %+v, want other/new's", rc)
	}
}

// #219: an organization renamed counts once GitHub answers for one of its
// repositories under the new login with the organization's ID: its name
// and its repositories' names follow. Another owner's answer changes
// nothing.
func TestWebhookOrganizationRenamed(t *testing.T) {
	t.Parallel()
	app, base, _, h, repos, _ := renameServer(t)
	db, p := levelsOn(t, app)
	ctx := context.Background()
	host := app.GitHub.Host()
	h.set("acme2/app", "42")
	repos.mu.Lock()
	repos.owners = map[string]github.RepoOwner{"acme2": {Login: "acme2", ID: 999, Type: "Organization"}}
	repos.mu.Unlock()
	body := `{"action":"renamed","organization":{"login":"acme2","id":100},"changes":{"login":{"from":"acme"}},"installation":{"id":7}}`
	if code := deliver(t, base, "organization", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("another owner: %d", code)
	}
	if list, _ := db.ProjectRepos(ctx, p.ID); len(list) != 1 || list[0].Name != "acme/app" {
		t.Fatalf("renamed although GitHub names another owner: %+v", list)
	}

	repos.mu.Lock()
	repos.owners["acme2"] = github.RepoOwner{Login: "acme2", ID: 100, Type: "Organization"}
	repos.mu.Unlock()
	body = `{"action":"renamed","organization":{"login":"acme2","id":100},"changes":{"login":{"from":"acme"}},"installation":{"id":7},"sender":{"login":"octo"}}`
	if code := deliver(t, base, "organization", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if list, _ := db.ProjectRepos(ctx, p.ID); len(list) != 1 || list[0].Name != "acme2/app" {
		t.Errorf("project holds %+v, want acme2/app", list)
	}
	if got := firstAudit(t, db, levels.Ref{Kind: levels.Org, ID: store.OrgKey(host, "100")}); got != "organization renamed: acme is now acme2." {
		t.Errorf("audit = %q", got)
	}
	// A body that isn't an organization's is refused as that event.
	bad := `{"action":"renamed","repository":{"id":42,"full_name":"acme2/app"},"organization":{"login":"x","id":100}}`
	if code := deliver(t, base, "organization", bad, sign("s3cret", bad)); code != http.StatusBadRequest {
		t.Errorf("repository body as organization: %d, want 400", code)
	}
}

// #219: the app uninstalled from an organization (confirmed) marks its
// level uninstalled, with an audit entry, and (#5096) unlinks it from its
// organization, which keeps its settings for its other code accounts;
// installed again, the audit says so, and the code account isn't linked
// to that organization again until an owner of it and an admin of the
// organization link it.
func TestWebhookUninstallKeepsOrgLevel(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !reached.Load() {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"id":5,"full_name":"acme/app"}`)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	app.Launch.Store = orgDeleteLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, od}
	db := sharedDB(t)
	app.LevelsDB = func() LevelsStore { return db }
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	defer app.orgDeleter().wg.Wait()
	ctx := context.Background()
	org := levels.Ref{Kind: levels.Org, ID: store.OrgKey(client.Host(), "9"), Name: "acme"}
	if _, err := db.SetSetting(ctx, org, store.Who{ID: "1", Login: "octo"}, levels.RiskyFiles, []string{"**/auth/**"}, 0, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	svc := workspaces.Service{Store: db}
	made, linked, err := svc.ForRepo(ctx, client.Host(), "9")
	if err != nil || !linked {
		t.Fatalf("acme's organization: %v, %v", linked, err)
	}
	if err := svc.Link(ctx, made.ID, workspaces.Account{Host: client.Host(), OwnerID: "10"}, workspaces.Person{ID: "1", Login: "octo"}); err != nil {
		t.Fatal(err)
	}

	gone := `{"action":"deleted","installation":{"id":6,"account":{"login":"acme","id":9,"type":"Organization"}},"repositories":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", gone); code != http.StatusNoContent {
		t.Fatalf("uninstalled: %d %q", code, text)
	}
	if got := firstAudit(t, db, org); !strings.HasPrefix(got, "app uninstalled: Mergepace was uninstalled from acme. Its settings are kept 30 days") {
		t.Errorf("audit after the uninstall = %q", got)
	}
	c, err := db.ReadOrgChain(ctx, client.Host(), "10", "")
	if err != nil || len(c.Org.Level.Settings) != 1 {
		t.Errorf("the organization's settings while acme is uninstalled: %+v, %v; want kept", c.Org, err)
	}
	if _, linked, err := svc.ForRepo(ctx, client.Host(), "9"); err != nil || linked {
		t.Errorf("acme is still linked after the uninstall: %v, %v", linked, err)
	}

	reached.Store(true)
	back := `{"action":"created","installation":{"id":7,"account":{"login":"acme","id":9,"type":"Organization"}},"repositories":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", back); code != http.StatusNoContent {
		t.Fatalf("installed again: %d %q", code, text)
	}
	if got := firstAudit(t, db, org); got != "app installed again: Mergepace was installed again on acme: its settings are back." {
		t.Errorf("audit after installing again = %q", got)
	}
	// Seen again, it gets an organization of its own, as any code
	// account linked to none does; never the one it was unlinked from.
	if again, _, err := svc.ForRepo(ctx, client.Host(), "9"); err != nil || again.ID == made.ID {
		t.Errorf("acme was linked to its old organization again on its own: %+v, %v", again, err)
	}
}

// #5096: the app removed from one of an organization's two code accounts
// (confirmed) unlinks that code account only, with the audit entry the
// organization's page lists; the other stays linked. One the code host
// doesn't confirm (the app still reaches the repository) unlinks nothing.
func TestWebhookAppRemovalUnlinksOneAccount(t *testing.T) {
	t.Parallel()
	var removed atomic.Bool
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if removed.Load() {
			http.NotFound(w, r) // the app reaches none of them any more
			return
		}
		io.WriteString(w, `{"id":5,"full_name":"acme/app"}`)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	app.Launch.Store = orgDeleteLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, od}
	db := sharedDB(t)
	app.LevelsDB = func() LevelsStore { return db }
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	defer app.orgDeleter().wg.Wait()
	ctx := context.Background()
	by := workspaces.Person{ID: "1", Login: "octo"}
	svc := workspaces.Service{Store: db, Now: func() time.Time { return now }}
	o, err := svc.Make(ctx, "FABRIKAM", by)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"9", "10"} {
		if err := svc.Link(ctx, o.ID, workspaces.Account{Host: client.Host(), OwnerID: id}, by); err != nil {
			t.Fatal(err)
		}
	}

	gone := `{"action":"deleted","installation":{"id":6,"account":{"login":"acme","id":9,"type":"Organization"}},"repositories":[{"full_name":"acme/app"}]}`
	deliverBody(t, srv.URL, "installation", gone)
	if _, linked, err := svc.ForRepo(ctx, client.Host(), "9"); err != nil || !linked {
		t.Fatalf("an uninstall the code host doesn't confirm unlinked acme: %v, %v", linked, err)
	}
	removed.Store(true)
	gone = `{"action":"deleted","installation":{"id":7,"account":{"login":"acme","id":9,"type":"Organization"}},"repositories":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", gone); code != http.StatusNoContent {
		t.Fatalf("uninstalled: %d %q", code, text)
	}
	if _, linked, err := svc.ForRepo(ctx, client.Host(), "9"); err != nil || linked {
		t.Errorf("acme is still linked: %v, %v", linked, err)
	}
	if held, linked, err := svc.ForRepo(ctx, client.Host(), "10"); err != nil || !linked || held.ID != o.ID {
		t.Errorf("the other code account: %+v, %v, %v; want still linked", held, linked, err)
	}
	list, err := svc.Unlinked(ctx, o.ID)
	want := "GitHub organization acme was unlinked on 30 Nov 2026: the app was removed."
	if err != nil || len(list) != 1 || list[0].Text != want || !list[0].ByCodeHost {
		t.Errorf("Unlinked = %+v, %v; want one: %q", list, err, want)
	}
}
