package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

func TestProjectsTabListsProjectsForAdmins(t *testing.T) {
	t.Parallel()
	o, _ := projectsPageSite(t)
	code, page := o.get("/w/acme/projects")
	if code != http.StatusOK {
		t.Fatalf("status %d:\n%s", code, page)
	}
	wantIn(t, "projects", page, `<h2 id="projects-title">Projects</h2>`, "Mobile app", "Client X", "acme/app", "1 repository", "0 repositories",
		"Make a project", "Rename", "Delete", "Move to", `aria-label="Move acme/app"`, `aria-label="Move to, for acme/app"`,
		"A repository is in one project at most.")
	wantNotIn(t, "projects", page, "Coming soon", "No projects yet", "Move it", "Nothing changes until")
}

func TestProjectsTabWithNoProject(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	fp.projects = map[string]store.Project{}
	fp.in = ""
	_, page := o.get("/w/acme/projects")
	wantIn(t, "no_projects", page, "No projects yet. A project groups repositories your team follows together, so their numbers add up. Make one, then move repositories into it.",
		"Make a project", "Not in a project", "acme/app")
}

func TestProjectsTabNonMembersSeeNoButtons(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	o.role(acmeMember, http.StatusOK)
	o.perm("read")
	_, page := o.get("/w/acme/projects")
	wantIn(t, "member", page, "Mobile app", "acme/app", "Only members of this workspace")
	wantNotIn(t, "member", page, "Make a project", "Rename", ">Delete<", ">Move<", "Move to", "Undo the delete")
	for _, f := range []map[string]string{
		{"act": "make", "name": "Sneaky"},
		{"act": "rename", "project": apiProjectID, "name": "Sneaky"},
		{"act": "move", "repo": "acme/app", "to": apiProject2ID},
		{"act": "delete", "project": apiProjectID},
	} {
		kv := []string{}
		for k, v := range f {
			kv = append(kv, k, v)
		}
		code, _ := o.post("/w/acme/projects", form(kv...))
		if code != http.StatusForbidden {
			t.Errorf("member's %s: %d, want 403", f["act"], code)
		}
	}
	in, moves, deletes, _ := fp.state()
	if in != apiProjectID || len(moves) != 0 || len(deletes) != 0 || len(fp.projects) != 2 {
		t.Errorf("a member changed projects: in %q, %d moves, %d deletes, %d projects", in, len(moves), len(deletes), len(fp.projects))
	}
}

func TestProjectsMoveShowsPreviewThenMoves(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	// Moving out of Mobile app, which has a looser rule than the org's.
	code, page := o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app", "to", apiProject2ID))
	if code != http.StatusOK {
		t.Fatalf("preview: %d\n%s", code, page)
	}
	wantIn(t, "preview", page, "Moving acme/app from project Mobile app to project Client X changes:", "Nothing changes until you move it.", ">Move it<", "Cancel", `id="preview"`, "data-focus")
	if in, moves, _, _ := fp.state(); in != apiProjectID || len(moves) != 0 {
		t.Fatalf("the preview moved it: in %q, %d moves", in, len(moves))
	}
	versions := versionsOfPage(t, page)
	// A "Move it" with no preview behind it only shows the preview.
	code, page = o.post("/w/acme/projects", form("act", "move", "repo", "acme/app", "to", apiProject2ID))
	if _, moves, _, _ := fp.state(); code != http.StatusOK || len(moves) != 0 || !strings.Contains(page, "Nothing changes until you move it.") {
		t.Fatalf("move without a preview: %d, %d moves\n%s", code, len(moves), page)
	}
	code, page = o.post("/w/acme/projects", form("act", "move", "repo", "acme/app", "to", apiProject2ID, "versions", versions))
	if code != http.StatusOK {
		t.Fatalf("move: %d\n%s", code, page)
	}
	wantIn(t, "moved", page, "Moved acme/app to project Client X.")
	if in, moves, _, _ := fp.state(); in != apiProject2ID || len(moves) != 1 {
		t.Errorf("after the move: in %q, %d moves", in, len(moves))
	}
}

