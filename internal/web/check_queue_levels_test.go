package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// levelLaunchers is the fake launcher store where a launcher set at an
// organization (its Repo is the login) also serves that organization's
// repositories, as the real store's RepoLaunchers answers.
type levelLaunchers struct{ *fakeLaunchers }

func (f levelLaunchers) RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	out, err := f.fakeLaunchers.RepoLaunchers(ctx, repo)
	owner, _, _ := strings.Cut(repo, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.saved {
		if l.Level == launcher.LevelOrg && strings.EqualFold(l.Repo, owner) {
			out = append(out, l)
		}
	}
	return out, err
}

// levelsApp is a launcher server whose settings know acme/app and
// other/app.
func levelsApp(t *testing.T) *Server {
	t.Helper()
	app, _, db := launcherServer(t)
	app.Launch.Store = levelLaunchers{db}
	for _, repo := range []string{"acme/app", "other/app"} {
		if err := app.Settings.Set(settings.Settings{Repo: repo, Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 30}); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

// keepBoth keeps a decision for pull request 42 of each repository.
func keepBoth(app *Server) {
	for _, repo := range []string{"acme/app", "other/app"} {
		a := reviewerWaitAnswer()
		a.Repo = repo
		app.keepAnswer(a)
	}
}

func keptIn(app *Server, repo string) bool {
	_, _, ok := app.keptDecision(repo, 42)
	return ok
}

// #1867: a reviewer connection added at an organization writes the checks
// of that organization's repositories again, and of no other.
func TestOrgReviewerAddedRewritesChecks(t *testing.T) {
	t.Parallel()
	app := levelsApp(t)
	keepBoth(app)
	l := launcher.Launcher{ID: "l-org", Repo: "acme", Level: launcher.LevelOrg, LevelKey: "github.com/1", Role: launcher.RoleReviewer}
	if err := app.addNewLauncher(context.Background(), &l, "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	settleBackground(t, app)
	if keptIn(app, "acme/app") {
		t.Error("the organization's repository kept its old decision")
	}
	if !keptIn(app, "other/app") {
		t.Error("another organization's repository was written again")
	}
}

// #1867: resuming a paused reviewer connection writes the checks again.
func TestReviewerResumedRewritesChecks(t *testing.T) {
	t.Parallel()
	app := levelsApp(t)
	ctx := context.Background()
	l := launcher.Launcher{ID: "l-r", Repo: "acme/app", Role: launcher.RoleReviewer, Paused: true}
	if err := app.addNewLauncher(ctx, &l, "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	keepBoth(app)
	if _, err := app.setLauncherPausedFound(ctx, l, false, "octo"); err != nil {
		t.Fatal(err)
	}
	settleBackground(t, app)
	if keptIn(app, "acme/app") {
		t.Error("resuming kept the old decision")
	}
	if !keptIn(app, "other/app") {
		t.Error("another repository was written again")
	}
}

// #1867: removing a reviewer connection writes the checks again.
func TestReviewerRemovedRewritesChecks(t *testing.T) {
	t.Parallel()
	app := levelsApp(t)
	ctx := context.Background()
	l := launcher.Launcher{ID: "l-r", Repo: "acme/app", Role: launcher.RoleReviewer}
	if err := app.addNewLauncher(ctx, &l, "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	keepBoth(app)
	if _, _, found, err := app.removeLauncherNow(ctx, "acme/app", "l-r", "octo", false, ""); err != nil || !found {
		t.Fatalf("remove: found %v, err %v", found, err)
	}
	if keptIn(app, "acme/app") {
		t.Error("removing kept the old decision")
	}
}

// #1867: removing a reviewer connection set at an organization writes the
// checks of that organization's repositories again, and of no other.
func TestOrgReviewerRemovedRewritesChecks(t *testing.T) {
	t.Parallel()
	app := levelsApp(t)
	ctx := context.Background()
	l := launcher.Launcher{ID: "l-org", Repo: "acme", Level: launcher.LevelOrg, LevelKey: "github.com/1", Role: launcher.RoleReviewer}
	if err := app.addNewLauncher(ctx, &l, "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	settleBackground(t, app)
	keepBoth(app)
	if _, _, found, err := app.removeLauncherNow(ctx, "acme", "l-org", "octo", false, ""); err != nil || !found {
		t.Fatalf("remove: found %v, err %v", found, err)
	}
	settleBackground(t, app)
	if keptIn(app, "acme/app") {
		t.Error("removing kept the organization repository's old decision")
	}
	if !keptIn(app, "other/app") {
		t.Error("another organization's repository was written again")
	}
}

// #1867: a hand-out that ends with no verdict writes its pull request's
// check again; one still held doesn't (its own hand-out did).
func TestHandoutEndedRewritesCheck(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	app.CheckDelay = 1 // queued, and not run while the test looks
	recheckHandoutEnded(app, "acme/app", 42)
	if !queuedCheck(app, "acme/app", 42) {
		t.Fatal("the lapsed hand-out didn't queue its pull request's check")
	}
	app2, _ := checkSite(t, "", "")
	app2.CheckDelay = 1
	app2.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 42, Head: "abc123", StartID: "s-00000000a1", At: app2.Now()}))
	recheckHandoutEnded(app2, "acme/app", 42)
	if queuedCheck(app2, "acme/app", 42) {
		t.Fatal("a hand-out that is still held queued a check")
	}
}
