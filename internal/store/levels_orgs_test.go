package store

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// One parent per level (docs/design/orgs, "Levels and values"): two code
// accounts on two hosts linked to one organization share its values
// and its locks; a project applies only inside the organization its
// repository's code account is linked to; an unlinked code account's
// repositories get nothing from the organization or a project, and no
// project takes them.
func TestChainThroughTheOrganization(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	svc := workspaces.Service{Store: db}
	o, err := svc.Make(ctx, "FABRIKAM", workspaces.Person(alice))
	if err != nil {
		t.Fatal(err)
	}
	gl := Repository{Host: "gitlab.example", OwnerID: "7", RepoID: "9", OwnerLogin: "fabrikam-group", Name: "fabrikam-group/api"}
	for _, r := range []Repository{appRepo, gl} {
		if err := svc.Link(ctx, o.ID, workspaces.Account{Host: r.Host, OwnerID: r.OwnerID, Login: r.OwnerLogin}, workspaces.Person(alice)); err != nil {
			t.Fatal(err)
		}
	}
	// Saved through one code account, locked: both repositories get it.
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.ClaimMinutes, 45, 0, "45 minutes."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.ClaimMinutes, levels.Locked, 1, "Lock."); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Repository{appRepo, gl} {
		c, err := db.ReadChain(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		eff, err := levels.Resolve(c.Chain(), levels.Level{Ref: levels.Ref{Kind: levels.Server}})
		if err != nil {
			t.Fatal(err)
		}
		got := eff.Get(levels.ClaimMinutes)
		if got.Value != 45 || got.LockedBy == nil || got.LockedBy.Kind != levels.Org {
			t.Errorf("%s: claim minutes %+v, want 45 locked by the organization", r.Name, got)
		}
	}

	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.ReadChain(ctx, appRepo); c.Project == nil || c.Project.Level.Ref.ID != p.ID {
		t.Fatalf("project in the organization: %+v", c.Project)
	}

	// Unlinked: nothing from the organization or the project.
	if err := svc.Unlink(ctx, o.ID, workspaces.Account{Host: appRepo.Host, OwnerID: appRepo.OwnerID}, workspaces.Person(alice)); err != nil {
		t.Fatal(err)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if c.Project != nil {
		t.Errorf("unlinked: the project still applies: %+v", c.Project)
	}
	if len(c.Org.Level.Settings) != 0 {
		t.Errorf("unlinked: organization values %+v", c.Org.Level.Settings)
	}
	// The other code account keeps the organization's values.
	if c, _ := db.ReadChain(ctx, gl); c.Org.Level.Settings[levels.ClaimMinutes].Value != 45 {
		t.Errorf("still linked: %+v", c.Org.Level.Settings)
	}
	// No project takes a repository of an unlinked code account.
	if ok, err := db.RemoveRepo(ctx, p.ID, appRepo, alice); err != nil || !ok {
		t.Fatalf("remove: %v, %v", ok, err)
	}
	err = db.AddRepo(ctx, p.ID, appRepo, alice)
	if err == nil || !strings.Contains(err.Error(), workspaces.ErrNotInWorkspace.Error()) {
		t.Fatalf("add from an unlinked code account: %v", err)
	}
	err = db.MoveProjectRepos(ctx, RepoMoves{Repos: []MovedRepo{{Repo: webRepo}}, To: p.ID, Who: alice})
	if err == nil || !strings.Contains(err.Error(), workspaces.ErrNotInWorkspace.Error()) {
		t.Fatalf("move from an unlinked code account: %v", err)
	}
}