func TestProjectsMoveOutAndLooserLinesFirst(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	// The repository asks for a reviewer agent; the organization asks for
	// nobody. A project holds no settings (#327): moving out changes none.
	fp.put(apiRepo, levels.Reviewers, levels.Entry{Value: map[string]any{"mode": "agent"}})
	_, page := o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app", "to", ""))
	wantIn(t, "out", page, "Moving acme/app from project Mobile app to", "Nothing gets looser.", "Nothing changes until you move it.")
	if i, j := strings.Index(page, "Looser:"), strings.Index(page, "Nothing changes until"); strings.Contains(page, "Looser:") && i > j {
		t.Errorf("a looser line comes after the end of the preview:\n%s", page)
	}
}

func TestProjectsStalePreviewShowsTheNewOne(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	_, page := o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app", "to", apiProject2ID))
	versions := versionsOfPage(t, page)
	// The organization changed a setting after the preview.
	fp.put(apiOrg, levels.Label, levels.Entry{Value: "agents"})
	code, page := o.post("/w/acme/projects", form("act", "move", "repo", "acme/app", "to", apiProject2ID, "versions", versions))
	if code != http.StatusConflict {
		t.Errorf("stale move: %d, want 409", code)
	}
	wantIn(t, "stale", page, "Something changed since this preview. Here is the new one.", "Nothing changes until you move it.", ">Move it<")
	if in, moves, _, _ := fp.state(); in != apiProjectID || len(moves) != 0 {
		t.Errorf("a stale preview moved it: in %q, %d moves", in, len(moves))
	}
	// The new preview's own versions go through.
	code, _ = o.post("/w/acme/projects", form("act", "move", "repo", "acme/app", "to", apiProject2ID, "versions", versionsOfPage(t, page)))
	if in, _, _, _ := fp.state(); code != http.StatusOK || in != apiProject2ID {
		t.Errorf("the new preview didn't move it: %d, in %q", code, in)
	}
}

func TestProjectsMoveRefusesWithoutAChoiceOrAnotherOrg(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	code, page := o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app"))
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, projectsNoPick) {
		t.Errorf("no choice: %d\n%s", code, page)
	}
	code, page = o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app", "to", apiProjectID))
	if code != http.StatusConflict || !strings.Contains(page, "already in project Mobile app") {
		t.Errorf("same project: %d\n%s", code, page)
	}
	if _, moves, _, _ := fp.state(); len(moves) != 0 {
		t.Errorf("%d moves", len(moves))
	}
}

func TestProjectsDeleteAndUndoOnlyAfterConfirming(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	_, page := o.post("/w/acme/projects", form("act", "delete-preview", "project", apiProjectID))
	wantIn(t, "delete preview", page, "Deleting project Mobile app moves its 1 repository", "Nothing changes until you delete it.", ">Delete it<", "Cancel", "data-focus")
	if _, _, deletes, _ := fp.state(); len(deletes) != 0 {
		t.Fatalf("the preview deleted it")
	}
	versions := versionsOfPage(t, page)
	// Without its preview's versions a delete only shows the preview.
	code, _ := o.post("/w/acme/projects", form("act", "delete", "project", apiProjectID))
	if _, _, deletes, _ := fp.state(); code != http.StatusOK || len(deletes) != 0 {
		t.Fatalf("delete without a preview: %d, %d deletes", code, len(deletes))
	}
	code, page = o.post("/w/acme/projects", form("act", "delete", "project", apiProjectID, "versions", versions))
	if _, _, deletes, _ := fp.state(); code != http.StatusOK || len(deletes) != 1 {
		t.Fatalf("delete: %d, %d deletes\n%s", code, len(deletes), page)
	}
	wantIn(t, "deleted", page, "Deleted project Mobile app. It is kept 30 days, so you can undo the delete.", "Deleted in the last 30 days", "Undo the delete")
	wantNotIn(t, "deleted", page, `id="project-`+apiProjectID+`"`)
	// Undo: its own preview first.
	_, page = o.post("/w/acme/projects", form("act", "undo-preview", "project", apiProjectID))
	wantIn(t, "undo preview", page, "Undoing the delete brings back project Mobile app", "Nothing changes until you undo the delete.", ">Undo the delete<")
	if len(fp.undos) != 0 {
		t.Fatalf("the undo's preview undid it")
	}
	code, page = o.post("/w/acme/projects", form("act", "undo", "project", apiProjectID, "versions", versionsOfPage(t, page)))
	if code != http.StatusOK || len(fp.undos) != 1 {
		t.Fatalf("undo: %d, %d undos\n%s", code, len(fp.undos), page)
	}
	wantIn(t, "undone", page, "Brought back project Mobile app.")
}

