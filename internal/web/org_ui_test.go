package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The page's own fetch gives the numbers again, without the layout; with
// no repository to show, it sends the browser home.
func TestHomePart(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	w := httptest.NewRecorder()
	s.homePart(w, httptest.NewRequest("GET", "/home/part", nil))
	if w.Code != http.StatusNoContent || w.Header().Get("HX-Redirect") != "/" {
		t.Errorf("GET /home/part with no repository = %d, HX-Redirect %q", w.Code, w.Header().Get("HX-Redirect"))
	}

	o := s.orgPage(context.Background(), []string{"acme/app"})
	w = httptest.NewRecorder()
	s.render(w, "home", "org", s.page(httptest.NewRequest("GET", "/home/part", nil), pageData{Repos: []string{"acme/app"}, Org: &o}))
	body := strings.TrimSpace(w.Body.String())
	if !strings.HasPrefix(body, `<div id="org-numbers" hx-get="/home/part"`) || !strings.HasSuffix(body, "</div>") || strings.Contains(body, "<html") {
		t.Errorf("the numbers' fragment:\n%s", body)
	}
}

// #169 follow-up: the one plain list's table is named "Repositories"
// for screen readers, never "Repositories in Repositories".
func TestOrgPlainTableLabel(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app"})
	body := renderOrg(t, app, o)
	if !strings.Contains(body, `aria-label="Repositories"`) || strings.Contains(body, "Repositories in Repositories") {
		t.Error("the plain list's table isn't named \"Repositories\"")
	}
	o = app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "beta/api"})
	if body := renderOrg(t, app, o); !strings.Contains(body, `aria-label="Repositories in acme"`) {
		t.Error("a named group's table isn't named for its organization")
	}
}

// The answer card opens All repositories in plain words: how many
// repositories need the person, the one that needs them most, and one
// filled button to open it. Conflicts and security alerts count in a row's
// Needs you as well as what Today lists.
func TestOrgAnswerWords(t *testing.T) {
	t.Parallel()

	row := func(name string, needs, conflicts, alerts int) orgRow {
		return orgRow{Name: name, Link: "/r/" + name, needs: needs, conflictN: conflicts, alertN: alerts}
	}
	for _, c := range []struct {
		name    string
		d       orgData
		rows    []orgRow
		want    string
		openTo  string
		hasOpen bool
	}{
		{"one", orgData{}, []orgRow{row("a/b", 5, 0, 0), row("c/d", 0, 0, 0)}, "1 repository needs you a/b: 5 things. The others run fine.", "a/b", true},
		{"one thing", orgData{}, []orgRow{row("a/b", 1, 0, 0)}, "1 repository needs you a/b: 1 thing. The others run fine.", "a/b", true},
		{"conflicts and alerts count", orgData{}, []orgRow{row("a/b", 1, 2, 3)}, "1 repository needs you a/b: 3 things. The others run fine.", "a/b", true},
		{"several: the most first", orgData{}, []orgRow{row("a/b", 1, 0, 0), row("c/d", 4, 0, 0)}, "2 repositories need you c/d: 4 things.", "c/d", true},
		{"nothing", orgData{}, []orgRow{row("a/b", 0, 0, 0)}, "Nothing needs you", "", false},
		{"loading, nothing yet", orgData{Loading: 1}, []orgRow{row("a/b", 0, 0, 0)}, "Nothing needs you so far", "", false},
		{"loading with some", orgData{Loading: 1}, []orgRow{row("a/b", 2, 0, 0)}, "At least 1 repository needs you a/b: 2 things.", "a/b", true},
	} {
		a := orgAnswerFor(c.d, c.rows)
		if got := strings.TrimSpace(a.Lead + " " + a.Rest); got != c.want {
			t.Errorf("%s: answer %q, want %q", c.name, got, c.want)
		}
		if a.OpenRepo != c.openTo {
			t.Errorf("%s: the button opens %q, want %q", c.name, a.OpenRepo, c.openTo)
		}
		if loading := a.Still != ""; loading != (c.d.Loading > 0) {
			t.Errorf("%s: Still getting numbers = %q with Loading %d", c.name, a.Still, c.d.Loading)
		}
	}
}

