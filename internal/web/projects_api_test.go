package web

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Making and renaming a project: names 1 to 60 characters, unique in the
// organization whatever the letter case; ?org= names the organization.
func TestProjectsAPIMakeAndRename(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"name": " Website "}`, signedIn)
	if code != http.StatusCreated || out["message"] != "Made project Website. Move repositories into it next." {
		t.Fatalf("make: %d %v", code, out)
	}
	p := out["project"].(map[string]any)
	if p["name"] != "Website" || p["org"].(map[string]any)["name"] != "acme" {
		t.Errorf("project: %v", p)
	}
	code, out, hd := levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"name": "website"}`, signedIn)
	problemOK(t, "duplicate", code, out, hd, http.StatusConflict, `This organization already has a project named "website". Pick another name.`)
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", jsonOf(t, map[string]string{"name": strings.Repeat("x", 61)}), signedIn)
	problemOK(t, "too long", code, out, hd, http.StatusUnprocessableEntity, store.ErrProjectName.Error())
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/projects?project="+apiProjectID, `{"name": "Inside"}`, signedIn)
	problemOK(t, "not an organization", code, out, hd, http.StatusBadRequest, projectMakeOrgText)
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"title": "x"}`, signedIn)
	problemOK(t, "bad body", code, out, hd, http.StatusBadRequest, projectNameBodyText)

	code, out, _ = levelsCall(t, h, http.MethodPatch, "/api/v1/projects/"+apiProjectID, `{"name": "Phone app"}`, signedIn)
	if code != http.StatusOK || out["message"] != "Renamed project Mobile app to Phone app." {
		t.Fatalf("rename: %d %v", code, out)
	}
	code, out, hd = levelsCall(t, h, http.MethodPatch, "/api/v1/projects/"+apiProjectID, `{"name": "CLIENT X"}`, signedIn)
	problemOK(t, "rename to a taken name", code, out, hd, http.StatusConflict, `This organization already has a project named "CLIENT X". Pick another name.`)
	code, out, hd = levelsCall(t, h, http.MethodPatch, "/api/v1/projects/0190a1b2-0000-7000-8000-0000000000ff", `{"name": "x"}`, signedIn)
	problemOK(t, "missing project", code, out, hd, http.StatusNotFound, store.ErrProjectNotFound.Error())
	if fp.projects[apiProjectID].Name != "Phone app" {
		t.Errorf("not renamed: %+v", fp.projects[apiProjectID])
	}
}

// Moving a repository: the preview's lines and versions, then the move
// with those versions, recorded with the preview's lines (without the
// screen's last line); taken out of a project the same way.
func TestProjectsAPIMoveWithPreview(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	// Mobile app has a usage budget of its own: its buckets are rebuilt.
	fp.put(apiProject, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}}})
	fp.put(apiProject, levels.Instructions, levels.Entry{Value: "Run the tests."})
	pv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})
	lines := previewLines(pv)
	if lines[0] != "Moving acme/app from project Mobile app to project Client X changes:" || lines[len(lines)-1] != "Nothing changes until you move it." {
		t.Fatalf("preview lines: %q", lines)
	}
	if _, moves, _, _ := fp.state(); len(moves) != 0 {
		t.Fatal("a preview moved something")
	}
	code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	if code != http.StatusOK || out["message"] != "Moved acme/app to project Client X." {
		t.Fatalf("move: %d %v", code, out)
	}
	in, moves, _, _ := fp.state()
	if in != apiProject2ID || len(moves) != 1 {
		t.Fatalf("after the move: in %q, moves %+v", in, moves)
	}
	m := moves[0]
	if m.From != apiProjectID || m.To != apiProject2ID || m.Repo.RepoID != "9" || m.Who.Login != "octo" ||
		m.Summary != strings.Join(lines[:len(lines)-1], " ") {
		t.Errorf("move recorded: %+v", m)
	}
	// The store compares the versions the preview read, under its locks.
	if got := versionsFor(m.Versions, levels.Project, apiProjectID); got[levels.Instructions] == 0 {
		t.Errorf("move's versions: %+v, want Mobile app's instructions", m.Versions)
	}
	if m.Buckets == nil || !slices.Equal(m.Buckets.Projects, []string{apiProjectID}) || m.Buckets.Counts == nil {
		t.Errorf("buckets: %+v, want Mobile app's rebuilt", m.Buckets)
	}

	// Taken out of Client X: "Not in a project".
	pv = previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": ""})
	if l := previewLines(pv); l[0] != `Moving acme/app from project Client X to "Not in a project" changes:` {
		t.Fatalf("remove preview: %q", l)
	}
	code, out, _ = levelsCall(t, h, http.MethodDelete, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	if code != http.StatusOK || !strings.Contains(out["message"].(string), `"Not in a project"`) {
		t.Fatalf("remove: %d %v", code, out)
	}
	if in, moves, _, _ := fp.state(); in != "" || moves[1].From != apiProject2ID || moves[1].To != "" || moves[1].Buckets != nil {
		t.Errorf("after removing: in %q, %+v", in, moves[1])
	}
	// Again: it isn't there any more.
	code, out, hd := levelsCall(t, h, http.MethodDelete, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", `{"versions": []}`, signedIn)
	problemOK(t, "not in it", code, out, hd, http.StatusConflict, "acme/app isn't in project Client X, so there's nothing to take out. Reload the Projects tab.")
}

// A move or a delete whose preview's versions changed is refused with the
// new preview, and nothing changes.
func TestProjectsAPIStalePreviewRefused(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	pv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})
	// Client X sets a value meanwhile.
	fp.put(levels.Ref{Kind: levels.Project, ID: apiProject2ID, Name: "Client X"}, levels.Instructions, levels.Entry{Value: "Be brief."})
	code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	problemOK(t, "stale move", code, out, hd, http.StatusConflict, levelPreviewMovedText)
	if p, ok := out["preview"].(map[string]any); !ok || len(p["versions"].([]any)) == len(pv["versions"].([]any)) {
		t.Errorf("no new preview in %v", out)
	}
	// Without versions at all.
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", `{}`, signedIn)
	problemOK(t, "no versions", code, out, hd, http.StatusBadRequest, projectVersionsText)

	// The delete's preview, then the repository leaves the project.
	dv := previewOf(t, h, signedIn, map[string]any{"delete": apiProjectID})
	if l := previewLines(dv); l[0] != `Deleting project Mobile app moves its 1 repository to "Not in a project".` || l[1] != "acme/app changes:" {
		t.Fatalf("delete preview: %q", l)
	}
	fp.pmu.Lock()
	fp.in = ""
	fp.pmu.Unlock()
	code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/projects/"+apiProjectID, jsonOf(t, map[string]any{"versions": dv["versions"]}), signedIn)
	problemOK(t, "stale delete", code, out, hd, http.StatusConflict, levelPreviewMovedText)
	if _, moves, deletes, _ := fp.state(); len(moves) != 0 || len(deletes) != 0 {
		t.Errorf("a refused change was made: %+v %v", moves, deletes)
	}
}

// Deleting a project after its preview: its repositories go to "Not in a
// project", the audit gets the preview's lines.
func TestProjectsAPIDelete(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	dv := previewOf(t, h, signedIn, map[string]any{"delete": apiProjectID})
	lines := previewLines(dv)
	if lines[len(lines)-1] != "Nothing changes until you delete it." {
		t.Fatalf("delete preview: %q", lines)
	}
	code, out, _ := levelsCall(t, h, http.MethodDelete, "/api/v1/projects/"+apiProjectID, jsonOf(t, map[string]any{"versions": dv["versions"]}), signedIn)
	if code != http.StatusOK || out["message"] != "Deleted project Mobile app. It is kept 30 days, so the delete can be undone." {
		t.Fatalf("delete: %d %v", code, out)
	}
	if len(fp.deleteVersions) != 1 || versionsFor(fp.deleteVersions[0], levels.Org, "github.com:50") == nil {
		t.Errorf("delete's versions: %+v, want the organization's", fp.deleteVersions)
	}
	in, _, deletes, notes := fp.state()
	if in != "" || !slices.Equal(deletes, []string{apiProjectID}) || notes[0] != strings.Join(lines[:len(lines)-1], " ") {
		t.Errorf("after the delete: in %q, deletes %v, notes %q", in, deletes, notes)
	}
	// An empty project's preview says it has none.
	ev := previewOf(t, h, signedIn, map[string]any{"delete": apiProject2ID})
	if l := previewLines(ev); l[0] != "Deleting project Client X moves no repositories: it has none." {
		t.Errorf("empty project's preview: %q", l)
	}
}

// Only the organization's admins, from a web sign-in: members and tokens
// are refused, and nothing changes.
func TestProjectsAPIOnlyAdmins(t *testing.T) {
	t.Parallel()
	h, fp, answer, signedIn := projectsSite(t)
	pv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})
	versions := jsonOf(t, map[string]any{"versions": pv["versions"]})
	// A third project, deleted: undoing its delete is for admins too.
	const deletedID = "0190a1b2-0000-7000-8000-0000000000ee"
	fp.pmu.Lock()
	fp.deleted[deletedID] = store.DeletedProject{Project: store.Project{ID: deletedID, Host: "github.com", OwnerID: "50", Name: "Old site"}, DeletedAt: time.Now()}
	fp.pmu.Unlock()
	uv := undoPreviewOf(t, h, signedIn, deletedID)
	undoVersions := jsonOf(t, map[string]any{"versions": uv["versions"]})
	answer("octo", acmeMember, http.StatusOK)
	const onlyAdmins = "Only the admins of acme on GitHub can change them."
	calls := []struct{ method, target, body string }{
		{http.MethodPost, "/api/v1/projects?org=acme", `{"name": "Website"}`},
		{http.MethodPatch, "/api/v1/projects/" + apiProjectID, `{"name": "Phone app"}`},
		{http.MethodPost, "/api/v1/projects/preview", jsonOf(t, map[string]any{"repo": "acme/app", "to": apiProject2ID})},
		{http.MethodPost, "/api/v1/projects/preview", jsonOf(t, map[string]any{"delete": apiProjectID})},
		{http.MethodPut, "/api/v1/projects/" + apiProject2ID + "/repos?repo=acme/app", versions},
		{http.MethodDelete, "/api/v1/projects/" + apiProjectID + "/repos?repo=acme/app", versions},
		{http.MethodDelete, "/api/v1/projects/" + apiProjectID, versions},
		{http.MethodPost, "/api/v1/projects/" + deletedID + "/undo/preview", ""},
		{http.MethodPost, "/api/v1/projects/" + deletedID + "/undo", undoVersions},
	}
	for _, c := range calls {
		code, out, hd := levelsCall(t, h, c.method, c.target, c.body, signedIn)
		problemOK(t, "member "+c.method+" "+c.target, code, out, hd, http.StatusForbidden, onlyAdmins)
		code, out, hd = levelsCall(t, h, c.method, c.target, c.body, signedIn, bearer("shared-token"))
		problemOK(t, "token "+c.method+" "+c.target, code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
		code, out, hd = levelsCall(t, h, c.method, c.target, c.body)
		problemOK(t, "signed out "+c.method+" "+c.target, code, out, hd, http.StatusUnauthorized, levelSignInText)
	}
	in, moves, deletes, _ := fp.state()
	if len(fp.undos) != 0 || len(fp.deleted) != 1 {
		t.Errorf("a refused undo brought something back: %+v", fp.undos)
	}
	if in != apiProjectID || len(moves) != 0 || len(deletes) != 0 || len(fp.projects) != 2 || fp.projects[apiProjectID].Name != "Mobile app" {
		t.Errorf("a refused call changed something: in %q, %+v, %v, %+v", in, moves, deletes, fp.projects)
	}
}

// "Undo the delete" within 30 days: its preview ("Looser:" lines first in
// each repository's lines), then the undo with its versions, recorded with
// the preview's lines; the project and its repository come back.
func TestProjectsAPIUndoDelete(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	// Mobile app lets a reviewer agent approve what acme gives a person:
	// bringing it back loosens merging. It has a usage budget of its own.
	fp.put(apiOrg, levels.Merge, levels.Entry{Value: mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}})
	fp.put(apiProject, levels.Merge, levels.Entry{Value: mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}})
	fp.put(apiProject, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}}})
	deleteForUndo(t, h, signedIn)
	pv := undoPreviewOf(t, h, signedIn, apiProjectID)
	lines := previewLines(pv)
	if len(lines) < 4 || lines[0] != "Undoing the delete brings back project Mobile app and its 1 repository." ||
		lines[1] != "acme/app changes:" || !strings.HasPrefix(lines[2], "Looser: ") || lines[len(lines)-1] != "Nothing changes until you undo the delete." {
		t.Fatalf("undo preview lines: %q", lines)
	}
	if pv["looser"] != true {
		t.Errorf("looser: %v", pv["looser"])
	}
	if len(fp.undos) != 0 || fp.in != "" {
		t.Fatal("a preview brought something back")
	}
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+"/undo", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	if code != http.StatusOK || out["message"] != "Brought back project Mobile app." || out["project"].(map[string]any)["id"] != apiProjectID {
		t.Fatalf("undo: %d %v", code, out)
	}
	in, _, _, _ := fp.state()
	if in != apiProjectID || len(fp.undos) != 1 {
		t.Fatalf("after the undo: in %q, undos %+v", in, fp.undos)
	}
	u := fp.undos[0]
	if u.Who.Login != "octo" || !u.DeletedAt.Equal(fakeDeletedAt) || !slices.Equal(u.Repos, []string{"github.com:9"}) ||
		u.Note != strings.Join(lines[:len(lines)-1], " ") {
		t.Errorf("undo recorded: %+v", u)
	}
	if versionsFor(u.Versions, levels.Org, "github.com:50")[levels.Merge] == 0 || versionsFor(u.Versions, levels.Repo, "github.com:9") == nil {
		t.Errorf("undo's versions: %+v, want acme's and acme/app's", u.Versions)
	}
	if u.Buckets == nil || u.Buckets.Counts == nil || u.Buckets.Now.IsZero() {
		t.Errorf("buckets: %+v, want Mobile app's rebuilt", u.Buckets)
	}
	// Brought back, it isn't a deleted project any more.
	code, out, hd := levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+"/undo/preview", "", signedIn)
	problemOK(t, "undo twice", code, out, hd, http.StatusNotFound, store.ErrDeletedProjectNotFound.Error())
}

// A repository put in another project after the delete stays there: the
// preview says so, and only the project comes back.
func TestProjectsAPIUndoLeavesMovedRepo(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	deleteForUndo(t, h, signedIn)
	mv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", jsonOf(t, map[string]any{"versions": mv["versions"]}), signedIn); code != http.StatusOK {
		t.Fatalf("move: %d %v", code, out)
	}
	pv := undoPreviewOf(t, h, signedIn, apiProjectID)
	want := []string{
		"Undoing the delete brings back project Mobile app. Its repositories are in other projects now, so they stay there.",
		"acme/app stays in project Client X, where it is now.",
		"Nothing changes until you undo the delete.",
	}
	if l := previewLines(pv); !slices.Equal(l, want) || pv["looser"] != false {
		t.Fatalf("undo preview: %q, looser %v", l, pv["looser"])
	}
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+"/undo", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	if code != http.StatusOK {
		t.Fatalf("undo: %d %v", code, out)
	}
	if in, _, _, _ := fp.state(); in != apiProject2ID || len(fp.undos) != 1 || len(fp.undos[0].Repos) != 0 || fp.undos[0].Buckets != nil {
		t.Fatalf("after the undo: in %q, %+v", in, fp.undos)
	}
}

// Refused, bringing nothing back: a stale preview (with the new one), the
// name taken again, past 30 days, no versions.
func TestProjectsAPIUndoRefused(t *testing.T) {
	t.Parallel()
	h, fp, _, signedIn := projectsSite(t)
	deleteForUndo(t, h, signedIn)
	pv := undoPreviewOf(t, h, signedIn, apiProjectID)
	undo := func() (int, map[string]any, http.Header) {
		return levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+"/undo", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
	}
	// acme sets a value meanwhile: the preview is stale.
	fp.put(apiOrg, levels.Instructions, levels.Entry{Value: "Be brief."})
	code, out, hd := undo()
	problemOK(t, "stale undo", code, out, hd, http.StatusConflict, levelPreviewMovedText)
	if p, ok := out["preview"].(map[string]any); !ok || len(p["versions"].([]any)) == len(pv["versions"].([]any)) {
		t.Errorf("no new preview in %v", out)
	}
	// The store finds it changed (deleted again since): the new preview.
	pv = undoPreviewOf(t, h, signedIn, apiProjectID)
	fp.pmu.Lock()
	d := fp.deleted[apiProjectID]
	d.DeletedAt = d.DeletedAt.Add(time.Second)
	fp.deleted[apiProjectID] = d
	fp.pmu.Unlock()
	code, out, hd = undo()
	problemOK(t, "deleted again", code, out, hd, http.StatusConflict, levelPreviewMovedText)
	if _, ok := out["preview"].(map[string]any); !ok {
		t.Errorf("no new preview in %v", out)
	}
	// Without versions.
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+"/undo", `{}`, signedIn)
	problemOK(t, "no versions", code, out, hd, http.StatusBadRequest, projectVersionsText)
	// The name is taken again.
	pv = undoPreviewOf(t, h, signedIn, apiProjectID)
	if code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"name": "mobile app"}`, signedIn); code != http.StatusCreated {
		t.Fatalf("make: %d %v", code, out)
	}
	code, out, hd = undo()
	problemOK(t, "name taken", code, out, hd, http.StatusConflict,
		`This organization has another project named "mobile app" now, so project Mobile app can't come back. Rename that project first, then undo the delete.`)
	// Past 30 days.
	fp.pmu.Lock()
	d = fp.deleted[apiProjectID]
	d.DeletedAt = fakeProjectsNow.Add(-store.DeletedProjectKeep - time.Hour)
	fp.deleted[apiProjectID] = d
	fp.pmu.Unlock()
	for _, target := range []string{"/undo/preview", "/undo"} {
		code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+apiProjectID+target, jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn)
		problemOK(t, "past 30 days "+target, code, out, hd, http.StatusNotFound, store.ErrDeletedProjectNotFound.Error())
	}
	if len(fp.undos) != 0 || fp.in != "" {
		t.Errorf("a refused undo brought something back: %+v", fp.undos)
	}
}

