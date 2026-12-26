package web

import (
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/admin/admintest"
)

// fakeOrgList is the admin page's list of organizations in memory.
type fakeOrgList = admintest.List

// adminDB is the database the admin page reads and removes through.
type adminDB struct {
	*fakeLaunchers
	*fakeOrgDeletes
	*fakeOrgList
}

// adminApp is a server without sign-in (whoever reaches it runs it), with
// list as its organizations and deletes as its deletions.
func adminApp(t *testing.T, list *fakeOrgList, deletes *fakeOrgDeletes) (*Server, *httptest.Server) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: leases, Config: config.Default(), Now: time.Now}
	if list != nil {
		app.Launch.Store = adminDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, deletes, list}
	}
	site := serveApp(t, app)
	return app, site
}

// wsDB is the operator's database with its workspace reads: the
// workspaces are the organizations of the list.
type wsDB struct {
	*fakeOperatorDB
	orgs []store.OrgRow
}

func (d wsDB) OperatorWorkspaceOf(_ context.Context, owner string) (store.OrgRow, bool, error) {
	for _, o := range d.orgs {
		if o.Org == strings.ToLower(owner) {
			return o, true, nil
		}
	}
	return store.OrgRow{}, false, nil
}

func (d wsDB) OperatorWorkspaceCases(_ context.Context, owner string, open bool, _ int) ([]store.OperatorCase, error) {
	var out []store.OperatorCase
	for _, c := range d.cases {
		if c.Owner == owner && c.Open() == open {
			out = append(out, c)
		}
	}
	return out, nil
}

func (d wsDB) OrgsSearch(_ context.Context, q string, limit int) ([]store.OrgRow, error) {
	var out []store.OrgRow
	for _, o := range d.orgs {
		if strings.Contains(o.Org, strings.ToLower(q)) && len(out) < limit {
			out = append(out, o)
		}
	}
	return out, nil
}

func (d wsDB) OperatorRepoOrder(context.Context, string) ([]string, error) {
	return []string{"acme/first", "acme/secret-app"}, nil
}

func (d wsDB) OperatorWorkspaceLog(context.Context, string, int) ([]store.OperatorAct, error) {
	return nil, nil
}

// workspaceApp is adminApp whose database also has the operator's cases
// (cases) and workspace pages, for the organizations of list.
func workspaceApp(t *testing.T, list *fakeOrgList, deletes *fakeOrgDeletes, cases ...store.OperatorCase) (*Server, *httptest.Server) {
	t.Helper()
	app, site := adminApp(t, list, deletes)
	app.Launch.Store = wsDB{&fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), cases: cases}, list.Orgs}
	return app, site
}