// The page's one filled button is Open <repository>, only while a
// repository needs you; the typed form's Open and Add a repository stay
// outlined.
func TestOrgOneFilledButton(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	for _, c := range []struct {
		name  string
		needs int
		want  int
	}{{"needs you", 2, 1}, {"nothing", 0, 0}} {
		o := orgData{InstallURL: "https://git.example/install", Needs: c.needs}
		o.Answer = orgAnswerFor(o, []orgRow{{Name: "x/y", Link: "/r/x/y", needs: c.needs}})
		body := renderOrg(t, s, o)
		if got := strings.Count(body, `class="button primary ui-act"`) + strings.Count(body, `class="primary"`); got != c.want {
			t.Errorf("%s: %d filled buttons, want %d", c.name, got, c.want)
		}
		if c.want == 1 && !strings.Contains(body, `href="/r/x/y"`) || c.want == 1 && !strings.Contains(body, ">Open x/y<") {
			t.Errorf("%s: no Open x/y button", c.name)
		}
		if c.want == 0 && !strings.Contains(body, "Nothing needs you") {
			t.Errorf("%s: the answer isn't Nothing needs you", c.name)
		}
	}
}

// Real repositories: Setup steps left give Open setup and the repository
// named in Needs you; Loading gives the loading line.
func TestOrgPageAnswer(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	o := s.orgPage(context.Background(), []string{"acme/app"})
	a := orgAnswerFor(o, o.Groups[0].Rows)
	if a.Lead == "" {
		t.Errorf("no answer: %+v", a)
	}
	if o.Loading > 0 && a.Still != "Still getting numbers…" {
		t.Errorf("loading without the loading line: %+v", a)
	}
}

// All repositories opens with the answer and the list; the totals, Needs you, What to change, Where the time went, Wasted work and the usage
// note sit in one closed More fold at the bottom, its summary naming what
// it holds (#3002). The page shows one "Updated" time: the lede's.
func TestOrgMoreFoldAtTheBottom(t *testing.T) {
	t.Parallel()

	app := orgStatsSite(t, twoReposTwoDays())
	st, _ := app.orgStatsFor(context.Background(), nil, []string{"acme/app", "acme/web"})
	if st.Count == 0 {
		t.Fatalf("no suggestions to fold: %+v", st)
	}
	o := orgData{
		Updated: statsNow, Needs: 1, Stats: st,
		NeedsYou: []orgNeed{{Text: "acme/app: 1 thing needs you", Link: "/r/acme/app"}},
		Groups:   []orgGroup{{Plain: true, Rows: []orgRow{{Name: "acme/app", Link: "/r/acme/app"}}}},
		Usage:    &orgUsage{Total: "about 1.3M"},
	}
	o.Answer = orgAnswerFor(o, []orgRow{{Name: "acme/app", Link: "/r/acme/app", needs: 1}})
	body := renderOrg(t, app, o)
	more := strings.Index(body, `<details id="more" class="org-group card">`)
	if more < 0 {
		t.Fatalf("no closed More fold:\n%s", body)
	}
	inBodyOrder(t, body, `id="answer"`, `aria-label="Repositories"`, `<details id="more"`,
		`<summary><h2>This week across all repositories</h2> <span class="hint">What to change (`+strconv.Itoa(st.Count)+`) · Where the time went · Wasted work · How usage is counted</span></summary>`,
		`id="todo">What to change`, `id="time">Where the time went`, "<h4>Wasted work</h4>", "Usage is a weighted count of tokens", "</details>\n</div>")
	inBodyOrder(t, body, `<details id="more"`, `aria-label="Totals"`, `id="needs-you"`)
	for _, w := range []string{"What to change", "Where the time went", "Wasted work", "Usage is a weighted count"} {
		if strings.Contains(body[:more], w) {
			t.Errorf("%q shows before More", w)
		}
	}
	if got := strings.Count(strings.ToLower(body), "updated "); got != 1 {
		t.Errorf("%d \"Updated\" times, want 1", got)
	}
}