func TestProjectsStaleDeleteShowsTheNewPreview(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	_, page := o.post("/w/acme/projects", form("act", "delete-preview", "project", apiProjectID))
	versions := versionsOfPage(t, page)
	fp.put(apiOrg, levels.Label, levels.Entry{Value: "agents"})
	code, page := o.post("/w/acme/projects", form("act", "delete", "project", apiProjectID, "versions", versions))
	if _, _, deletes, _ := fp.state(); code != http.StatusConflict || len(deletes) != 0 {
		t.Fatalf("stale delete: %d, %d deletes", code, len(deletes))
	}
	wantIn(t, "stale delete", page, "Something changed since this preview. Here is the new one.", ">Delete it<")
}

func TestProjectsMakeAndRename(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	code, page := o.post("/w/acme/projects", form("act", "make", "name", "  "))
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, projectsNotNamed) {
		t.Errorf("no name: %d\n%s", code, page)
	}
	code, page = o.post("/w/acme/projects", form("act", "make", "name", "client x"))
	if code != http.StatusConflict || !strings.Contains(page, "Nothing changed.") || !strings.Contains(page, `value="client x"`) {
		t.Errorf("a name in use: %d\n%s", code, page)
	}
	code, page = o.post("/w/acme/projects", form("act", "make", "name", "Web"))
	wantIn(t, "made", page, "Made project Web. Move repositories into it next.")
	if code != http.StatusOK || len(fp.projects) != 3 {
		t.Errorf("make: %d, %d projects", code, len(fp.projects))
	}
	code, page = o.post("/w/acme/projects", form("act", "rename", "project", apiProject2ID, "name", "Client Y"))
	wantIn(t, "renamed", page, "Renamed project Client X to Client Y.")
	if code != http.StatusOK || fp.projects[apiProject2ID].Name != "Client Y" {
		t.Errorf("rename: %d, %q", code, fp.projects[apiProject2ID].Name)
	}
	// A project of another organization is not found here.
	code, _ = o.post("/w/acme/projects", form("act", "delete-preview", "project", "0190a1b2-0000-7000-8000-0000000000ff"))
	if code != http.StatusNotFound {
		t.Errorf("unknown project: %d, want 404", code)
	}
}

func TestProjectsFormsAnswerHtmxWithTheBlockAlone(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	hx := func(r *http.Request) *http.Request { r.Header.Set("HX-Request", "true"); return r }
	code, page := o.post("/w/acme/projects", form("act", "move-preview", "repo", "acme/app", "to", apiProject2ID), hx)
	if code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(page), "<section") || strings.Contains(page, "<html") {
		t.Fatalf("htmx preview: %d, want the Projects block alone:\n%s", code, page)
	}
	wantIn(t, "htmx preview", page, `id="projects"`, "Nothing changes until you move it.", `hx-post="/w/acme/projects"`)
	// A problem is said inside the block, with a 200 htmx swaps in.
	code, page = o.post("/w/acme/projects", form("act", "make", "name", ""), hx)
	if code != http.StatusOK || !strings.Contains(page, projectsNotNamed) {
		t.Errorf("htmx problem: %d\n%s", code, page)
	}
	if _, moves, _, _ := fp.state(); len(moves) != 0 {
		t.Errorf("%d moves", len(moves))
	}
}