// postAdmin presses Remove with v, picking a reason when v has none.
func postAdmin(t *testing.T, c *http.Client, site string, v url.Values) (int, string, string) {
	t.Helper()
	if !v.Has("why") {
		v.Set("why", "they_asked")
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/admin/remove", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// #1907: the admin page lists the organizations a page at a time, each
// with its repositories, agents with a claim now, when it was added and the
// limits it is near, and today's new workspaces against the daily
// cap.
func TestAdminPageLists(t *testing.T) {
	t.Parallel()
	added := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	var orgs []store.OrgRow
	for i := range admin.PageSize + 1 {
		orgs = append(orgs, store.OrgRow{Org: fmt.Sprintf("org%03d", i), Repos: 1, Added: added})
	}
	orgs[0] = store.OrgRow{Org: "acme", Repos: 450, Added: added}
	list := &fakeOrgList{Orgs: orgs, Today: 3, Use: map[string]orglimits.Counts{"acme": {orglimits.Repositories: 450}},
		Agents: map[string]int{"acme": 2}}
	_, site := adminApp(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})

	code, body := get(t, noFollow(), site.URL+"/admin/workspaces")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	inOrder(t, body, `-panel-title" tabindex="-1">Workspaces</h2>`, "New workspaces today: 3.",
		`<th scope="row"><a href="/admin/workspace/acme">acme</a></th>`, `<td data-label="Repositories">450</td>`, `<td data-label="Agents with a claim">2</td>`,
		html.EscapeString("acme uses 450 of 500 repositories this server allows."),
		`<th scope="row"><a href="/admin/workspace/org001">org001</a></th>`, `<a href="/admin/workspaces?after=org099">Next page</a>`)
	if strings.Contains(body, `/admin/workspace/org100"`) || strings.Contains(body, "Remove acme") || strings.Contains(body, "First page") {
		t.Errorf("first page shows more than %d, or a link back:\n%s", admin.PageSize, body)
	}
	if list.Limits[0] != admin.PageSize {
		t.Errorf("asked for %d a page, want %d", list.Limits[0], admin.PageSize)
	}
	// Agents are counted for the page's organizations only, in one read.
	if len(list.Asked) != 1 || len(list.Asked[0]) != admin.PageSize || list.Asked[0][0] != "acme" || list.Asked[0][admin.PageSize-1] != "org099" {
		t.Errorf("agents counted for %v, want the page's %d organizations", list.Asked, admin.PageSize)
	}
	_, body = get(t, noFollow(), site.URL+"/admin/workspaces?after=org099")
	inOrder(t, body, `<a href="/admin/workspace/org100">org100</a>`, `<a href="/admin/workspaces">First page</a>`)
	if strings.Contains(body, "Next page") {
		t.Errorf("last page links on:\n%s", body)
	}
}

// The daily cap shows when set; a list that can't be read says so; a
// server without a database says the list needs one.
func TestAdminPageStates(t *testing.T) {
	t.Parallel()
	app, site := adminApp(t, &fakeOrgList{Today: 4}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	n := 10
	l := orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: &n}, false)
	app.limits().caps = &l
	_, body := get(t, noFollow(), site.URL+"/admin/workspaces")
	inOrder(t, body, "New workspaces today: 4 of 10 a day.", "No workspace uses this server yet.")

	// Agents that can't be counted show as unread, not as 0.
	_, site = adminApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}, AgentsDown: true}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	_, body = get(t, noFollow(), site.URL+"/admin/workspaces")
	inOrder(t, body, "couldn't read some numbers", `<a href="/admin/workspace/acme">acme</a></th>`, `<td data-label="Agents with a claim"><span class="muted">Couldn't read</span></td>`)

	_, site = adminApp(t, &fakeOrgList{Down: true}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	_, body = get(t, noFollow(), site.URL+"/admin/workspaces")
	inOrder(t, body, "couldn't count today's new workspaces", "couldn't read the list just now")

	_, site = adminApp(t, nil, nil)
	_, body = get(t, noFollow(), site.URL+"/admin/workspaces")
	inOrder(t, body, "This list needs Mergepace's database")
	if strings.Contains(body, "Remove") {
		t.Errorf("Remove without a database:\n%s", body)
	}
}

// Only whoever runs the server opens the page or removes: everyone else
// gets 404, and nothing is asked to be deleted.
func TestAdminPageServerAdminsOnly(t *testing.T) {
	t.Parallel()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	app, site := adminApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, deletes)
	app.Hosted = true // without sign-in, nobody on the hosted server
	if code, _ := get(t, noFollow(), site.URL+"/admin/workspaces"); code != http.StatusNotFound {
		t.Errorf("GET: %d, want 404", code)
	}
	if code, _, _ := postAdmin(t, noFollow(), site.URL, url.Values{"org": {"acme"}}); code != http.StatusNotFound {
		t.Errorf("POST: %d, want 404", code)
	}
	if len(deletes.asked) != 0 {
		t.Errorf("asked to delete: %+v", deletes.asked)
	}

	// Signed in on the hosted server: the listed login opens it, others
	// don't.
	asite, aapp, c, _ := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
	aapp.Hosted, aapp.ServerAdmins = true, []string{"someone"}
	if code, _ := get(t, c, asite.URL+"/admin/workspaces"); code != http.StatusNotFound {
		t.Errorf("hosted, not listed: %d, want 404", code)
	}
	aapp.ServerAdmins = []string{"octo"}
	if code, body := get(t, c, asite.URL+"/admin/workspaces"); code != http.StatusOK || !strings.Contains(body, `-panel-title" tabindex="-1">Workspaces</h2>`) {
		t.Errorf("hosted, listed: %d\n%s", code, body)
	}
}