// The More summary names what the fold holds in each state.
func TestOrgMoreSummary(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		d    orgData
		want string
	}{
		{"no database", orgData{Stats: orgStats{NoDatabase: true}}, "Wait times and suggestions"},
		{"failed", orgData{Stats: orgStats{Failed: msgStatsFailed}, Usage: &orgUsage{}}, "Wait times and suggestions · How usage is counted"},
		{"no data yet", orgData{Stats: orgStats{NoData: true}}, "What to change · Where the time went"},
		{"suggestions", orgData{Stats: orgStats{Count: 8}}, "What to change (8) · Where the time went · Wasted work"},
	} {
		if got := c.d.MoreSummary(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The totals "Needs you" and "Tests failing on main" link to Needs
// you only when their count is above 0 and Needs you is shown (#3002).
func TestOrgTilesLinkOnlyWithACount(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	need := []orgNeed{{Text: "a/b: tests fail on main", Link: "/r/a/b"}}
	for _, c := range []struct {
		name  string
		d     orgData
		links int
	}{
		{"zero", orgData{}, 0},
		{"two each", orgData{Needs: 2, Red: 2, NeedsYou: need}, 2},
		{"waiting only", orgData{Needs: 2, NeedsYou: need}, 1},
		{"counts but Needs you not shown", orgData{Needs: 2, Red: 2}, 0},
	} {
		body := renderOrg(t, s, c.d)
		if got := strings.Count(body, `href="#needs-you"`); got != c.links {
			t.Errorf("%s: %d links to Needs you, want %d", c.name, got, c.links)
		}
		for _, lbl := range []string{"Needs you", "Tests failing on main"} {
			if !strings.Contains(body, `<span class="lbl">`+lbl+`</span>`) {
				t.Errorf("%s: no %q tile", c.name, lbl)
			}
		}
	}
}

// #1037: "Add a repository" installs the App on the code host's web
// address: github.com by default, an Enterprise server's own address there.
func TestInstallURLFollowsHost(t *testing.T) {
	t.Parallel()

	host := githubtest.AppHost(t, "mergepace-x")
	key := testAppKey(t)
	for base, want := range map[string]string{
		"https://api.github.com":         "https://github.com/apps/mergepace-x/installations/new",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/apps/mergepace-x/installations/new",
	} {
		s := &Server{Log: slog.New(slog.DiscardHandler), App: appAt(t, base, host, key)}
		if got := s.installURL(context.Background()); got != want {
			t.Errorf("API at %q: install link %q, want %q", base, got, want)
		}
	}
	if got := (&Server{}).installURL(context.Background()); got != "" {
		t.Errorf("without the App: %q, want none", got)
	}
}

// #3588: with more than one organization, each organization's heading on
// All repositories links to its own page (projects design, "Getting
// around"); the plain list of one organization has no heading.
func TestOrgHeadingsLinkToOrganization(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "beta/api"})
	for _, g := range o.Groups {
		if g.Link != "/w/"+g.Name {
			t.Errorf("group %s links to %q", g.Name, g.Link)
		}
	}
	body := renderOrg(t, app, o)
	for _, want := range []string{`<h3><a href="/w/acme">acme</a>`, `<h3><a href="/w/beta">beta</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("no heading link %s:\n%s", want, body)
		}
	}
	o = app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app"})
	if len(o.Groups) != 1 || o.Groups[0].Link != "" || strings.Contains(renderOrg(t, app, o), `<h3><a href="/w/`) {
		t.Errorf("one organization's plain list links to it: %+v", o.Groups)
	}
}

// #3588: "Open a repository" offers the person's repositories to pick
// from: the list its input names is on the page.
func TestOrgOpenRepositoryOffersRepos(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	body := renderOrg(t, app, app.orgPage(keptIDsOnly(context.Background()), []string{"x/y"}))
	if !strings.Contains(body, `list="my-repos"`) || !strings.Contains(body, `<datalist id="my-repos"><option value="x/y"></datalist>`) {
		t.Errorf("Open a repository has no list of repositories to pick from:\n%s", between(body, `action="/open"`, `</form>`))
	}
}

