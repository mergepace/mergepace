package web

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

// The app bar (docs/design/app, "Getting around"): a repository's tabs in
// the order of repoTabs, with the Report last; Work is the board (#191).
func TestAppBarTabsInOrder(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/tasks")
	nav := between(body, `<nav aria-label="Repository">`, `</nav>`)
	order := []string{`href="/r/acme/app/today"`, `href="/r/acme/app/tasks" aria-current="page">Work</a>`, `href="/r/acme/app/agents"`, `href="/r/acme/app/knowledge"`, `href="/r/acme/app/merging"`, `href="/r/acme/app/report"`}
	at := 0
	for _, w := range order {
		i := strings.Index(nav[at:], w)
		if i < 0 {
			t.Fatalf("tabs: %s missing or out of order:\n%s", w, nav)
		}
		at += i + len(w)
	}
	if !strings.Contains(body, `<header class="top appbar"`) {
		t.Error("the header isn't the app bar")
	}
}

// The "N need you" pill counts the one Needs-you set and is hidden at 0;
// notifications stay one click away in the account menu.
func TestNeedsPill(t *testing.T) {
	t.Parallel()
	two := renderPart(t, "bell", pageData{Head: header{Bell: &bell{Open: 2, Unread: 5}}})
	wantAll(t, two, `<a id="bell" class="needs-pill" href="/needs" aria-label="2 need you in all your repositories: open the list" title="In all your repositories">2 need you</a>`)
	none := renderPart(t, "bell", pageData{Head: header{Bell: &bell{Open: 0, Unread: 3}}})
	if strings.Contains(none, "need you") || strings.Contains(none, "needs you") || !strings.Contains(none, `id="bell"`) || !strings.Contains(none, "hidden") {
		t.Errorf("at 0 the pill hides but keeps its place for live updates: %q", none)
	}
	if strings.Contains(two+none, "🔔") {
		t.Error("the app bar uses no emoji")
	}
	b := renderPart(t, "layout.html", pageData{Title: "x", User: "octo", Head: header{Who: "octo", Bell: &bell{}}})
	if !strings.Contains(between(b, `id="account-menu"`, `</ul>`), `href="/needs"`) {
		t.Error("the account menu has no Needs you link")
	}
}

// The app bar is pine in both themes, and on phones the tabs sit in a bar at
// the bottom: a repository's and a workspace's alike (docs/design/lean).
func TestAppBarStyles(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	if strings.Contains(css, ".appbar :focus-visible") {
		t.Error("the bar's focus colour must not reach its menus or the phone tab bar (go-bright on white is 2.3:1)")
	}
	for _, want := range []string{
		`.appbar { background: var(--pine); color: var(--on-pine);`,
		`.appbar nav:is([aria-label="Repository"], [aria-label="Workspace"]) a[aria-current="page"] { background: var(--paper); color: var(--pine);`,
		`@media (max-width: 599px) { .appbar > nav:is([aria-label="Repository"], [aria-label="Workspace"]) { position: fixed; bottom: 0;`,
		// Menus that open from the bar keep the page's colours and focus ring.
		`.appbar .menu { color: var(--fg); }`,
		`.appbar > :focus-visible, .appbar > .crumbs a:focus-visible, .appbar > .menu-wrap > .menu-button:focus-visible, .appbar > nav:is([aria-label="Repository"], [aria-label="Workspace"]) a:focus-visible { outline-color: var(--go-bright); }`,
		`.needs-pill { display: inline-flex; align-items: center; min-height: 44px;`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// #260: the pill never makes a page wait on the git host. With the
// person's list saved and the host never answering, a signed-in page shows
// its app bar and the pill at once; the pill counts nothing from a list
// this copy hasn't confirmed (fail closed, as Home shows names only), and
// counts the Needs-you set once the read confirms the list.
func TestNeedsPillDoesNotWaitOnHost(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	app.Notify = notify.NewMemory()
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, at); err != nil {
		t.Fatal(err)
	}
	app.orgLast.put("acme/app", orgRow{hasData: true}, []orgNeed{{Text: "Review #3"}}, time.Now())
	app.orgLast.put("acme/web", orgRow{hasData: true}, []orgNeed{{Text: "Review #4"}}, time.Now())

	code, body := fetch(t, c, srv.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("Home = %d\n%.800s", code, body)
	}
	wantAll(t, body, `<header class="top appbar"`, `<a id="bell" class="needs-pill" href="/needs" hidden></a>`)

	// The read confirms the list: the next page counts from it.
	answer()
	held.repos = []string{"acme/app", "acme/web"}
	close(held.release)
	settleBackground(t, app)
	_, body = fetch(t, c, srv.URL+"/")
	wantAll(t, body, `aria-label="2 need you in all your repositories: open the list" title="In all your repositories">2 need you</a>`)
}

// #260: with nothing saved for the person the page still shows its app bar
// and the pill (empty) at once while the git host never answers.
func TestNeedsPillWithNoSavedListDoesNotWait(t *testing.T) {
	t.Parallel()
	srv, app, c, _, _, _ := homeFastSite(t, &memRepoLists{}, &MemoryPageSnaps{})
	app.Notify = notify.NewMemory()
	code, body := fetch(t, c, srv.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("Home = %d\n%.800s", code, body)
	}
	wantAll(t, body, `<header class="top appbar"`, `<a id="bell" class="needs-pill" href="/needs" hidden></a>`)
}