// removeSite is a server with sign-in where octo, signed in on c, runs
// it, with list as its organizations and deletes as its deletions.
func removeSite(t *testing.T, list *fakeOrgList, deletes *fakeOrgDeletes) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	site, app, c, _ := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
	app.Launch.Store = adminDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, deletes, list}
	app.ServerAdmins = []string{"octo"}
	return app, site, c
}

// removeWorkspaceSite is removeSite whose database also has the
// workspace pages, for the organizations of list.
func removeWorkspaceSite(t *testing.T, list *fakeOrgList, deletes *fakeOrgDeletes) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	app, site, c := removeSite(t, list, deletes)
	app.Launch.Store = wsDB{&fakeOperatorDB{adminDB: app.Launch.Store.(adminDB)}, list.Orgs}
	return app, site, c
}

// "Remove" starts deleting the organization's data as "Delete this
// organization's data" does, then shows how far it got.
func TestAdminPageRemove(t *testing.T) {
	t.Parallel()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1000}
	_, site, c := removeSite(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, deletes)
	code, loc, body := postAdmin(t, c, site.URL, url.Values{"org": {" Acme "}})
	if code != http.StatusSeeOther || loc != "/admin/workspaces?removed=acme" {
		t.Fatalf("%d %q\n%s", code, loc, body)
	}
	deletes.mu.Lock()
	asked := deletes.asked
	deletes.mu.Unlock()
	if len(asked) != 1 || asked[0].Org != "acme" || asked[0].Reason != store.OrgDeleteAsked {
		t.Fatalf("asked: %+v", asked)
	}
	_, body = get(t, c, site.URL+loc)
	if !strings.Contains(body, "Removing acme") {
		t.Errorf("no progress:\n%s", body)
	}
	// No organization: refused, nothing asked.
	if code, _, body := postAdmin(t, c, site.URL, url.Values{"org": {"a/b"}}); code != http.StatusBadRequest || !strings.Contains(body, "Pick an organization from the list") {
		t.Errorf("bad name: %d\n%s", code, body)
	}
	// No reason: refused, nothing asked.
	if code, _, body := postAdmin(t, c, site.URL, url.Values{"org": {"acme"}, "why": {""}}); code != http.StatusBadRequest || !strings.Contains(body, "Pick why you remove acme") {
		t.Errorf("no reason: %d\n%s", code, body)
	}
	if len(deletes.asked) != 1 {
		t.Errorf("asked again: %+v", deletes.asked)
	}
	// A refused form isn't kept by the browser either.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/admin/remove", strings.NewReader("org="))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("refused: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

// On a server without sign-in nobody is signed in on the page, so Remove
// is refused there and deletes nothing (#832).
func TestAdminPageRemoveNeedsSignIn(t *testing.T) {
	t.Parallel()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	_, site := workspaceApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, deletes)
	if _, page := get(t, noFollow(), site.URL+"/admin/workspace/acme"); strings.Contains(page, `action="/admin/remove"`) || !strings.Contains(page, "this server has no sign-in") {
		t.Errorf("Remove offered without sign-in:\n%s", page)
	}
	if code, _, body := postAdmin(t, noFollow(), site.URL, url.Values{"org": {"acme"}}); code != http.StatusForbidden || !strings.Contains(body, "needs you signed in") {
		t.Errorf("no sign-in: %d\n%s", code, body)
	}
	if len(deletes.asked) != 0 {
		t.Errorf("asked to delete: %+v", deletes.asked)
	}
}