// #3588: a repository whose only Setup steps left are optional (usage
// reports, a second reviewer account) shows nothing under Needs you, isn't
// "Setup to finish" and gets no "Open setup", as on Today; its Setup
// column still counts the step.
func TestOrgOptionalSetupStepsDoNotNeedYou(t *testing.T) {
	t.Parallel()

	usage := row(setupcheck.KeyUsageReport, setupcheck.Problem, "Set up the usage report")
	usage.Problem = "usage_none"
	_, _, app := doneApp(t, "admin", append(requiredDone(), usage), true, true)
	if st := app.setupStateFor(context.Background(), "acme/app"); st.Todo != 1 || st.Req != 0 {
		t.Fatalf("state %+v, want one optional step to do", st)
	}
	if _, err := app.Router.OpenPulls(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	o := app.orgPage(context.Background(), []string{"acme/app"})
	for _, n := range append(o.NeedsYou, o.NeedsMore...) {
		if strings.Contains(n.Text, "Setup step") {
			t.Errorf("Needs you lists an optional step: %q", n.Text)
		}
	}
	if len(o.Groups) != 1 || len(o.Groups[0].Rows) != 1 {
		t.Fatalf("groups: %+v", o.Groups)
	}
	if r := o.Groups[0].Rows[0]; r.setupTodo != 0 || orgNeedsOf(r) != 0 {
		t.Errorf("an optional step needs you: setupTodo %d, needs %d", r.setupTodo, orgNeedsOf(r))
	}
	if r := o.Groups[0].Rows[0]; r.Going == goingSetup || r.Setup != "1 to do" {
		t.Errorf("row: going %q, setup %q; want not %q, and \"1 to do\"", r.Going, r.Setup, goingSetup)
	}
}

// #5091: with one repository `/` shows the list (that repository, no
// redirect) with New project above it, and the header's switcher ends with
// New project too; Set up still opens first while it isn't done (see
// TestYourRepositoriesNeedNoTyping).
func TestHomeWithOneRepositoryListsItWithNewProject(t *testing.T) {
	t.Parallel()

	browser, base, app := doneApp(t, "admin", requiredDone(), true, true)
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	app.mu.Unlock()
	c := &http.Client{Jar: browser.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("home: %d to %q, want the list", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, want := range []string{`href="/r/acme/app"`, `class="button" href="/w/acme?open=group">New group`, `+ New group`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("home has no %q", want)
		}
	}
}

// #5091: the header path is the owner and links to its page; the switcher
// lists each owner once, sorted, and always ends with New project (the
// owner's projects page).
func TestHeaderPlacesOneRepositoryAndSeveralOwners(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest("GET", "/r/acme/app/today", nil)
	r.SetPathValue("owner", "acme")
	r.SetPathValue("name", "app")
	var s Server
	var h header
	s.headerPlaces(r, pageData{Repos: []string{"zed/x", "acme/app", "Acme/web", "beta/y"}}, &h)
	if len(h.Path) != 1 || h.Path[0] != (crumb{"acme", "/w/acme"}) {
		t.Errorf("path = %v, want just the owner (no project part)", h.Path)
	}
	var owners []string
	for _, o := range h.Owners {
		owners = append(owners, o.Text)
	}
	if got := strings.Join(owners, ","); got != "acme,beta,zed" {
		t.Errorf("owners = %q, want each once, sorted", got)
	}
	if h.NewProject != "/w/acme?open=group" {
		t.Errorf("New project = %q", h.NewProject)
	}

	home := httptest.NewRequest("GET", "/", nil)
	var hh header
	s.headerPlaces(home, pageData{Repos: []string{"acme/app"}}, &hh)
	if len(hh.Path) != 0 || hh.NewProject != "/w/acme?open=group" {
		t.Errorf("home: path %v, New project %q; want no path and New project", hh.Path, hh.NewProject)
	}
}

// #5091: a repository in a project of several shows the project part, one
// that is alone in its project does not.
func TestHeaderPlacesProjectPart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		webIn string
		want  int
	}{{"alone", "", 1}, {"with another repository", apiProjectID, 2}} {
		fp := newFakeProjects()
		fp.webIn = tc.webIn
		s := Server{LevelsDB: func() LevelsStore { return fp }}
		s.levelsRepoOf = func(ctx context.Context, _ string, _ repoIDRead) (store.Repository, error) {
			if !keptIDs(ctx) {
				t.Errorf("%s: the header would ask the git host for the repository", tc.name)
			}
			return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"}, nil
		}
		r := httptest.NewRequest("GET", "/r/acme/app/today", nil)
		r.SetPathValue("owner", "acme")
		r.SetPathValue("name", "app")
		var h header
		s.headerPlaces(r, pageData{Repos: []string{"acme/app", "acme/web"}}, &h)
		if len(h.Path) != tc.want {
			t.Errorf("%s: path = %v, want %d parts", tc.name, h.Path, tc.want)
		}
		if tc.want == 2 && h.Path[1].Link != "/w/acme/p/"+apiProjectID {
			t.Errorf("%s: project link %q", tc.name, h.Path[1].Link)
		}
		// The switcher lists the owner's projects, whatever the page.
		if len(h.Projects) != 2 || h.Projects[0].Text != "Client X" || h.Projects[1].Link != "/w/acme/p/"+apiProjectID {
			t.Errorf("%s: switcher projects = %v, want Client X and Mobile app", tc.name, h.Projects)
		}
	}
}

// #5091: a project's own page shows owner > project in the header, and the
// layout lists the projects in the switcher with a name to filter on.
func TestHeaderPlacesProjectPage(t *testing.T) {
	t.Parallel()

	fp := newFakeProjects()
	s := Server{LevelsDB: func() LevelsStore { return fp }}
	s.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"}, nil
	}
	r := httptest.NewRequest("GET", "/w/acme/p/"+apiProjectID, nil)
	r.SetPathValue("owner", "acme")
	r.SetPathValue("project", apiProjectID)
	var h header
	s.headerPlaces(r, pageData{Repos: []string{"acme/app"}}, &h)
	if len(h.Path) != 2 || h.Path[0].Link != "/w/acme" || h.Path[1] != (crumb{"Mobile app", "/w/acme/p/" + apiProjectID}) {
		t.Errorf("path = %v, want owner then project", h.Path)
	}
}

