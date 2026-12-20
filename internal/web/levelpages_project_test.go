package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// projectPageLevels is pageLevels with the project's repositories (the
// rest of projectsStore isn't used by the project's page).
type projectPageLevels struct {
	*pageLevels
	projectsStore
	pmu   sync.Mutex
	repos []store.Repository
}

func (p *projectPageLevels) ProjectRepos(_ context.Context, id string) ([]store.Repository, error) {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	if !strings.EqualFold(id, apiProjectID) {
		return nil, store.ErrProjectNotFound
	}
	return append([]store.Repository(nil), p.repos...), nil
}

func (p *projectPageLevels) Projects(_ context.Context, host, ownerID string) ([]store.Project, error) {
	return []store.Project{{ID: apiProjectID, Host: host, OwnerID: ownerID, Name: "Mobile app"}}, nil
}

func (p *projectPageLevels) DeletedProjects(context.Context, string, string) ([]store.DeletedProject, error) {
	return nil, nil
}

func (p *projectPageLevels) setRepos(names ...string) {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	p.repos = nil
	for _, n := range names {
		p.repos = append(p.repos, store.Repository{Host: "github.com", OwnerID: "50", Name: n})
	}
}

// newProjectPageSite is newLevelPageSite with project Mobile app holding
// acme/app.
func newProjectPageSite(t *testing.T) (*levelPageSite, *projectPageLevels) {
	t.Helper()
	o := newLevelPageSite(t)
	pl := &projectPageLevels{pageLevels: o.fl}
	pl.setRepos("acme/app")
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return pl })
	return o, pl
}

const projectPage = "/w/acme/p/" + apiProjectID

// rowOf is the row id on page, up to its end.
func rowOf(t *testing.T, page, id string) string {
	t.Helper()
	i := strings.Index(page, `id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no row %s:\n%s", id, page)
	}
	// The row ends where the next row with an id starts: an open row holds
	// rows of its own (steppers), which have none.
	rest := page[i+1:]
	j := strings.Index(rest, `<li class="ui-row" id="`)
	if j < 0 {
		j = strings.Index(rest, "</ul></section>")
	}
	if j < 0 {
		j = len(rest)
	}
	return page[i : i+1+j]
}

// The project's page, inherited: the path above it, its tabs, the intro,
// and each value from the organization (a link to it) or the server. Its
// first address redirects to Rules.
func TestProjectPageInherited(t *testing.T) {
	t.Parallel()
	for _, ro := range []bool{false, true} {
		o, _ := newProjectPageSite(t)
		if ro {
			o.role(acmeMember, http.StatusOK)
		}
		o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut})
		code, page := o.get(projectPage)
		if code != http.StatusOK {
			t.Fatalf("readOnly %v: GET: %d\n%s", ro, code, page)
		}
		wantIn(t, "inherited", page, `<a href="/w/acme/rules">Organization acme</a> ›`, `<span aria-current="page">Project Mobile app</span>`,
			"Project: Mobile app", `aria-label="Project"`, `href="`+projectPage+`/rules" aria-current="page"`, `href="`+projectPage+`/team"`,
			"These settings apply to the 1 repository in Mobile app, unless it sets its own. Where nothing is set here, the organization's value applies.",
			"Rules for every repository here", "Nothing merges while tests fail")
		wantNotIn(t, "inherited", page, `href="`+projectPage+`/projects"`, "Set here")
		mode := rowOf(t, page, "row-mode")
		wantIn(t, "from organization", mode, `<a class="ui-pill" href="/w/acme/rules#row-mode">From organization acme</a>`)
		wantIn(t, "from server", rowOf(t, page, "row-reviewers"), "From this server")
		if ro {
			wantIn(t, "read-only", page, "Only the admins of acme on GitHub can change them.")
			wantNotIn(t, "read-only", page, "?change=")
		} else {
			wantIn(t, "admin", mode, `href="?change=mode#row-mode"`)
		}
		if code, page := o.get(projectPage + "/team"); code != http.StatusOK || !strings.Contains(page, "How much agents may do, for every repository here") {
			t.Errorf("how much: %d\n%s", code, page)
		}
	}
	o, _ := newProjectPageSite(t)
	if code, _ := o.get("/o/acme/p/" + apiProjectID + "/settings"); code != http.StatusMovedPermanently {
		t.Errorf("GET the old settings address: %d, want a redirect to Rules", code)
	}
	// The organization's Projects tab opens it.
	_, page := o.get("/w/acme/projects")
	wantIn(t, "projects tab", page, `<a href="`+projectPage+`/rules">Open<span class="sr-only"> project Mobile app</span></a>`)
}

