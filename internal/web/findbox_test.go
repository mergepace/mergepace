package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// findSite is peopleSite with two workspaces: owner and ana open acme/app,
// owner alone acme/vault, and cat only zeta/lab. Each repository has a task
// and a pull request in its cards, and ana and bob have a role at acme.
func findSite(t *testing.T) (*peopleSite, *Server) {
	t.Helper()
	var app *Server
	ps := newPeopleSite(t, func(s *Server) {
		app = s
		s.Launch.Store = adminDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, nil, &fakeOrgList{}} // so there is an operator's page
		s.ServerAdmins = []string{"owner"}
		s.listReposFn = func(_ context.Context, r *http.Request) ([]string, error) {
			u := s.Auth.Current(r)
			if u == nil {
				return nil, nil
			}
			return map[string][]string{"owner": {"acme/app", "acme/vault"}, "ana": {"acme/app"}, "cat": {"zeta/lab"}}[u.Login], nil
		}
	})
	for login, role := range map[string]string{"ana": "admin", "bob": "member"} {
		if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {login}, "role": {role}}); code != http.StatusOK {
			t.Fatalf("grant %s: %d %s", login, code, body)
		}
	}
	for i, repo := range []string{"acme/app", "acme/vault", "zeta/lab"} {
		_, name, _ := strings.Cut(repo, "/")
		n := 40 + i
		seedCards(app, liveData{Repo: repo, Queue: []route.Queued{{Ref: "#" + string(rune('1'+i)), Title: "Teapot task of " + name}},
			Over: overview{Pulls: []overviewPull{{Number: n, Title: "Teapot change of " + name}}}})
	}
	return ps, app
}

// found is what the box's part answers login for q, on a page about in.
func (ps *peopleSite) found(login, q, in string) string {
	ps.t.Helper()
	r, err := http.NewRequest(http.MethodGet, ps.site.URL+"/find?"+url.Values{"q": {q}, "in": {in}}.Encode(), nil)
	if err != nil {
		ps.t.Fatal(err)
	}
	r.Header.Set("HX-Request", "true")
	resp, err := ps.browsers[login].Do(r)
	if err != nil {
		ps.t.Fatal(err)
	}
	return resp.Status + "\n" + readAll(ps.t, resp)
}

// One person never finds another's repository, task, pull request or person,
// in the box or on the page without script, whatever the address says.
func TestFindShowsOnlyWhatYouMaySee(t *testing.T) {
	t.Parallel()
	ps, _ := findSite(t)
	for _, tc := range []struct {
		login    string
		see, not []string
	}{
		{"owner", []string{"Teapot task of app", "Teapot change of app", "Teapot task of vault", "Teapot change of vault"}, []string{"zeta", "of lab"}},
		{"ana", []string{"Teapot task of app", "Teapot change of app"}, []string{"of vault", "zeta", "of lab"}},
		{"cat", []string{"Teapot task of lab", "Teapot change of lab"}, []string{"/r/acme", "of app", "of vault"}},
	} {
		for _, in := range []string{"", "acme/app", "acme/vault", "zeta/lab"} {
			box := ps.found(tc.login, "teapot", in)
			mustHave(t, tc.login+" in "+in, box, tc.see...)
			mustNot(t, tc.login+" in "+in, box, tc.not...)
			code, page := ps.page(tc.login, "GET", "/find?q=teapot&in="+url.QueryEscape(in), nil)
			if code != http.StatusOK {
				t.Fatalf("%s: the page answers %d", tc.login, code)
			}
			mustHave(t, tc.login+"'s page", page, tc.see...)
			mustNot(t, tc.login+"'s page", page, tc.not...)
		}
	}
	// Repositories and workspaces, by name and with nothing typed.
	for _, q := range []string{"", "vault", "acme", "zeta", "lab"} {
		_, page := ps.page("cat", "GET", "/find?q="+q, nil)
		mustNot(t, "cat, "+q, page, `href="/r/acme`, `href="/w/acme`)
		_, page = ps.page("ana", "GET", "/find?q="+q, nil)
		mustNot(t, "ana, "+q, page, `href="/r/acme/vault`, `href="/r/zeta`, `href="/w/zeta`)
	}
	_, page := ps.page("owner", "GET", "/find?q=vault", nil)
	mustHave(t, "owner", page, `href="/r/acme/vault"`)

	// People: those on the People page, for who may open it.
	for _, login := range []string{"owner", "ana"} {
		mustHave(t, login+" looks for bob", ps.found(login, "bob", ""), `href="/w/acme/people"`, "Member · ")
	}
	mustNot(t, "cat looks for bob", ps.found("cat", "bob", "acme/app"), "/people", "Member")

	// A feature whose page they can't open: the operator's.
	for _, login := range []string{"ana", "cat"} {
		mustNot(t, login+" looks for the operator's log", ps.found(login, "operator log", ""), `href="/admin`)
	}
	mustHave(t, "the operator", ps.found("owner", "operator log", ""), `href="/admin/log"`)
	// Features open where the person is, never in a repository they can't.
	mustHave(t, "ana, budget", ps.found("ana", "budget", "acme/vault"), "open=budget", "· acme/app")
	mustNot(t, "ana, budget", ps.found("ana", "budget", "acme/vault"), "vault")
	mustHave(t, "owner, budget", ps.found("owner", "budget", "acme/vault"), `href="/r/acme/vault/`, "open=budget")
	mustHave(t, "ana, invite", ps.found("ana", "invite", ""), `href="/w/acme/people?open=people"`)
}