// #4128: with several repositories the page is All repositories: the
// columns in the design's order, the caption saying how the rows are
// ordered, and the header's link to it only then.
func TestOrgPageColumnsAndHeaderLink(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "acme/web"})
	body := renderOrg(t, app, o)
	inBodyOrder(t, body, "<h1>All repositories</h1>", `id="answer"`, "Slowest first · this week",
		`<th scope="col">Repository</th>`, `<th scope="col">Needs you</th>`, `<th scope="col">Working</th>`,
		`<th scope="col">Time to merge, rounded up</th>`, `<th scope="col">Biggest wait</th>`, `<th scope="col">Usage of a merged pull request</th>`)
	for _, gone := range []string{"How it&#39;s going", `scope="col">Agents<`, `scope="col">Setup<`, `scope="col">Conflicts<`, "Waiting for you</th>"} {
		if strings.Contains(body, gone) {
			t.Errorf("the table still has %q", gone)
		}
	}

	menu := func(repos ...string) string {
		var b bytes.Buffer
		w := httptest.NewRecorder()
		app.render(w, "repo", "layout.html", app.page(httptest.NewRequest("GET", "/", nil), pageData{Title: "x", Repo: "acme/app", Repos: repos}))
		b.Write(w.Body.Bytes())
		return b.String()
	}
	if got := menu("acme/app", "acme/web"); !strings.Contains(got, `<a href="/">All repositories</a>`) {
		t.Error("no link to All repositories with several repositories")
	}
	if got := menu("acme/app"); strings.Contains(got, `<a href="/">All repositories</a>`) {
		t.Error("a link to All repositories with one repository")
	}
}

// #5091: a project of three repositories shows the project part too.
func TestHeaderPlacesProjectOfThree(t *testing.T) {
	t.Parallel()

	fp := threeRepos{newFakeProjects()}
	s := Server{LevelsDB: func() LevelsStore { return fp }}
	s.levelsRepoOf = func(ctx context.Context, _ string, _ repoIDRead) (store.Repository, error) {
		if !keptIDs(ctx) {
			t.Error("the header would ask the git host for the repository")
		}
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"}, nil
	}
	r := httptest.NewRequest("GET", "/r/acme/app/today", nil)
	r.SetPathValue("owner", "acme")
	r.SetPathValue("name", "app")
	var h header
	s.headerPlaces(r, pageData{Repos: []string{"acme/app", "acme/web", "acme/api"}}, &h)
	if len(h.Path) != 2 || h.Path[1].Text != "Mobile app" {
		t.Errorf("path = %v, want owner then project", h.Path)
	}
}

// #5529: All repositories never offers Let it merge, to a writer or an
// admin: a head a principle blocks is let merge only from its
// repository's Today, where mayWaive decides who sees the button (Needs
// you, TestWaiveForViewer). Its row, read from what is kept, lists no
// item that loosens a principle, and no link that posts one.
func TestOrgRowOffersNoLetMerge(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"write", "admin"} {
		app, _, _, _ := waiveSite(t, perm)
		_, needs, at := app.orgRowFor(context.Background(), "acme/app")
		if at.IsZero() {
			t.Fatalf("%s: the row wasn't read from what is kept", perm)
		}
		for _, n := range needs {
			if strings.Contains(n.Link, letMergePath) || strings.Contains(n.Text, letMergeName) || strings.Contains(n.Text, "Outside calls") {
				t.Errorf("%s: All repositories offers Let it merge: %+v", perm, n)
			}
		}
	}
}