// #2132: on the hosted server, a listed admin's Remove records their
// login; a signed-in login that isn't listed gets 404, and a post from
// another site is refused; neither deletes anything.
func TestAdminPageRemoveSignedIn(t *testing.T) {
	t.Parallel()
	site, app, c, _ := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = adminDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, deletes, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}}
	app.Hosted, app.ServerAdmins = true, []string{"someone"}
	asked := func() []store.OrgDelete {
		deletes.mu.Lock()
		defer deletes.mu.Unlock()
		return append([]store.OrgDelete(nil), deletes.asked...)
	}

	if code, _, body := postAdmin(t, c, site.URL, url.Values{"org": {"acme"}}); code != http.StatusNotFound {
		t.Errorf("not listed: %d, want 404\n%s", code, body)
	}
	if a := asked(); len(a) != 0 {
		t.Errorf("not listed, asked to delete: %+v", a)
	}

	app.ServerAdmins = []string{"Octo"}
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/admin/remove", strings.NewReader("org=acme"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://elsewhere.example")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("from another site: %d, want 403", resp.StatusCode)
	}
	if a := asked(); len(a) != 0 {
		t.Errorf("from another site, asked to delete: %+v", a)
	}

	code, loc, body := postAdmin(t, c, site.URL, url.Values{"org": {"acme"}})
	if code != http.StatusSeeOther || loc != "/admin/workspaces?removed=acme" {
		t.Fatalf("listed: %d %q\n%s", code, loc, body)
	}
	app.orgDeleter().wg.Wait()
	if a := asked(); len(a) != 1 || a[0].Org != "acme" || a[0].By != "octo" {
		t.Errorf("asked: %+v, want acme by octo", a)
	}
}

// #2204: while a removal's total is counted, the page says "Removing
// acme…" with no number, as the Stop using page does, not "(0 of 0)".
// One started without its code host says what stays, and points to its
// page, which offers Remove again, which gives the code host so they go
// too.
func TestAdminPageRemovingStates(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{
		"acme":   {Org: "acme", Host: "github.com", Reason: store.OrgDeleteAsked, Asked: now, Due: now.Add(time.Hour), Started: now, Counting: true},
		"nohost": {Org: "nohost", Reason: store.OrgDeleteAsked, Asked: now, Due: now.Add(time.Hour), Started: now, Done: 3, Total: 9},
	}}
	app, site, c := removeWorkspaceSite(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}, {Org: "nohost", Repos: 1}}}, deletes)
	_, body := get(t, c, site.URL+"/admin/workspaces?removed=acme")
	app.orgDeleter().wg.Wait()
	if !strings.Contains(body, "Removing acme… Mergepace deletes") || strings.Contains(body, " of 0)") {
		t.Errorf("counting:\n%s", body)
	}
	if strings.Contains(body, "without knowing its") {
		t.Errorf("a removal with its code host says it has none:\n%s", body)
	}
	_, body = get(t, c, site.URL+"/admin/workspaces?removed=nohost")
	app.orgDeleter().wg.Wait()
	for _, want := range []string{"Removing nohost… (3 of 9). Mergepace deletes", "without knowing its GitHub server, so its projects and its repositories' settings stay", `<a href="/admin/workspace/nohost">nohost</a> and press Remove again to remove them too.`} {
		if !strings.Contains(body, want) {
			t.Errorf("without its code host: no %q\n%s", want, body)
		}
	}
	// On its page: Remove again for the one without its host, none for the
	// one under way with it.
	_, body = get(t, c, site.URL+"/admin/workspace/nohost")
	if !strings.Contains(body, "Remove nohost?") {
		t.Errorf("no Remove again on the page of a removal without its code host:\n%s", body)
	}
	if !strings.Contains(body, "<li>Its own settings and their history</li>") {
		t.Errorf("the confirmation doesn't name the workspace's own settings:\n%s", body)
	}
	_, body = get(t, c, site.URL+"/admin/workspace/acme")
	if strings.Contains(body, "Remove acme?") || !strings.Contains(body, "Removing acme…") {
		t.Errorf("Remove offered for a removal under way with its code host:\n%s", body)
	}
}