// A project made with its repositories: one preview of them all (the
// "Looser:" lines among them, the note that a new project sets nothing),
// then one step; a version that changed since the preview is refused with
// the new preview, and nothing is made.
func TestProjectsAPIMakeWithRepos(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	withWebRepo(o)
	// Mobile app asks for a person and the organization for a reviewer
	// agent: leaving Mobile app is looser for acme/app.
	fp.put(apiOrg, levels.Merge, levels.Entry{Value: mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}})
	fp.put(apiProject, levels.Merge, levels.Entry{Value: mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}})
	body := map[string]any{"name": "Website", "repos": []string{"acme/app", "acme/web"}}
	code, pv, _ := o.api(http.MethodPost, "/api/v1/projects/preview", body)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, pv)
	}
	lines := previewLines(pv)
	got := strings.Join(lines, "\n")
	for _, want := range []string{"Making project Website with 2 repositories changes:", "A new project sets nothing, so its repositories keep the organization's values",
		"acme/app (now in project Mobile app) changes:", `acme/web (now in "Not in a project") changes:`, "Looser:"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the preview:\n%s", want, got)
		}
	}
	if pv["looser"] != true || lines[len(lines)-1] != "Nothing changes until you make it." {
		t.Errorf("looser %v, last line %q", pv["looser"], lines[len(lines)-1])
	}
	if len(fp.projects) != 2 || len(fp.made) != 0 {
		t.Fatal("a preview made a project")
	}
	// Without the preview's versions nothing is made.
	code, out, hd := o.api(http.MethodPost, "/api/v1/projects?org=acme", body)
	problemOK(t, "no versions", code, out, hd, http.StatusBadRequest, projectVersionsText)
	// A version changed after the preview: the new preview, nothing made.
	body["versions"] = pv["versions"]
	fp.put(apiRepo, levels.Label, levels.Entry{Value: "later"})
	code, out, _ = o.api(http.MethodPost, "/api/v1/projects?org=acme", body)
	if code != http.StatusConflict || out["detail"] != levelPreviewMovedText || out["preview"] == nil {
		t.Fatalf("stale: %d %v", code, out)
	}
	if len(fp.projects) != 2 || len(fp.made) != 0 {
		t.Fatal("a stale make made a project")
	}
	// A name taken is told at the preview, before anyone confirms.
	code, out, hd = o.api(http.MethodPost, "/api/v1/projects/preview", map[string]any{"name": "mobile APP", "repos": []string{"acme/web"}})
	if code != http.StatusConflict {
		t.Errorf("name taken at the preview: %d %v", code, out)
	}
	// With the new versions it goes through, in one step.
	body["versions"] = previewOf(t, o.h, o.signedIn, map[string]any{"name": "Website", "repos": []string{"acme/app", "acme/web"}})["versions"]
	code, out, _ = o.api(http.MethodPost, "/api/v1/projects?org=acme", body)
	if code != http.StatusCreated || out["message"] != "Made project Website with 2 repositories." {
		t.Fatalf("make: %d %v", code, out)
	}
	in, _, _, _ := fp.state()
	if len(fp.made) != 1 || in != fp.made[0] || fp.webIn != fp.made[0] || len(fp.many) != 1 || len(fp.many[0].Repos) != 2 || fp.many[0].To != fp.made[0] {
		t.Errorf("after the make: in %q, web %q, made %v, %+v", in, fp.webIn, fp.made, fp.many)
	}
	m := fp.many[0]
	if m.Who.Login != "octo" || m.Summary != strings.Join(lines[:len(lines)-1], " ") && !strings.HasPrefix(m.Summary, "Making project Website with 2 repositories changes:") {
		t.Errorf("recorded: %+v", m)
	}
	if len(m.Versions) == 0 {
		t.Error("the store was sent no versions to compare")
	}
}

