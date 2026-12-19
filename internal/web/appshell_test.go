package web

import (
	"os"
	"strings"
	"testing"
)

// The app bar (docs/design/app, "Getting around"): Today · Work · Team ·
// Rules, in that order; Work is the task list until the board lands (#191).
func TestAppBarTabsInOrder(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/tasks")
	nav := between(body, `<nav aria-label="Repository">`, `</nav>`)
	order := []string{`href="/r/acme/app/today"`, `href="/r/acme/app/tasks" aria-current="page">Work</a>`, `href="/r/acme/app/team"`, `href="/r/acme/app/rules"`}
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
	wantAll(t, two, `<a id="bell" class="needs-pill" href="/notifications" aria-label="2 things need you: open the list">2 need you</a>`)
	none := renderPart(t, "bell", pageData{Head: header{Bell: &bell{Open: 0, Unread: 3}}})
	if strings.Contains(none, "need you") || strings.Contains(none, "needs you") || !strings.Contains(none, `id="bell"`) || !strings.Contains(none, "hidden") {
		t.Errorf("at 0 the pill hides but keeps its place for live updates: %q", none)
	}
	if strings.Contains(two+none, "🔔") {
		t.Error("the app bar uses no emoji")
	}
	b := renderPart(t, "layout.html", pageData{Title: "x", User: "octo", Head: header{Who: "octo", Bell: &bell{}}})
	if !strings.Contains(between(b, `id="account-menu"`, `</ul>`), `href="/notifications"`) {
		t.Error("the account menu has no Notifications link")
	}
}

// The app bar is pine in both themes, and on phones the tabs sit in a bar at
// the bottom.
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
		`.appbar nav[aria-label="Repository"] a[aria-current="page"] { background: var(--paper); color: var(--pine);`,
		`@media (max-width: 599px) { .appbar > nav[aria-label="Repository"] { position: fixed; bottom: 0;`,
		// Menus that open from the bar keep the page's colours and focus ring.
		`.appbar .menu { color: var(--fg); }`,
		`.appbar > :focus-visible, .appbar > .crumbs a:focus-visible, .appbar > .menu-wrap > .menu-button:focus-visible, .appbar > nav[aria-label="Repository"] a:focus-visible { outline-color: var(--go-bright); }`,
		`.needs-pill { display: inline-flex; align-items: center; min-height: 44px;`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}
