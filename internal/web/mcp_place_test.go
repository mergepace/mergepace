package web

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// placeLevels is fakeLevels with organizations (orgsFake).
type placeLevels struct {
	*fakeLevels
	*orgsFake
}

// #5559: my_repos and repo_status name a repository's organization and
// project, and leave both out for one in no organization.
func TestRepoPlaceNamesOrganizationAndProject(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	of := fabrikamOrgs("")
	of.unlinkAll()
	of.link(workspaces.Account{Host: "github.com", OwnerID: "5", Login: "acme"})
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return placeLevels{fl, of} })
	fl.project = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Project, ID: "p1", Name: "Mobile app"}}}
	ctx := context.Background()

	one := map[string]string{"repo": "acme/app", "permission": "write"}
	app.addPlace(ctx, one)
	if one["organization"] != "FABRIKAM" || one["project"] != "Mobile app" {
		t.Errorf("my_repos row = %v, want organization FABRIKAM and project Mobile app", one)
	}
	if st := app.statusFor(ctx, "acme/app", route.Status{}); st.Organization != "FABRIKAM" || st.Project != "Mobile app" {
		t.Errorf("repo_status = %q / %q, want FABRIKAM / Mobile app", st.Organization, st.Project)
	}

	// In an organization but no project: only the organization.
	fl.project = nil
	app.LevelsChanged()
	if org, project := app.repoPlace(ctx, "acme/app"); org != "FABRIKAM" || project != "" {
		t.Errorf("no project: %q / %q", org, project)
	}

	// Its code account linked to none: nothing extra.
	of.unlinkAll()
	fl.project = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Project, ID: "p1", Name: "Mobile app"}}}
	app.LevelsChanged()
	one = map[string]string{"repo": "acme/app", "permission": "write"}
	app.addPlace(ctx, one)
	if len(one) != 2 {
		t.Errorf("a repository in no organization got %v, want repo and permission only", one)
	}
}
