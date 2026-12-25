package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/levels"
	"reflect"
	"strings"
	"testing"
)

// An organization's own level read alone, with its versions, for the
// settings API (#215), and a project with its organization's level above
// it, and no repository: a project holds no settings of its own (#327).
func TestReadOrgAndProjectChain(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "org-ready", 0, "Task label: org-ready."); err != nil {
		t.Fatal(err)
	}

	c, err := db.ReadOrgChain(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam")
	if err != nil {
		t.Fatal(err)
	}
	if c.Project != nil || c.Repo != nil || c.Org == nil || c.Org.Level.Ref.ID != OrgKey(appRepo.Host, appRepo.OwnerID) || c.Org.Level.Ref.Name != "fabrikam" {
		t.Fatalf("org chain = %+v", c)
	}
	if c.Org.Level.Settings[levels.Label].Value != "org-ready" || c.Org.Version(levels.Label) != 1 || c.SettingsVersion != 1 {
		t.Errorf("org level %+v versions %v, counter %d", c.Org.Level, c.Org.Versions, c.SettingsVersion)
	}
	// An organization nothing was saved for is empty, not an error.
	if c, err := db.ReadOrgChain(ctx, "github.com", "999", "other"); err != nil || len(c.Org.Level.Settings) != 0 || c.Org.Level.Ref.Name != "other" {
		t.Errorf("empty org chain = %+v, %v", c, err)
	}
	if _, err := db.ReadOrgChain(ctx, "", "100", "fabrikam"); err == nil {
		t.Error("an organization without its host was read")
	}

	c, got, err := db.ReadProjectChain(ctx, strings.ToUpper(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != p.ID || got.OwnerID != appRepo.OwnerID || got.Host != appRepo.Host || c.Repo != nil {
		t.Fatalf("project = %+v, chain %+v", got, c)
	}
	if c.Project == nil || c.Project.Ref() != p.Ref() || c.Project.Host != appRepo.Host || c.Project.OwnerID != appRepo.OwnerID {
		t.Errorf("chain's project = %+v, want %+v", c.Project, p)
	}
	if c.Org.Level.Ref.ID != OrgKey(appRepo.Host, appRepo.OwnerID) || c.Org.Level.Settings[levels.Label].Value != "org-ready" {
		t.Errorf("project's organization %+v", c.Org.Level)
	}
	for _, id := range []string{"not-a-uuid", "0190a1b2-0000-7000-8000-000000000000"} {
		if _, _, err := db.ReadProjectChain(ctx, id); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("project %q: %v, want ErrProjectNotFound", id, err)
		}
	}
}

// LevelsBelow lists the lower levels that set their own value: an
// organization's repositories (in a project, or noting it as their owner);
// not another organization's, not a level whose row has no value, not
// another setting. A project holds no settings (#327), so nothing is below
// it.
func TestLevelsBelow(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	other := Repository{Host: "github.com", OwnerID: "101", RepoID: "300", OwnerLogin: "zed", Name: "zed/app"}
	gone := Repository{Host: "github.com", OwnerID: "100", RepoID: "202", OwnerLogin: "fabrikam", Name: "fabrikam/gone"}
	set := func(ref levels.Ref, s levels.Setting, v any) {
		t.Helper()
		if _, err := db.Save(ctx, ref, alice, []Change{{Setting: s, Op: SetValue, Value: v}}); err != nil {
			t.Fatal(err)
		}
	}
	setRepo := func(r Repository, s levels.Setting, v any) {
		t.Helper()
		if _, err := db.SaveRepo(ctx, r, alice, []Change{{Setting: s, Op: SetValue, Value: v}}); err != nil {
			t.Fatal(err)
		}
	}
	set(repoRef(appRepo), levels.Agents, levels.AgentRange{Fewest: 2, Most: 4}) // found through its project
	setRepo(webRepo, levels.Agents, levels.AgentRange{Fewest: 1, Most: 2})      // through its row's owner
	setRepo(other, levels.Agents, levels.AgentRange{Fewest: 1, Most: 9})        // another organization
	setRepo(gone, levels.Agents, levels.AgentRange{Fewest: 1, Most: 5})
	if _, err := db.UseParentValue(ctx, repoRef(gone), alice, levels.Agents, 1, "Use the parent."); err != nil {
		t.Fatal(err)
	}
	setRepo(webRepo, levels.Label, "ready") // another setting

	b, err := db.LevelsBelow(ctx, orgRef(appRepo), levels.Agents)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range b.Values {
		got = append(got, fmt.Sprintf("%s %s %v v%d", v.Level.Kind, v.Level.Name, v.Value, v.Version))
	}
	want := []string{"repo fabrikam/app {2 4} v1", "repo fabrikam/web {1 2} v1"}
	if fmt.Sprint(got) != fmt.Sprint(want) || b.More != 0 {
		t.Errorf("below the organization: %q (more %d), want %q", got, b.More, want)
	}
	// The page's one read: every setting the repositories set themselves,
	// not one taken back and not another organization's.
	changed, err := db.ChangedBelow(ctx, orgRef(appRepo))
	if want := map[levels.Setting][]string{levels.Agents: {"fabrikam/app", "fabrikam/web"}, levels.Label: {"fabrikam/web"}}; err != nil || !reflect.DeepEqual(changed, want) {
		t.Errorf("changed below the organization: %v, %v; want %v", changed, err, want)
	}
	if changed, err := db.ChangedBelow(ctx, repoRef(appRepo)); err != nil || len(changed) != 0 {
		t.Errorf("changed below a repository: %v, %v; want nothing", changed, err)
	}
	if b, err := db.LevelsBelow(ctx, p.Ref(), levels.Agents); err != nil || len(b.Values) != 0 {
		t.Errorf("below a project: %+v, %v; want nothing", b, err)
	}
	if b, err := db.LevelsBelow(ctx, repoRef(appRepo), levels.Agents); err != nil || len(b.Values) != 0 {
		t.Errorf("below a repository: %+v, %v; want nothing", b, err)
	}
}

// A repository in no project whose values were only ever saved by
// Mergepace itself is listed below its organization when the save notes
// its IDs (SaveRepoAsServer, #3010); one saved by plain SaveAsServer has no
// owner on its rows and isn't, which is why levels never save that way.
func TestLevelsBelowSavedAsServer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	plain := Repository{Host: "github.com", OwnerID: "100", RepoID: "210", OwnerLogin: "fabrikam", Name: "fabrikam/plain"}
	if _, err := db.SaveAsServer(ctx, repoRef(plain), []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveRepoAsServer(ctx, webRepo, []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only"}}); err != nil {
		t.Fatal(err)
	}
	b, err := db.LevelsBelow(ctx, orgRef(webRepo), levels.Mode)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range b.Values {
		got = append(got, v.Level.Name)
	}
	if fmt.Sprint(got) != "[fabrikam/web]" {
		t.Errorf("below the organization: %q, want only fabrikam/web", got)
	}
	// Its IDs are needed, as for SaveRepo; and it is Mergepace's change.
	if _, err := db.SaveRepoAsServer(ctx, Repository{Host: "github.com", RepoID: "211", Name: "fabrikam/x"}, []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only"}}); err == nil {
		t.Error("a save without the owner's ID was taken")
	}
	h, err := db.History(ctx, repoRef(webRepo), levels.Mode)
	if err != nil || len(h) != 1 || h[0].By != ServerWho {
		t.Errorf("history: %+v, %v; want one change by Mergepace", h, err)
	}
}