// #2132: the header links to /admin for whoever runs a server with a
// database; not without one, nor for anyone else.
func TestAdminHeaderLink(t *testing.T) {
	t.Parallel()
	const link = `<a class="help-link org-link" href="/admin"`
	_, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	if _, body := get(t, noFollow(), site.URL+"/"); !strings.Contains(body, link+">Cases</a>") {
		t.Errorf("server admin, with a database: no link\n%s", body)
	}
	if _, body := get(t, noFollow(), site.URL+"/admin/workspaces"); !strings.Contains(body, link+` aria-current="page">Cases</a>`) {
		t.Errorf("on /admin: link not marked current\n%s", body)
	}
	_, site = adminApp(t, nil, nil)
	if _, body := get(t, noFollow(), site.URL+"/"); strings.Contains(body, link) {
		t.Errorf("no database: link shown\n%s", body)
	}
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.Hosted = true // nobody signed in runs the hosted server
	if _, body := get(t, noFollow(), site.URL+"/"); strings.Contains(body, link) {
		t.Errorf("not a server admin: link shown\n%s", body)
	}
}

// #2169: ?removed= for an organization waiting after an uninstall says
// it waits (for its day, or for the code host to confirm the app is still
// gone) and how to keep everything, not that removing starts in a moment.
func TestAdminPageRemovedAfterUninstallWaits(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{
		"later": {Org: "later", Reason: store.OrgDeleteUninstalled, Asked: now, Due: now.Add(24 * time.Hour)},
		"due":   {Org: "due", Reason: store.OrgDeleteUninstalled, Asked: now.Add(-48 * time.Hour), Due: now.Add(-time.Hour)},
	}}
	app, site := adminApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "other", Repos: 1}}}, deletes)
	c := noFollow()
	for org, want := range map[string]string{
		"later": "so Mergepace removes its data on ",
		"due":   "so Mergepace removes its data next, once GitHub confirms the app is still gone.",
	} {
		_, body := get(t, c, site.URL+"/admin/workspaces?removed="+org)
		if !strings.Contains(body, "The app was uninstalled from every repository of "+org) || !strings.Contains(body, want) ||
			!strings.Contains(body, "Installing the app again before then keeps everything.") || strings.Contains(body, "starts in a moment") {
			t.Errorf("%s:\n%s", org, body)
		}
	}
	app.orgDeleter().wg.Wait()
}