// Overridden: a value set on the project says "Set here"; Change offers
// "Use the organization value" and the lock question for the project's
// repositories, and a change saves at the project, not the organization.
func TestProjectPageOverridden(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	code, page := o.post(projectPage+"/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"))
	if code != http.StatusOK {
		t.Fatalf("set: %d\n%s", code, page)
	}
	saves := o.fl.savesMade()
	if len(saves) != 1 || saves[0].level != apiProject || saves[0].changes[0].Value != settings.ModeWatch {
		t.Fatalf("saves: %+v", saves)
	}
	wantIn(t, "saved", page, "Saved: Agents take tasks: Agents take tasks and merge → Watch only", ">Undo<", `action="`+projectPage+`/rules"`)
	wantIn(t, "set here", rowOf(t, page, "row-mode"), "Set here")
	_, page = o.get(projectPage + "/rules?change=mode")
	wantIn(t, "change", page, "Use the organization value", "Can repositories in Mobile app change this?", "Save the lock",
		`href="`+projectPage+`/rules#row-mode">Close`)
	wantNotIn(t, "change", page, "Use this server's value", "can repositories in acme")
	// "Use the organization value" takes it back.
	code, page = o.post(projectPage+"/rules", form("setting", "mode", "act", "use_server", "v", "1"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 1 {
		// Back to the server's Full is looser: asked first.
		t.Fatalf("use parent: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "looser", page, "Looser:", `href="`+projectPage+`/rules">Keep Watch only`)

	// Read-only: the value set here shows as text, and a post is refused.
	o, _ = newProjectPageSite(t)
	o.role(acmeMember, http.StatusOK)
	o.fl.put(apiProject, levels.Mode, levels.Entry{Value: settings.ModeWatch})
	_, page = o.get(projectPage + "/rules?change=mode")
	wantIn(t, "read-only", rowOf(t, page, "row-mode"), "Set here")
	wantNotIn(t, "read-only", page, "?change=", "Use the organization value", "Save the lock")
	if code, _ := o.post(projectPage+"/rules", form("setting", "mode", "act", "use_server", "v", "1")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("member's post: %d", code)
	}
}

// save_conflict: a post sent with a version that moved saves nothing and
// says when it changed; others are refused before that.
func TestProjectPageSaveConflict(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	if code, page := o.post(projectPage+"/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusOK {
		t.Fatalf("first save: %d\n%s", code, page)
	}
	code, page := o.post(projectPage+"/rules", form("setting", "mode", "act", "set", "value", settings.ModeHandOut, "v", "0"))
	if code != http.StatusConflict || len(o.fl.savesMade()) != 1 {
		t.Fatalf("stale: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "conflict", page, "Someone else changed this at 14:02. Reload to see their change, then make yours again.")
	o.role(acmeMember, http.StatusOK)
	if code, page := o.post(projectPage+"/rules", form("setting", "mode", "act", "set", "value", settings.ModeHandOut, "v", "0")); code != http.StatusForbidden ||
		strings.Contains(page, "Someone else changed this") || len(o.fl.savesMade()) != 1 {
		t.Errorf("member's stale post: %d\n%s", code, page)
	}
}

// A value locked at the organization shows as text with its marker, who
// can unlock it and a link to the organization; the project can't change
// or lock it, whatever a post says. A floor from the organization says so.
func TestProjectPageLockedAtOrg(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut, Lock: levels.Locked})
	o.fl.put(apiOrg, levels.StopAfterBreak, levels.Entry{Value: "until_person", Lock: levels.Stricter})
	o.fl.put(apiProject, levels.StopAfterBreak, levels.Entry{Value: "until_person"})
	_, page := o.get(projectPage + "/rules?change=mode")
	mode := rowOf(t, page, "row-mode")
	wantIn(t, "locked", mode, `<a class="ui-pill" href="/w/acme/rules#row-mode">🔒 Locked by organization acme</a>`, "An admin of acme can unlock it.",
		"Below this level: Locked (by organization acme)", "On")
	wantNotIn(t, "locked", mode, "?change=", "Save the lock")
	wantIn(t, "floor", rowOf(t, page, "row-merge-stop_after_break"), "Set here",
		"Projects and repositories in acme may only make it stricter (from organization acme).")
	for _, f := range []url.Values{
		form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"),
		form("setting", "mode", "act", "lock", "lock", "locked", "v", "0"),
	} {
		if code, page := o.post(projectPage+"/rules", f); code != http.StatusConflict || len(o.fl.savesMade()) != 0 {
			t.Errorf("%s under the organization's lock: %d, %d saves\n%s", f.Get("act"), code, len(o.fl.savesMade()), page)
		}
	}
}

// The project's page shows only to people who can see a repository in
// it: one whose repositories they can't see (admins of the organization
// too), an unknown project, another organization's address, or a post to
// any of them, is 404. An empty project shows to the organization's admins
// only.
func TestProjectPageNotFound(t *testing.T) {
	t.Parallel()
	for _, ro := range []bool{false, true} {
		o, pl := newProjectPageSite(t)
		pl.setRepos("acme/secret")
		if ro {
			o.role(acmeMember, http.StatusOK)
		}
		if code, page := o.get(projectPage); code != http.StatusNotFound {
			t.Errorf("readOnly %v: project with no repository they see: %d\n%s", ro, code, page)
		}
		if code, _ := o.post(projectPage+"/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusNotFound || len(o.fl.savesMade()) != 0 {
			t.Errorf("readOnly %v: post: %d", ro, code)
		}
	}
	o, pl := newProjectPageSite(t)
	for _, target := range []string{"/w/acme/p/0190a1b2-0000-7000-8000-00000000000b", "/w/other/p/" + apiProjectID, "/w/acme/p/..%2f", "/w/acme/p/a%20b/settings"} {
		if code, _ := o.get(target); code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", target, code)
		}
	}
	// With settings at levels off, no project exists.
	o.app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return pl })
	if code, _ := o.get(projectPage); code != http.StatusNotFound {
		t.Errorf("levels off: %d, want 404", code)
	}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return pl })
	pl.setRepos()
	code, page := o.get(projectPage)
	if code != http.StatusOK {
		t.Fatalf("empty project, admin: %d\n%s", code, page)
	}
	wantIn(t, "empty", page, "No repository is in Mobile app yet.")
	wantNotIn(t, "empty", page, "Try it")
	o, pl = newProjectPageSite(t)
	pl.setRepos()
	o.role(acmeMember, http.StatusOK)
	if code, _ := o.get(projectPage); code != http.StatusNotFound {
		t.Errorf("empty project, member: %d, want 404", code)
	}
}