// #236: with several workspaces the home page is Your workspaces: each with
// its repositories in short, the ones that need the person first, one with
// no repository too, and New workspace as the one filled button. With one
// workspace the page stays as it was.
func TestHomeYourWorkspaces(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	owners := []crumb{{"acme", "/w/acme"}, {"beta", "/w/beta"}, {"Fresh", "/w/fresh"}}
	build := func(repos []string, v orgView, owners []crumb) orgData {
		at := s.Now()
		s.orgLast.put("acme/app", orgRow{Name: "acme/app", Link: "/r/acme/app", hasData: true, agents: 2, Going: "All good", Tone: toneGreen}, nil, at)
		s.orgLast.put("beta/api", orgRow{Name: "beta/api", Link: "/r/beta/api", hasData: true, needs: 1}, []orgNeed{{Text: "beta/api: look at it", Link: "/r/beta/api/today"}}, at)
		o := s.orgForView(context.Background(), httptest.NewRequest("GET", "/", nil), repos, v, func(_ context.Context, repo string) (orgRow, []orgNeed, time.Time) {
			k, _ := s.orgLast.get(repo, at)
			return k.row, k.needs, at
		})
		o.inWorkspaces(owners)
		return o
	}
	all := orgView{Show: orgShowAll, Page: 1}

	o := build([]string{"acme/app", "beta/api"}, all, owners)
	o.Groups[0].Invite = "/w/beta/people?open=people"
	body := renderOrg(t, s, o)
	wantIn(t, "several", body, "<h1>Your workspaces</h1>", "Find a workspace or repository", `<h2><a href="/w/acme">acme</a></h2>`,
		"2 agents working", "1 needs you", `aria-label="Open Fresh"`, "No repositories yet. Open it to link your code.",
		`href="/w/beta/people?open=people">Invite people`, "This week's numbers")
	wantNotIn(t, "several", body, "Groups and their limits", `id="org-show"`, `id="answer"`)
	if strings.Index(body, `aria-label="beta"`) > strings.Index(body, `aria-label="acme"`) {
		t.Error("the workspace that needs the person isn't first")
	}
	if strings.Count(body, `">Invite people<span class="sr-only">`) != 1 { // the others keep its place, hidden
		t.Error("Invite people shows for a workspace the person may not invite to")
	}

	// One with repositories and one without is several too.
	o = build([]string{"acme/app"}, all, owners[:1:1])
	if o.Several {
		t.Error("one workspace is Your workspaces")
	}
	body = renderOrg(t, s, o)
	wantIn(t, "one", body, "<h1>All repositories</h1>", `id="org-show"`, `id="open-repo"`)
	o = build([]string{"acme/app"}, all, []crumb{owners[0], owners[2]})
	if !o.Several || len(o.Bare) != 1 || o.Groups[0].Plain || o.Groups[0].Name != "acme" || o.Groups[0].Link != "/w/acme" {
		t.Errorf("one with repositories, one without: %+v", o)
	}

	// Find leaves out the workspaces that don't match.
	o = build([]string{"acme/app", "beta/api"}, orgView{Q: "api", Show: orgShowAll, Page: 1}, owners)
	if len(o.Groups) != 1 || o.Groups[0].Name != "beta" || len(o.Bare) != 0 {
		t.Errorf("Find api: groups %+v, bare %v", o.Groups, o.Bare)
	}
	o = build([]string{"acme/app", "beta/api"}, orgView{Q: "fre", Show: orgShowAll, Page: 1}, owners)
	if len(o.Groups) != 0 || len(o.Bare) != 1 {
		t.Errorf("Find fre: groups %+v, bare %v", o.Groups, o.Bare)
	}
	// Show is offered from 11 repositories on, and while it is in use.
	if (orgData{All: orgShowFrom}).ShowPicks() || !(orgData{All: orgShowFrom + 1}).ShowPicks() || !(orgData{View: orgView{Show: orgShowNeeds}}).ShowPicks() {
		t.Error("Show isn't offered when it helps")
	}
}

// #236: Invite people on the home page follows the roles of the workspace's
// own page: its owners and Admins, never a Member.
func TestHomeInviteFollowsRoles(t *testing.T) {
	t.Parallel()
	var app *Server
	ps := newPeopleSite(t, func(a *Server) { app = a })
	for login, role := range map[string]string{"ana": "admin", "bob": "member"} {
		if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {login}, "role": {role}}); code != http.StatusOK {
			t.Fatalf("give %s %s: %d %s", login, role, code, body)
		}
	}
	for login, want := range map[string]bool{"owner": true, "ana": true, "bob": false} {
		r := httptest.NewRequest("GET", ps.site.URL+"/", nil)
		u, _ := url.Parse(ps.site.URL)
		for _, c := range ps.browsers[login].Jar.Cookies(u) {
			r.AddCookie(c)
		}
		if got := mayInviteTo(r.Context(), app, r, "acme", false); got != want {
			t.Errorf("%s: Invite people = %v, want %v", login, got, want)
		}
		if mayInviteTo(r.Context(), app, r, "acme", true) {
			t.Errorf("%s: the one plain list offers Invite people", login)
		}
	}
}