// The Projects tab: "Make a project" lists the organization's repositories
// with where each is now; ticking some shows one preview, then "Make it";
// each project's "Add repositories" does the same into that project.
func TestProjectsTabMakeAndAddWithRepos(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	withWebRepo(o)
	_, page := o.get("/w/acme/projects")
	wantIn(t, "checklist", page, `name="repo" value="acme/app"`, `name="repo" value="acme/web"`, "now in Mobile app", "not in a project", "Add repositories")
	// "Add repositories" of Mobile app doesn't offer acme/app, already there.
	i := strings.Index(page, `id="project-`+apiProjectID+`"`)
	if i < 0 {
		t.Fatalf("no Mobile app on the page:\n%s", page)
	}
	mine, _, _ := strings.Cut(page[i:], "</details>\n    </div>") // up to the end of its buttons
	if strings.Count(mine, `name="repo" value="acme/app"`) != 0 || !strings.Contains(mine, `name="repo" value="acme/web"`) {
		t.Errorf("Mobile app's Add repositories lists the wrong repositories:\n%s", mine)
	}
	// Make: the name and two repositories: the preview, nothing made yet.
	code, page := o.post("/w/acme/projects", url.Values{"act": {"make"}, "name": {"Website"}, "repo": {"acme/app", "acme/web"}})
	if code != http.StatusOK {
		t.Fatalf("make preview: %d\n%s", code, page)
	}
	wantIn(t, "make preview", page, "Making project Website with 2 repositories changes:", "Nothing changes until you make it.", ">Make it<", "Cancel")
	if len(fp.made) != 0 || len(fp.projects) != 2 {
		t.Fatal("the preview made a project")
	}
	versions := versionsOfPage(t, page)
	// A change since the preview shows the new one.
	fp.put(apiRepo, levels.Label, levels.Entry{Value: "later"})
	code, page = o.post("/w/acme/projects", url.Values{"act": {"make"}, "name": {"Website"}, "repo": {"acme/app", "acme/web"}, "versions": {versions}})
	if code != http.StatusConflict || !strings.Contains(page, "Something changed since this preview. Here is the new one.") || len(fp.made) != 0 {
		t.Fatalf("stale make: %d, %d made\n%s", code, len(fp.made), page)
	}
	versions = versionsOfPage(t, page)
	code, page = o.post("/w/acme/projects", url.Values{"act": {"make"}, "name": {"Website"}, "repo": {"acme/app", "acme/web"}, "versions": {versions}})
	if code != http.StatusOK {
		t.Fatalf("make: %d\n%s", code, page)
	}
	wantIn(t, "made", page, "Made project Website with 2 repositories.")
	if len(fp.made) != 1 || fp.webIn != fp.made[0] {
		t.Fatalf("made %v, web in %q", fp.made, fp.webIn)
	}
	// Add repositories to Client X: tick none and it asks; tick one and it
	// shows the preview, then moves.
	code, page = o.post("/w/acme/projects", form("act", "add-preview", "project", apiProject2ID))
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, projectsNoneTicked) {
		t.Fatalf("none ticked: %d\n%s", code, page)
	}
	code, page = o.post("/w/acme/projects", url.Values{"act": {"add-preview"}, "project": {apiProject2ID}, "repo": {"acme/web"}})
	wantIn(t, "add preview", page, "Moving 1 repository into project Client X changes:", ">Move here<", "Cancel")
	if fp.webIn != fp.made[0] {
		t.Fatal("the preview moved a repository")
	}
	versions = versionsOfPage(t, page)
	code, page = o.post("/w/acme/projects", url.Values{"act": {"add"}, "project": {apiProject2ID}, "repo": {"acme/web"}, "versions": {versions}})
	wantIn(t, "added", page, "Moved 1 repository to project Client X.")
	if fp.webIn != apiProject2ID {
		t.Errorf("acme/web is in %q", fp.webIn)
	}
	// A name left empty keeps the form open with the ticks; no repository
	// still makes an empty project at once.
	code, page = o.post("/w/acme/projects", url.Values{"act": {"make"}, "name": {" "}, "repo": {"acme/app"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, projectsNotNamed) || !strings.Contains(page, `value="acme/app" checked`) {
		t.Errorf("no name: %d\n%s", code, page)
	}
	code, page = o.post("/w/acme/projects", form("act", "make", "name", "Empty"))
	wantIn(t, "empty", page, "Made project Empty. Move repositories into it next.")
}

// The Projects tab lists the projects of every code account linked to the
// organization, not only the one the page was opened by (#5821): with a
// project in each of two linked accounts, both show; with none, the empty
// text.
func TestProjectsTabListsEveryLinkedAccountsProjects(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	of := fabrikamOrgs("")
	of.link(workspaces.Account{Host: "gitlab.example", OwnerID: "77", Login: "beta"})
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return orgsProjects{fp, of} })
	fp.pmu.Lock()
	fp.projects[apiProject2ID] = store.Project{ID: apiProject2ID, Host: "gitlab.example", OwnerID: "77", Name: "Client X"}
	fp.pmu.Unlock()
	code, page := o.get("/w/acme/projects")
	if code != http.StatusOK {
		t.Fatalf("status %d:\n%s", code, page)
	}
	wantIn(t, "two accounts", page, "Mobile app", "Client X")
	wantNotIn(t, "two accounts", page, "No projects yet")

	fp.pmu.Lock()
	fp.projects = map[string]store.Project{}
	fp.in = ""
	fp.pmu.Unlock()
	_, page = o.get("/w/acme/projects")
	wantIn(t, "none", page, "No projects yet.")
}

