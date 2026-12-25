package web

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// A project's page is the workspace's Home narrowed to it (#656): the
// path above it, its answer, its own repositories that the person can see
// and the line on where rules come from; no tabs, no settings, no Try it,
// whatever is set or locked above.
func TestProjectPageIsHome(t *testing.T) {
	t.Parallel()
	for _, ro := range []bool{false, true} {
		o, pl := newProjectPageSite(t)
		pl.setRepos("acme/app", "acme/secret")
		o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/web"}, nil }
		if ro {
			o.role(acmeMember, http.StatusOK)
		}
		o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut, Lock: levels.Locked})
		o.fl.put(apiProject, levels.StopAfterBreak, levels.Entry{Value: "until_person"})
		code, page := o.get(projectPage)
		if code != http.StatusOK {
			t.Fatalf("readOnly %v: GET: %d\n%s", ro, code, page)
		}
		wantIn(t, "home", page, `<a href="/w/acme">Workspace acme</a> ›`, `<span aria-current="page">Project Mobile app</span>`,
			"Project: Mobile app", "1 repository. Nothing needs you.", projectNoSettingsText, `href="/r/acme/app"`)
		wantNotIn(t, "home", page, `class="tabs"`, `href="`+projectPage+`/rules"`, `href="`+projectPage+`/team"`, `href="`+projectPage+`/people"`,
			"Rules for every repository here", "How much agents may do", "Try it", "?change=", "row-mode", "Locked by",
			"Make a project", "Invite people", "acme/secret")
		_, cards, _ := strings.Cut(page, `id="ws-home"`)
		wantIn(t, "cards", cards, `href="/r/acme/app"`)
		wantNotIn(t, "cards", cards, `href="/r/acme/web"`)
		if ro {
			wantNotIn(t, "read-only", page, "Add repositories", "Rename or delete", `action="/w/acme/projects"`)
		} else {
			wantIn(t, "admin", page, ">Add repositories<", `name="act" value="add-preview"`, `name="repo" value="acme/web"`, ">Add<",
				"Rename or delete", `name="act" value="rename"`, `name="act" value="delete-preview"`)
			wantNotIn(t, "admin", page, `name="repo" value="acme/app"`)
		}
	}
	// The workspace's Projects tab opens it.
	o, _ := newProjectPageSite(t)
	_, page := o.get("/w/acme/projects")
	wantIn(t, "projects tab", page, `<a href="`+projectPage+`">Open<span class="sr-only"> project Mobile app</span></a>`)
}

// The old addresses of a project's tabs lead to its page, query kept; the
// old settings address too. A project nobody may see is still not found
// once there.
func TestProjectPageOldTabs(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	for _, tail := range []string{"/rules", "/team", "/people", "/rules?try=acme/app"} {
		target := projectPage + tail
		code, page := o.get(target)
		_, q, _ := strings.Cut(tail, "?")
		want := projectPage
		if q != "" {
			want += "?" + q
		}
		if code != http.StatusMovedPermanently || !strings.Contains(page, `href="`+want+`"`) {
			t.Errorf("GET %s: %d, want a redirect to %s\n%s", target, code, want, page)
		}
	}
	if code, _ := o.get("/o/acme/p/" + apiProjectID + "/settings"); code != http.StatusMovedPermanently {
		t.Errorf("GET the old settings address: %d, want a redirect", code)
	}
	pl.setRepos("acme/secret")
	o.role(acmeMember, http.StatusOK)
	if code, _ := o.get(projectPage); code != http.StatusNotFound {
		t.Errorf("a project of repositories octo can't see: %d, want 404", code)
	}
}

// Its history stays readable on the project's page: Everything changed
// here, with "Show older" answered on the page itself.
func TestProjectPageHistory(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	withAudit(o, pl, store.AuditLine{AuditEntry: store.AuditEntry{ID: 9, At: auditAt, By: store.Who{ID: "7", Login: "alice"},
		Level: levels.Ref{Kind: levels.Project, ID: apiProjectID, Name: "Mobile app"}, What: "project renamed", Summary: "Renamed project Phone to Mobile app."}})
	_, page := o.get(projectPage)
	wantIn(t, "history", auditFold(t, page), "Download (CSV)")
	r := o.signedIn(httptest.NewRequest(http.MethodGet, projectPage+"?audit=1", nil))
	r.Host = "localhost"
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if part := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(part, `class="audit-page"`) || strings.Contains(part, "<main") {
		t.Errorf("Show older: %d\n%s", w.Code, part)
	}
}

// A project holds no settings since projects became groups (#326): every
// post to its Rules (a value, "Use the workspace value", a lock) is gone,
// says where to set it instead, and saves nothing.
func TestProjectPageTakesNoSettings(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	for _, f := range []url.Values{
		form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"),
		form("setting", "mode", "act", "use_server", "v", "1"),
		form("setting", "mode", "act", "lock", "lock", "locked", "v", "0"),
	} {
		code, page := o.post(projectPage+"/rules", f)
		if code != http.StatusGone || len(o.fl.savesMade()) != 0 {
			t.Errorf("%s: %d, %d saves\n%s", f.Get("act"), code, len(o.fl.savesMade()), page)
		}
		wantIn(t, f.Get("act"), page, "Projects no longer hold settings: set it on the workspace or the repository.")
	}
}

// Under the workspace's lock, a project still takes nothing, whatever a
// post says (a project holds no settings: #326).
func TestProjectPageLockedAtOrg(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut, Lock: levels.Locked})
	for _, f := range []url.Values{
		form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"),
		form("setting", "mode", "act", "lock", "lock", "locked", "v", "0"),
	} {
		if code, page := o.post(projectPage+"/rules", f); code != http.StatusGone || len(o.fl.savesMade()) != 0 {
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
	wantIn(t, "empty", page, "No repository is in Mobile app yet. Add repositories to it here.")
	wantNotIn(t, "empty", page, "Try it")
	o, pl = newProjectPageSite(t)
	pl.setRepos()
	o.role(acmeMember, http.StatusOK)
	if code, _ := o.get(projectPage); code != http.StatusNotFound {
		t.Errorf("empty project, member: %d, want 404", code)
	}
}

// The organization crumb of a project's page is a link where the
// organization's page opens for the person (#4726). A role is given on
// the workspace only (#808): one on the project alone can't be given, so
// it opens nothing.
func TestProjectOrgCrumbLink(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ps.makeBlind("cat")
	path := "/w/acme/p/" + apiProjectID
	link := `<a href="/w/acme">Workspace acme</a>`
	give := func(q string) {
		t.Helper()
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+q, `{"login":"cat","role":"viewer"}`); code != http.StatusOK {
			t.Fatalf("give cat a role at %s: %d %v", q, code, out)
		}
	}

	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?project="+apiProjectID, `{"login":"cat","role":"viewer"}`); code != http.StatusGone {
		t.Fatalf("a role on the project alone: %d %v, want 410", code, out)
	}
	if code, _ := ps.page("cat", http.MethodGet, path, nil); code != http.StatusNotFound {
		t.Errorf("cat, no role, opens the project: %d", code)
	}

	give(peopleOrg)
	if code, body := ps.page("cat", http.MethodGet, path, nil); code != http.StatusOK || !strings.Contains(body, link) {
		t.Errorf("cat, role on the organization: %d, link %v", code, strings.Contains(body, link))
	}
	if code, body := ps.page("owner", http.MethodGet, path, nil); code != http.StatusOK || !strings.Contains(body, link) {
		t.Errorf("owner: %d, link %v", code, strings.Contains(body, link))
	}
}