// #682: Your workspaces and the switcher name a workspace as it is named
// now, not by its code account, and two code accounts of one workspace are
// one entry with both their repositories.
func TestRenamedWorkspaceNamedOnHomeAndSwitcher(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"loner/x"}, nil)
	ctx := context.Background()
	if _, err := f.RenameWorkspace(ctx, fabrikamID, "Fabrikam Inc", "fabrikam-inc", workspaces.Person{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	o.app.levels.cache.Changed()
	repos := []string{"acme/app", "loner/x"}

	d := o.app.orgPage(ctx, repos)
	var groups []string
	for _, g := range d.Groups {
		groups = append(groups, g.Name+" "+g.Link)
	}
	slices.Sort(groups)
	if want := []string{"Fabrikam Inc /w/fabrikam-inc", "loner /w/loner"}; !slices.Equal(groups, want) {
		t.Errorf("groups = %q, want %q", groups, want)
	}
	h := header{Who: "octo"}
	r := o.signedIn(httptest.NewRequest("GET", "/", nil))
	o.app.headerPlaces(r, pageData{Repos: repos}, &h)
	d.inWorkspaces(h.Owners)
	for _, b := range d.Bare {
		if b.Link == "/w/fabrikam-inc" || b.Link == "/w/loner" {
			t.Errorf("%v is listed again as having no repository", b)
		}
	}
	r = o.signedIn(httptest.NewRequest("GET", "/r/acme/app/today", nil))
	r.SetPathValue("owner", "acme")
	r.SetPathValue("name", "app")
	h = header{Who: "octo"}
	o.app.headerPlaces(r, pageData{Repos: repos}, &h)
	if len(h.Path) == 0 || h.Path[0] != (crumb{"Fabrikam Inc", "/w/fabrikam-inc"}) {
		t.Errorf("path = %v, want the workspace's name first", h.Path)
	}
	if g := h.Groups[0]; g.Name != "Fabrikam Inc" || !slices.Equal(g.Repos, []string{"acme/app"}) {
		t.Errorf("first in the menu: %+v, want the workspace you are in", g)
	}

	// The workspace's own page, at its new slug.
	r = o.signedIn(httptest.NewRequest("GET", "/w/fabrikam-inc", nil))
	r.SetPathValue("owner", "fabrikam-inc")
	h = header{Who: "octo"}
	o.app.headerPlaces(r, pageData{Repos: repos}, &h)
	if len(h.Path) != 1 || h.Path[0] != (crumb{"Fabrikam Inc", "/w/fabrikam-inc"}) || h.Groups[0].Name != "Fabrikam Inc" {
		t.Errorf("on its own page: path = %v, first in the menu %+v", h.Path, h.Groups[0])
	}

	both := map[string]crumb{"acme": {"Fabrikam Inc", "/w/fabrikam-inc"}, "beta": {"Fabrikam Inc", "/w/fabrikam-inc"}}
	rows := make([]orgBuilt, 2)
	rows[0].row.Name, rows[1].row.Name = "acme/app", "beta/web"
	limits := map[string][]string{"acme": {"a"}, "beta": {"b"}}
	d = o.app.orgPageOf([]string{"acme/app", "beta/web"}, rows, orgReads{places: both, limits: limits})
	if len(d.Groups) != 1 || len(d.Groups[0].Rows) != 2 || !slices.Equal(d.Limits, []string{"a", "b"}) || len(d.places) != 1 {
		t.Errorf("two code accounts of one workspace: %+v, limits %q", d.Groups, d.Limits)
	}
	if got := menuGroups([]crumb{both["acme"]}, both, []string{"acme/app", "beta/web"}, nil, ""); len(got) != 1 || len(got[0].Repos) != 2 {
		t.Errorf("menu: %+v, want one workspace with both", got)
	}
}

// #233: a workspace opens on Home: what needs the person, then its
// repositories as cards under their projects, then the week. Only
// repositories of the workspace that the person can see are on it, and
// changes are offered only to those who may make them.
func TestWorkspaceHome(t *testing.T) {
	t.Parallel()
	home := func(t *testing.T, role string, projects bool, repos ...string) string {
		t.Helper()
		o, fp := projectsPageSite(t)
		if !projects {
			fp.projects, fp.in = map[string]store.Project{}, ""
		}
		o.role(role, http.StatusOK)
		o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return repos, nil }
		now := time.Now()
		var needs []orgNeed
		for i := range 5 {
			needs = append(needs, orgNeed{Text: "acme/app: look at " + strconv.Itoa(i), Link: "/r/acme/app/today"})
		}
		o.app.orgLast.put("acme/app", orgRow{Name: "acme/app", Link: "/r/acme/app", Going: goingOK, hasData: true, needs: 5, agents: 2}, needs, now)
		o.app.orgLast.put("acme/web", orgRow{Name: "acme/web", Link: "/r/acme/web", Going: goingRed, Tone: toneRed, hasData: true, red: true, needs: 1, setupTodo: 3}, []orgNeed{{Text: "acme/web: tests are failing on main", Link: "/r/acme/web", red: true}}, now)
		o.app.orgLast.put("acme/api", orgRow{Name: "acme/api", Link: "/r/acme/api", Going: goingOK, hasData: true}, nil, now)
		code, page := o.get("/w/acme")
		if code != http.StatusOK {
			t.Fatalf("GET /w/acme: %d", code)
		}
		return mainOf(page) // the menus list every repository and project
	}
	all := []string{"acme/app", "acme/web", "acme/api", "other/secret"}

	page := home(t, acmeAdmin, true, all...)
	wantIn(t, "home", page, "3 repositories. 6 things need you.",
		`<a href="/w/acme/p/`+apiProjectID+`">Mobile app</a></h2>`, `>Other repositories</h2>`,
		"5 need you", "2 agents working.", "Tests failing on main", "All good", "3 more", `id="feature-group"`, `id="feature-newws"`,
		`class="button primary ui-act" href="/w/acme/people?open=people">Invite people</a>`)
	wantNotIn(t, "home", page, "secret", "Client X", "Rules for every repository")
	// Each repository's row has a Setup button that says what is left and
	// opens its Setup beside the list, without leaving Home.
	wantIn(t, "setup buttons", page, ">Setup: 3 left</a>", `href="/r/acme/web/setup?open=setup"`, `hx-get="/r/acme/web/panel/setup" hx-target="#panel"`, ">Setup: done</a>", `aria-label="Setup: 3 left, acme/web"`)
	if n := strings.Count(page, `class="has-act"`); n != 3 {
		t.Errorf("%d rows with a Setup button, want 3", n)
	}
	if n := strings.Count(page, `class="button primary`); n != 1 {
		t.Errorf("%d filled buttons, want 1", n)
	}
	if project, rest := strings.Index(page, "Mobile app</a></h2>"), strings.Index(page, "Other repositories</h2>"); project > rest {
		t.Error("projects come after the repositories in none")
	}

	// With no project it says they exist, to someone who can make one.
	const nudge = "For things your team follows together."
	page = home(t, acmeAdmin, false, all...)
	wantIn(t, "no group", page, nudge, `>Repositories</h2>`)
	wantIn(t, "no group's row", featureRow(t, page, "group"), "None")
	page = home(t, acmeMember, false, all...)
	wantIn(t, "a member", page, "3 repositories.", nudge)
	wantNotIn(t, "a member", page, "Invite people")
}