// The organization crumb of a project's page is a link only where the
// organization's page opens for the person: someone with a role on the
// project alone sees its name as text (#4726).
func TestProjectOrgCrumbLink(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ps.makeBlind("cat")
	path := "/w/acme/p/" + apiProjectID + "/rules"
	link := `href="/w/acme/rules"`
	give := func(q string) {
		t.Helper()
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+q, `{"login":"cat","role":"viewer"}`); code != http.StatusOK {
			t.Fatalf("give cat a role at %s: %d %v", q, code, out)
		}
	}

	give("project=" + apiProjectID)
	code, body := ps.page("cat", http.MethodGet, path, nil)
	if code != http.StatusOK {
		t.Fatalf("cat, role on the project only, opens it: %d\n%s", code, body)
	}
	mustNot(t, "project-only crumb", body, link)
	// The project has repositories they can't see: not an empty project.
	wantIn(t, "hidden repositories", html.UnescapeString(body), "This project's repositories aren't shown to you. Ask an admin of organization acme for access.")
	wantNotIn(t, "hidden repositories", body, "No repository is in", "Move repositories")
	if !strings.Contains(body, "Organization acme") {
		t.Errorf("the organization crumb is missing:\n%s", body)
	}
	if code, _ := ps.page("cat", http.MethodGet, "/w/acme/rules", nil); code != http.StatusNotFound {
		t.Errorf("cat opens the organization's page: %d", code)
	}

	give(peopleOrg)
	if code, body := ps.page("cat", http.MethodGet, path, nil); code != http.StatusOK || !strings.Contains(body, link) {
		t.Errorf("cat, role on the organization: %d, link %v", code, strings.Contains(body, link))
	}
	if code, body := ps.page("owner", http.MethodGet, path, nil); code != http.StatusOK || !strings.Contains(body, link) {
		t.Errorf("owner: %d, link %v", code, strings.Contains(body, link))
	}
}