// The admin page lists the features that are off, with why.
func TestAdminPageListsOffFeatures(t *testing.T) {
	t.Parallel()
	list := &fakeOrgList{}
	_, site := adminApp(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	_, body := get(t, noFollow(), site.URL+"/admin/workspaces")
	inOrder(t, body, "Off on this server:", "approval keys for reviewer runs: the launcher store has no CI sign-in store")
}

// #2984: Remove on /admin answers an htmx press with the card only: the
// progress line on success, the problem inside it (200) otherwise. The
// forms keep method and action for use without script.
func TestAdminPageRemoveSwapsItsBlock(t *testing.T) {
	t.Parallel()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1000}
	_, site, c := removeWorkspaceSite(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, deletes)
	// Remove is on the workspace's own page, a form that goes
	// back to the list; the list has none.
	_, page := get(t, c, site.URL+"/admin/workspace/acme")
	for _, want := range []string{`method="post" action="/admin/remove"`, `name="org" value="acme"`, `name="why" value="they_asked" required`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q\n%s", want, page)
		}
	}
	if !strings.Contains(page, "<li>Its own settings and their history</li>") {
		t.Errorf("the confirmation doesn't name the workspace's own settings:\n%s", page)
	}
	if _, list := get(t, c, site.URL+"/admin/workspaces"); strings.Contains(list, `action="/admin/remove"`) {
		t.Errorf("the list still has Remove:\n%s", list)
	}
	resp, b := hxPost(t, c, site.URL, "/admin/remove", url.Values{"org": {"a/b"}, "why": {"they_asked"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
		strings.Contains(b, "<html") || !strings.Contains(b, `id="admin"`) || !strings.Contains(b, "Pick an organization from the list") {
		t.Fatalf("refused: %d\n%s", resp.StatusCode, b)
	}
	resp, b = hxPost(t, c, site.URL, "/admin/remove", url.Values{"org": {"acme"}, "why": {"they_asked"}})
	if resp.StatusCode != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, `id="admin"`) || !strings.Contains(b, "Removing acme") {
		t.Fatalf("removed: %d\n%s", resp.StatusCode, b)
	}
}

// #829: a workspace's page names no repository, task or pull request
// title, shows its head sentence, is linked from the list and from its
// cases, is "not found" for anyone who doesn't run the server (and for a
// workspace that doesn't exist), and the list searches by name.
func TestWorkspacePageInTheServer(t *testing.T) {
	t.Parallel()
	now := time.Now()
	list := &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 2, Added: now}, {Org: "zeta", Repos: 1, Added: now}}}
	app, site := workspaceApp(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}},
		store.OperatorCase{ID: 6, Owner: "acme", Source: operator.Stuck, Cause: "changes_not_fixed", Opened: now.Add(-5 * time.Hour),
			Places: []store.OperatorPlace{{Repo: "acme/secret-app", Ref: "#4", Since: now.Add(-4 * time.Hour)}}},
		store.OperatorCase{ID: 7, Owner: "acme", Source: operator.Report, Title: "Our secret-app is broken", Opened: now.Add(-48 * time.Hour), Closed: now.Add(-40 * time.Hour)})
	c := noFollow()
	code, body := get(t, c, site.URL+"/admin/workspace/acme")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	inOrder(t, body, "<h1>Cases</h1>", `tabindex="-1">acme</h2>`, "Stuck: requested changes not made in Repository 2, for 4 hours.", "Stuck work", "<td data-label=\"What waits\">Requested changes not made</td>",
		"Plan and limits", "Cases before", "acme sent a report.", "What we did here", "Remove its data")
	for _, leak := range []string{"secret-app", "acme/", "Our secret"} {
		if strings.Contains(body, leak) {
			t.Errorf("%q is in the page's HTML", leak)
		}
	}
	// The list and the case link to it; the list searches by name.
	_, body = get(t, c, site.URL+"/admin/workspaces?q=ZE")
	inOrder(t, body, `role="search"`, `value="ZE"`, `<a href="/admin/workspace/zeta">zeta</a>`)
	if strings.Contains(body, "/admin/workspace/acme") {
		t.Errorf("the search lists acme:\n%s", body)
	}
	_, body = get(t, c, site.URL+"/admin/case/6")
	inOrder(t, body, `href="/admin/workspace/acme"`)
	// Nothing to find: the same answer as for a stranger.
	if code, _ := get(t, c, site.URL+"/admin/workspace/nope"); code != http.StatusNotFound {
		t.Errorf("unknown workspace: %d, want 404", code)
	}
	app.Hosted = true // nobody signed in runs the hosted server
	if code, _ := get(t, c, site.URL+"/admin/workspace/acme"); code != http.StatusNotFound {
		t.Errorf("for someone who doesn't run the server: %d, want 404", code)
	}
}

// The Remove confirmation lists the workspace's own settings, as the Stop
// using page does, and leaves the line out when this server can't tell which
// projects are the workspace's (they stay, and so do its own settings).
func TestAdminRemoveListsOwnSettings(t *testing.T) {
	t.Parallel()
	const line = "<li>Its own settings and their history</li>"
	part := func(noHost bool) string {
		app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		if err := app.pageTemplates("operator").ExecuteTemplate(&b, "adminRemove", map[string]any{"Org": "acme", "NoHost": noHost, "Reasons": nil}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	with := part(false)
	wantAll(t, with, line, "<li>Settings of its repositories</li>")
	without := part(true)
	if strings.Contains(without, line) || !strings.Contains(without, "Its projects and its repositories' settings stay") {
		t.Errorf("without its code host:\n%s", without)
	}
}