// Deleted projects of several linked code accounts are listed once each
// and by name, as live ones are (#5861).
func TestProjectsTabDeletedAcrossAccountsDedupedAndSorted(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	of := fabrikamOrgs("")
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return sameDeleted{orgsProjects{fp, of}} })
	const idZ, idA = "0190a1b2-0000-7000-8000-0000000000e1", "0190a1b2-0000-7000-8000-0000000000e2"
	fp.pmu.Lock()
	fp.deleted[idZ] = store.DeletedProject{Project: store.Project{ID: idZ, Host: "github.com", OwnerID: "50", Name: "Zebra site"}, DeletedAt: time.Now()}
	fp.deleted[idA] = store.DeletedProject{Project: store.Project{ID: idA, Host: "github.com", OwnerID: "50", Name: "alpha site"}, DeletedAt: time.Now()}
	fp.pmu.Unlock()
	_, one := o.get("/w/acme/projects")
	want := strings.Count(one, "Zebra site")
	if want == 0 {
		t.Fatalf("with one account, Zebra site isn't listed:\n%s", one)
	}
	of.link(workspaces.Account{Host: "github.com", OwnerID: "51", Login: "acme"})
	code, page := o.get("/w/acme/projects")
	if code != http.StatusOK {
		t.Fatalf("status %d:\n%s", code, page)
	}
	if n := strings.Count(page, "Zebra site"); n != want {
		t.Fatalf("with two accounts, Zebra site shows %d times, want %d (once, as with one):\n%s", n, want, page)
	}
	if a, z := strings.Index(page, "alpha site"), strings.Index(page, "Zebra site"); a > z {
		t.Fatalf("want alpha site before Zebra site, got %d, %d", a, z)
	}
}

// The Projects tab lists projects problems first (#5821, orgs design
// "The organization's page"): by name while nothing is known, and a
// project whose repository has tests failing on main goes first, from the
// row home keeps for it (nothing read).
func TestProjectsTabListsProblemsFirst(t *testing.T) {
	t.Parallel()
	o, _ := projectsPageSite(t)
	order := func(page string) (int, int) {
		return strings.Index(page, "<h3>Client X "), strings.Index(page, "<h3>Mobile app ")
	}
	_, page := o.get("/w/acme/projects")
	if x, m := order(page); x < 0 || m < 0 || x > m {
		t.Fatalf("with nothing known, want Client X then Mobile app (by name), got %d, %d:\n%s", x, m, page)
	}
	o.app.orgLast.put("acme/app", orgRow{hasData: true, red: true}, nil, o.app.Now())
	_, page = o.get("/w/acme/projects")
	if x, m := order(page); x < 0 || m < 0 || m > x {
		t.Fatalf("with acme/app's tests failing, want Mobile app first, got %d, %d:\n%s", x, m, page)
	}
}

func TestProjectsProblemsFirstRanks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s := &Server{Now: func() time.Time { return at }}
	s.orgLast.put("acme/red", orgRow{hasData: true, red: true}, nil, at)
	s.orgLast.put("acme/one", orgRow{hasData: true, needs: 1}, nil, at)
	s.orgLast.put("acme/two", orgRow{hasData: true, needs: 2}, nil, at)
	s.orgLast.put("acme/hidden", orgRow{hasData: true, red: true}, nil, at)
	s.orgLast.put("acme/blank", orgRow{red: true}, nil, at)
	projects := []store.Project{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}, {ID: "c", Name: "C"}, {ID: "d", Name: "D"}, {ID: "e", Name: "E"}}
	reposOf := map[string][]store.Repository{
		"a": {{Name: "acme/hidden"}, {Name: "acme/blank"}}, // not seen, no numbers: no problem
		"b": {{Name: "acme/one"}},
		"c": {{Name: "acme/two"}},
		"d": {{Name: "acme/one"}, {Name: "acme/red"}},
	}
	visible := map[string]string{"acme/red": "acme/red", "acme/one": "acme/one", "acme/two": "acme/two", "acme/blank": "acme/blank"}
	s.projectsProblemsFirst(projects, reposOf, visible)
	var got []string
	for _, p := range projects {
		got = append(got, p.Name)
	}
	if strings.Join(got, " ") != "D C B A E" {
		t.Fatalf("order %v, want D C B A E", got)
	}
}