// #233: a repository's merged number and usual time on its workspace's Home
// are Today's for the same week (stats.Headline).
func TestWorkspaceHomeWeekMatchesToday(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	f := newFakeStats()
	for _, repo := range []string{"acme/app", "acme/web"} {
		f.days = append(f.days, store.StatsDay{Repo: repo, Day: now.Add(-24 * time.Hour), TasksTaken: 1})
	}
	pull := func(repo string, n int, ago time.Duration, outcome string) {
		f.pulls = append(f.pulls, store.StatsPull{Repo: repo, PR: n, Opened: now.Add(-ago - 2*time.Hour), Ended: now.Add(-ago), Outcome: outcome})
	}
	for i := range 6 {
		pull("acme/app", i, time.Duration(30+i)*time.Hour, stats.OutcomeMerged)
	}
	pull("acme/app", 50, 40*time.Hour, stats.OutcomeClosed)
	pull("acme/app", 51, 9*24*time.Hour, stats.OutcomeMerged) // the week before
	pull("acme/web", 60, 5*time.Hour, stats.OutcomeMerged)
	app.Usage = f

	ctx := context.Background()
	w := workspaceWeekOf(ctx, app, []string{"acme/app", "acme/web"})
	for repo, want := range map[string]int{"acme/app": 6, "acme/web": 1} {
		h, ok := app.headlineFor(ctx, repo, now)
		if !ok || h.This.Merged != want || w.repos[repo].merged != h.This.Merged {
			t.Errorf("%s: %d merged here, Today counts %d, want %d", repo, w.repos[repo].merged, h.This.Merged, want)
		}
		days := 0.0
		for _, n := range w.repos[repo].days {
			days += n
		}
		if int(days) != want {
			t.Errorf("%s: the days add up to %v, want %d", repo, days, want)
		}
	}
	if len(w.tiles) < 2 || w.tiles[0].Num != "7" || w.tiles[1].Num != "2 h" {
		t.Errorf("tiles: %+v", w.tiles)
	}
	if w := workspaceWeekOf(ctx, app, nil); len(w.tiles) > 0 && w.tiles[0].Num != "0" {
		t.Errorf("no repository: %+v", w.tiles)
	}
}