// Access lost since the list was read counts at once.
func TestFindForgetsALostRepository(t *testing.T) {
	t.Parallel()
	ps, app := findSite(t)
	mustHave(t, "before", ps.found("owner", "teapot", ""), "of vault")
	r := asPeople(ps, "owner")
	app.noteAccess(r, map[string]bool{"acme/vault": false}, true, app.Now().Add(time.Hour)) // after any read of the list
	got := ps.found("owner", "teapot", "acme/vault")
	mustNot(t, "after", got, "of vault", "/r/acme/vault")
	mustHave(t, "after", got, "of app")
}

func asPeople(ps *peopleSite, login string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, ps.site.URL+"/", nil)
	for _, k := range ps.browsers[login].Jar.Cookies(r.URL) {
		r.AddCookie(k)
	}
	return r
}

// A search reads what is kept: no call leaves for the code host.
func TestFindNeverCallsTheHost(t *testing.T) {
	t.Parallel()
	ps, app := findSite(t)
	ps.found("ana", "teapot", "") // the person's list is known now
	settleBackground(t, app)
	var calls atomic.Int64
	app.GitHub.HTTP.Transport = countingTransport{app.GitHub.HTTP.Transport, &calls}
	app.App.HTTP.Transport = countingTransport{app.App.HTTP.Transport, &calls}
	mustHave(t, "teapot", ps.found("ana", "teapot", "acme/app"), "of app")
	mustHave(t, "bob", ps.found("ana", "bob", "acme/app"), "Member")
	mustHave(t, "budget", ps.found("ana", "budget", "acme/app"), "open=budget")
	if n := calls.Load(); n != 0 {
		t.Errorf("searching made %d calls to the code host, want none", n)
	}
}

// Nothing found says so, with one thing to try; and what is typed stays text.
func TestFindNothingFits(t *testing.T) {
	t.Parallel()
	ps, _ := findSite(t)
	mustHave(t, "xyzzy", ps.found("ana", "xyzzy", ""), "Nothing fits “xyzzy”. Try one word", "data-find-none")
	_, page := ps.page("ana", "GET", "/find?q=xyzzy", nil)
	mustHave(t, "the page", page, "Nothing fits “xyzzy”. Try one word", `value="xyzzy"`)
	mustNot(t, "markup", ps.found("ana", `<b x="1">`, ""), "<b x")
	if got := ps.found("ana", strings.Repeat("teapot ", 2000), ""); !strings.HasPrefix(got, "200") {
		t.Errorf("a long text answers %.40q", got)
	}
	if got := ps.found("ana", " ", ""); strings.Contains(got, "menuitem") || strings.Contains(got, "Nothing fits") {
		t.Errorf("nothing typed answers\n%s", got)
	}
}

// With nothing typed the box and the page list where to go: repositories,
// the workspace and the Report.
func TestFindListsPlacesFirst(t *testing.T) {
	t.Parallel()
	ps, _ := findSite(t)
	_, page := ps.page("owner", "GET", "/find", nil)
	mustHave(t, "the page", page, `href="/r/acme/app"`, `href="/r/acme/vault"`, `href="/w/acme"`, `/report"`, `<form action="/find" method="get"`)

	srv := appServer(t, "mergepace-x")
	_, today := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	menu := between(today, `id="repo-menu"`, `data-find-rest`)
	mustHave(t, "the box", menu, `href="/w/acme"`, `href="/r/acme/other"`, `href="/r/acme/app/report" data-name="report"`,
		`hx-get="/find"`, `<form action="/find" method="get"`, `name="in" value="acme/app"`)
	mustHave(t, "without script", today, `<noscript><a class="help-link" href="/find?in=acme%2fapp">Find</a></noscript>`)
}

// Everybody's own results are bounded.
func TestFindIsBounded(t *testing.T) {
	t.Parallel()
	ps, app := findSite(t)
	d := liveData{Repo: "acme/app"}
	for i := range 300 {
		d.Queue = append(d.Queue, route.Queued{Ref: "T-" + strings.Repeat("1", i%7+1) + string(rune('a'+i%26)), Title: "Teapot"})
	}
	seedCards(app, d)
	if n := strings.Count(ps.found("ana", "teapot", ""), `role="menuitem"`); n != 8 {
		t.Errorf("%d results, want 8", n)
	}
}

// TestFindBrowser uses the box in a real browser (e2e/find.mjs): typing, the
// keyboard, a phone, light and dark, no answer, and no script. It runs only
// with MERGEPACE_E2E=1 (e2e/README.md).
func TestFindBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	ps, _ := findSite(t)
	runE2E(t, "find.mjs", "E2E_BASE="+ps.site.URL, "E2E_COOKIE="+cookieLine(ps.site.URL, ps.browsers["owner"]))
}