// Several repositories into an existing project ("Add repositories"): one
// preview, one step; a repository already there is refused; only admins.
func TestProjectsAPIMoveSeveralIntoAProject(t *testing.T) {
	t.Parallel()
	o, fp := projectsPageSite(t)
	withWebRepo(o)
	body := map[string]any{"repos": []string{"acme/app", "acme/web"}, "to": apiProject2ID}
	pv := previewOf(t, o.h, o.signedIn, body)
	if l := previewLines(pv); l[0] != "Moving 2 repositories into project Client X changes:" || l[len(l)-1] != "Nothing changes until you move them." {
		t.Fatalf("preview: %q", l)
	}
	target := "/api/v1/projects/" + apiProject2ID + "/repos"
	code, out, hd := o.api(http.MethodPut, target, map[string]any{"repos": body["repos"]})
	problemOK(t, "no versions", code, out, hd, http.StatusBadRequest, projectVersionsText)
	code, out, _ = o.api(http.MethodPut, target+"?repo=acme/app", map[string]any{"repos": body["repos"], "versions": pv["versions"]})
	if code != http.StatusBadRequest {
		t.Errorf("repo and repos both: %d %v", code, out)
	}
	// The members: only admins.
	o.role(acmeMember, http.StatusOK)
	for _, c := range []struct{ method, target string }{{http.MethodPost, "/api/v1/projects/preview"}, {http.MethodPut, target}} {
		b := map[string]any{"repos": body["repos"], "to": apiProject2ID, "versions": pv["versions"]}
		if c.method == http.MethodPut {
			delete(b, "to")
		}
		code, out, hd = o.api(c.method, c.target, b)
		problemOK(t, "member "+c.target, code, out, hd, http.StatusForbidden, "Only the admins of acme on GitHub can change them.")
	}
	code, out, hd = o.api(http.MethodPost, "/api/v1/projects?org=acme", map[string]any{"name": "Sneaky", "repos": []string{"acme/web"}, "versions": pv["versions"]})
	problemOK(t, "member make", code, out, hd, http.StatusForbidden, "Only the admins of acme on GitHub can change them.")
	if len(fp.many) != 0 || len(fp.projects) != 2 {
		t.Fatalf("a member changed projects: %+v", fp.many)
	}
	o.role(acmeAdmin, http.StatusOK)
	code, out, _ = o.api(http.MethodPut, target, map[string]any{"repos": body["repos"], "versions": pv["versions"]})
	if code != http.StatusOK || out["message"] != "Moved 2 repositories to project Client X." {
		t.Fatalf("move: %d %v", code, out)
	}
	if in, _, _, _ := fp.state(); in != apiProject2ID || fp.webIn != apiProject2ID || len(fp.many) != 1 {
		t.Errorf("after: in %q, web %q, %d moves", in, fp.webIn, len(fp.many))
	}
	// Again: they are there already, and an empty list is refused.
	code, out, hd = o.api(http.MethodPost, "/api/v1/projects/preview", body)
	problemOK(t, "already there", code, out, hd, http.StatusConflict, "acme/app is already in project Client X, so it doesn't move. Leave it out.")
	code, _, _ = o.api(http.MethodPost, "/api/v1/projects/preview", map[string]any{"repos": []string{}, "to": apiProject2ID})
	if code != http.StatusBadRequest {
		t.Errorf("no repositories: %d", code)
	}
}
