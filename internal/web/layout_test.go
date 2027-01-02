package web

import (
	"context"
	"crypto/rsa"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// appAt is a GitHub App whose API address is base (as a server sets it,
// e.g. https://api.github.com or an Enterprise server's /api/v3), with
// every call sent to fake instead, the base's path taken off. Pages then
// link to base's web address, as they would on that host.
func appAt(t *testing.T, base string, fake *httptest.Server, key *rsa.PrivateKey) *ghapp.App {
	t.Helper()
	b, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	f, err := url.Parse(fake.URL)
	if err != nil {
		t.Fatal(err)
	}
	app := ghapp.New(1, key, base)
	app.HTTP = &http.Client{Transport: toFake{fake: f, prefix: strings.TrimRight(b.Path, "/"), next: fake.Client().Transport}}
	return app
}

// toFake sends each request to fake, its path without prefix.
type toFake struct {
	fake   *url.URL
	prefix string
	next   http.RoundTripper
}

func (tf toFake) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = tf.fake.Scheme, tf.fake.Host, ""
	r.URL.Path = strings.TrimPrefix(r.URL.Path, tf.prefix)
	r.URL.RawPath = ""
	return tf.next.RoundTrip(r)
}

func appServer(t *testing.T, slug string) *httptest.Server {
	t.Helper()
	return appServerAt(t, slug, "https://api.github.com")
}

// appServerAt is appServer with the GitHub App's API address at base.
func appServerAt(t *testing.T, slug, base string) *httptest.Server {
	t.Helper()
	return newWebTest(t, withAppAt(t, slug, base)).Srv
}

func has(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("page is missing %q", w)
		}
	}
}

func lacks(t *testing.T, body string, not ...string) {
	t.Helper()
	for _, w := range not {
		if strings.Contains(body, w) {
			t.Errorf("page should not contain %q", w)
		}
	}
}

func TestHeaderOnRepositoryPageAndHome(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "mergepace-x")
	_, repo := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, repo,
		`<a class="skip" href="#main">Skip to content</a>`,
		`<main id="main"`,
		`<a class="brand" href="/"><img src="`+embeddedStatic().URL("favicon.svg")+`" alt="" width="24" height="24"><span class="brand-name">Mergepace</span></a>`,
		`aria-label="acme/app. Change repository"`,
		`aria-expanded="false"`,
		`aria-label="Find a setting, task or person"`,
		`href="/r/acme/other"`,
		`aria-current="page"><span class="menu-name">✓ app</span></a>`,
		`<a href="/">All repositories</a>`,
		`+ Add a repository on GitHub ↗`,
		`href="https://github.com/apps/mergepace-x/installations/new"`,
		`Not in the list? Mergepace isn't installed on it, or your GitHub account can't see it.`)
	lacks(t, repo, "Add an agent</a>", `class="foot"`, "Setup (1)", "All good")

	_, home := get(t, srv.Client(), srv.URL+"/")
	has(t, home, `<a class="brand" href="/"><img src="`+embeddedStatic().URL("favicon.svg")+`" alt="" width="24" height="24"><span class="brand-name">Mergepace</span></a>`, `<a class="skip"`, `<main id="main"`)
	lacks(t, home, "or change repository")
}

// #1037: on GitHub Enterprise Server the install link and the App's
// settings link go to the server's own web address, never github.com.
func TestHeaderLinksOnEnterprise(t *testing.T) {
	t.Parallel()

	srv := appServerAt(t, "mergepace-x", "https://ghe.example.com/api/v3")
	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, body,
		`+ Add a repository on GitHub ↗`,
		`href="https://ghe.example.com/apps/mergepace-x/installations/new"`)
	lacks(t, body, "https://github.com/apps/")
}

// #1037: the account menu's "GitHub app settings" link is on the code
// host's web address: github.com without the App or with github.com's
// API, the Enterprise server's own address otherwise.
func TestAppSettingsLinkFollowsHost(t *testing.T) {
	t.Parallel()

	for base, want := range map[string]string{
		"":                               "https://github.com/settings/installations",
		"https://api.github.com":         "https://github.com/settings/installations",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/settings/installations",
	} {
		s := &Server{Log: slog.New(slog.DiscardHandler)}
		if base != "" {
			s.App = ghapp.New(1, nil, base)
		}
		if got := s.headerFor(httptest.NewRequest(http.MethodGet, "/", nil)).SettingsURL; got != want {
			t.Errorf("API at %q: settings link %q, want %q", base, got, want)
		}
	}
}

func TestInstallLinkNeedsSlug(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "")
	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, body, `<a href="/">All repositories</a>`)
	lacks(t, body, "Add a repository on GitHub", "/installations/new")
}

func TestAccountMenuWithGitHubSignIn(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	_, body := get(t, c, site.URL+"/r/acme/app/today")
	has(t, body,
		`aria-label="Account: octo"`,
		`>O</button>`,
		`Signed in with GitHub`,
		`GitHub app settings ↗`,
		`role="menuitem" href="/docs/concepts#tasks">Help</a>`,
		`role="menuitem" href="/docs/whats-new">What's new</a>`,
		`<form method="post" action="/logout">`,
		`Sign out`)
}

func TestAccountMenuWithPassword(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	c := noFollow()
	resp, _ := typePassword(t, c, srv, "pw", "")
	if pwCookie(resp) == nil {
		t.Fatal("password sign-in gave no session")
	}
	_, body := get(t, c, srv.URL+"/r/acme/app/today")
	has(t, body, `aria-label="Account: Signed in"`, `With this server&#39;s password`, `GitHub app settings ↗`, `href="/docs/concepts#tasks">Help</a>`, `action="/logout"`)
}

// The repository menu shows in password mode too.
func TestRepositoryMenuWithPassword(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	c := noFollow()
	typePassword(t, c, srv, "pw", "")
	_, body := get(t, c, srv.URL+"/r/acme/app/today")
	has(t, body, `aria-label="acme/app. Change repository"`, `aria-label="Find a setting, task or person"`)
}

// Pages ask GitHub for the app's name once, not on every visit.
func TestSlugAskedOnlyOnRepositoryPages(t *testing.T) {
	t.Parallel()

	var asked atomic.Int32
	inner := githubtest.AppHost(t, "mergepace-x")
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			asked.Add(1)
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	srv := newWebTest(t, withAppHost(t, host)).Srv
	get(t, srv.Client(), srv.URL+"/")
	// All repositories has "+ Add a repository", so it asks once; the
	// repository page then reuses the answer.
	if n := asked.Load(); n > 1 {
		t.Errorf("home page asked for the slug %d times, want at most 1", n)
	}
	get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	if n := asked.Load(); n != 1 {
		t.Errorf("repository page asked for the slug %d times, want 1", n)
	}
}

func TestNoAccountButtonWithoutSignIn(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	lacks(t, body, "Account:", `action="/logout"`)
	has(t, body, `<main id="main"`)
}

// The session-ended box is in the page and app.js listens for the error.
func TestSessionEndedBox(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	_, body := get(t, srv.Client(), srv.URL+"/")
	has(t, body, `id="session-alert"`, `role="alert"`)
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), `htmx:responseError`, `session-alert`, `Escape`, `aria-expanded`)
}

// The top bar stays one row: the repository button can shrink to its name,
// and Help and Report a problem are in the account menu (#2772), at the same
// place on every page (#1586).
func TestTopBarStaysOneRow(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	for path, help := range map[string]string{"/needs": "/docs/how-to/get-told-on-github", "/settings": "/docs/how-to/settings", "/r/acme/app/today": "/docs/concepts#tasks", "/r/acme/app/merging": ""} {
		_, body := get(t, c, site.URL+path)
		bar, menu, ok := strings.Cut(body[:strings.Index(body, "</header>")], `<ul role="menu" aria-label="Account">`)
		if !ok || strings.Contains(bar, ">Help</a>") || strings.Contains(bar, ">Report a problem</a>") {
			t.Errorf("%s: Help isn't only in the account menu:\n%s", path, bar)
		}
		has(t, menu, `<li role="none"><a role="menuitem" href="`+help, `">Help</a></li>`)
	}
	_, body := get(t, c, site.URL+"/r/acme/app/today")
	has(t, body, `title="acme/app"><span class="repo-name">app</span>`, `aria-label="acme/app. Change repository"`)

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css),
		`flex-wrap: nowrap; }`,
		`text-overflow: ellipsis`)
}

// Keyboard: the new menu items are plain links in the account menu's list, so
// opening the menu (app.js focuses the first link) and Tab reach Help and
// Report a problem; the menu code needs no change. (No browser runs in Go
// tests; this checks the markup the keyboard path relies on.)
func TestAccountMenuHelpReachableByKeyboard(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	_, body := get(t, c, site.URL+"/r/acme/app/today")
	i := strings.Index(body, `id="account-menu"`)
	if i < 0 {
		t.Fatal("no account menu")
	}
	menu := body[i:]
	if end := strings.Index(menu, "</ul>"); end > 0 {
		menu = menu[:end]
	}
	has(t, menu, `role="menuitem" href="/docs/concepts#tasks">Help</a>`)
	lacks(t, menu, `tabindex="-1"`)
}

// Without an account menu Help stays in the bar at every width.
func TestHelpStaysInBarWithoutAccountMenu(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "")
	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, body, `class="help-link"`, ">Help</a>")
}

// No reloads (#2978): the header's links and the repository's tabs are
// boosted (the sign-out form too, since #3106), Back loads the page again rather than
// from the browser's storage, boosted links are sent as page loads, and a
// button that posts is disabled and shown busy until its answer.
func TestTabsAndHeaderWithoutReloads(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	_, body := get(t, c, site.URL+"/r/acme/app/today")
	has(t, body,
		`<header class="top appbar" hx-boost="true">`,
		`<li role="none"><form method="post" action="/logout">`,
		`<nav aria-label="Repository">`,
		`</nav>`,
		`<meta name="htmx-config" content='{"historyCacheSize":0,"refreshOnHistoryMiss":true}'>`)
	if strings.Index(body, `<meta name="htmx-config"`) > strings.Index(body, `/static/htmx.min.js`) {
		t.Error("htmx's settings come after htmx, so it doesn't read them")
	}

	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js),
		`htmx:configRequest`, `delete d.headers["HX-Request"]`,
		`htmx:beforeSwap`, `window.location.assign`,
		`htmx:beforeSend`, `b.disabled = true`, `aria-busy`, `htmx:afterRequest`,
		`htmx:load`)
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css), `button[aria-busy="true"]`, `form.htmx-request`, `cursor: progress`)
}

// Phones (#2934): the picker keeps the short name as its label, the title
// wraps, the tab bar scrolls inside itself and the page never scrolls sideways.
func TestPhoneLayoutRules(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	_, body := get(t, c, site.URL+"/r/acme/app/today")
	has(t, body, `<span class="repo-name">app</span>`)

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css),
		`.top > .menu-wrap:has(.repo-button) { flex: 1 1 auto; min-width: 5rem; }`,
		`@media (max-width: 899px) { .crumbs, .crumbs + .menu-wrap::before { display: none; } }`,
		`.page-head h1 { min-width: 0; overflow-wrap: anywhere;`,
		`nav:is([aria-label="Repository"], [aria-label="Workspace"]) { display: flex; flex-wrap: nowrap; overflow-x: auto;`,
		`html, body { overflow-x: clip; }`)
}

// Phones (#5369): hints wrap and a row's controls stay inside the card, so
// nothing is cut off or scrolls sideways.
func TestBrakeControlsFitPhone(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css),
		`.hint { color: var(--muted); font-size: .9rem; overflow-wrap: anywhere; }`,
		`.ui-row-body details, .ui-row-body details > p { min-width: 0; max-width: 100%; }`)
}

// The repository menu says how each repository is going, in words, from the
// row All repositories kept for it, and says nothing when none is kept.
func TestMenuStatusLabels(t *testing.T) {
	t.Parallel()

	s, _, clock := pwServer(t)
	at := clock.Now()
	s.orgLast.put("acme/red", orgRow{hasData: true, red: true, needs: 3}, nil, at)
	s.orgLast.put("acme/todo", orgRow{hasData: true, needs: 9}, nil, at) // the row's own sum isn't used
	s.orgLast.put("acme/one", orgRow{hasData: true}, nil, at)
	s.orgLast.put("acme/ok", orgRow{hasData: true}, nil, at)
	s.orgLast.put("acme/blank", orgRow{}, nil, at)
	s.orgLast.put("acme/new", orgRow{hasData: true, setupUnread: true}, nil, at)
	needs := needslist.New([]needslist.Item{{ID: "a", Repo: "acme/todo"}, {ID: "b", Repo: "Acme/Todo"}, {ID: "c", Repo: "acme/one"},
		{ID: "server", Shared: true}}) // about the server, so no repository's
	for repo, want := range map[string]menuLabel{
		"acme/red":     {"Tests failing", toneRed},
		"acme/one":     {"1 needs you", toneAmber},
		"acme/todo":    {"2 need you", toneAmber},
		"acme/ok":      {"All good", toneGreen},
		"acme/blank":   {},
		"acme/new":     {goingUnread, toneGrey},
		"acme/unknown": {},
	} {
		if got := s.menuStatus(repo, &needs); got != want {
			t.Errorf("menuStatus(%q) = %+v, want %+v", repo, got, want)
		}
	}
	if got := s.menuStatus("acme/ok", nil); got != (menuLabel{}) {
		t.Errorf("while what needs the person isn't known: %+v, want no label", got)
	}
}

// The menu's links carry the label as text next to the name.
func TestRepositoryMenuShowsLabel(t *testing.T) {
	t.Parallel()

	w := newWebTest(t, withAppHost(t, githubtest.AppHost(t, "mergepace-x")))
	s, srv := w.App, w.Srv

	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, body, `<span class="menu-name">✓ app</span></a>`)
	lacks(t, body, `menu-going`)
	s.orgLast.put("acme/app", orgRow{hasData: true, red: true}, nil, s.Now())
	_, body = get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, body, `<span class="menu-name">✓ app</span><span class="menu-going red">Tests failing</span></a>`)
}

// #3323: the body's class is copied only from a swap that happens. A
// refused boosted swap (shouldSwap false) has no afterSwap, so its class
// must not wait for the next, unrelated swap.
func TestBodyClassOnlyFromSwapsThatHappen(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	i := strings.Index(s, `var c = /\bclass="([^"]*)"/i.exec(body[1]);`)
	if i < 0 {
		t.Fatal("app.js no longer copies the body's class; update this test")
	}
	start := strings.LastIndex(s[:i], `document.addEventListener("htmx:beforeSwap"`)
	if start < 0 {
		t.Fatal("the body-class copier isn't an htmx:beforeSwap listener")
	}
	listener := s[start:i]
	reset := strings.Index(listener, "next = null;")
	guard := strings.Index(listener, "!d.shouldSwap) return;")
	if reset < 0 || guard < 0 || reset > guard {
		t.Errorf("the copier must forget the last class, then skip a refused swap:\n%s", listener)
	}
	// htmx's own listeners and the error listener above decide shouldSwap
	// first, so no beforeSwap listener may come after the copier.
	if strings.Contains(s[i:], `"htmx:beforeSwap"`) {
		t.Error("a beforeSwap listener after the body-class copier could refuse the swap after the class was taken")
	}
}

// The footer sits in the content column and, on short pages, at the bottom
// of the screen (#2952).
func TestFooterInContentColumnAtBottom(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for what, re := range map[string]string{
		"the page fills the screen":    `body\s*\{[^}]*min-height:\s*100vh;[^}]*display:\s*flex;[^}]*flex-direction:\s*column`,
		"the content takes the room":   `main\s*\{[^}]*flex:\s*1 0 auto`,
		"the footer shares the column": `footer\.running\s*\{[^}]*max-width:\s*1120px;[^}]*margin:\s*0 auto`,
	} {
		if !regexp.MustCompile(re).Match(css) {
			t.Errorf("app.css: %s (%s)", what, re)
		}
	}
}

// #3219: one helper in app.js opens the folds around a link's #part, on a
// full load, an htmx load and a hash change; no page carries an inline
// script for it (the Content-Security-Policy would block it).
func TestAppJSOpensFoldsForLinks(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	for _, want := range []string{
		"function mpOpenHash()",
		"\nmpOpenHash();",
		`window.addEventListener("hashchange", mpOpenHash)`,
		`document.addEventListener("htmx:load", mpOpenHash)`,
		"d.open = true",
		"el.scrollIntoView()",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	tpls, err := filepath.Glob("templates/*.html")
	if err != nil || len(tpls) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	for _, f := range tpls {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "location.hash") {
			t.Errorf("%s has an inline script for #links; app.js does it", f)
		}
	}
}

// #4311: the stepper's hidden first button takes no room (.sr-only beats the
// 44px button minimum), and the range text has one width so the boxes line up.
func TestStepperLayoutCSS(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, want := range []string{".sr-only { min-width: 0; min-height: 0; }", ".stepper + .hint { display: inline-block; min-width: 6.5em; white-space: nowrap; }"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// On a phone the header menus (switcher and account) are anchored to the bar
// with a 16px gutter on both sides, so they never run off the screen (#5289).
func TestHeaderMenusStayOnPhoneScreen(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css),
		`.top { position: relative; }`,
		`.top .menu-wrap { position: static; }`,
		`.top .menu, .top .menu-right { left: 16px; right: 16px; width: auto; }`)
}

// #5677: on a repository's page the account menu's "GitHub app settings"
// opens this repository's installation: the organization's page for an
// organization install, the personal one for a personal install, and the
// plain list when the installation isn't known.
func TestAppSettingsLinkOpensTheInstallation(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct{ reply, want string }{
		"organization": {`{"id":7,"permissions":{},"html_url":"https://ghe.example.com/organizations/acme/settings/installations/7"}`,
			"https://ghe.example.com/organizations/acme/settings/installations/7"},
		"personal": {`{"id":8,"permissions":{},"html_url":"https://ghe.example.com/settings/installations/8"}`,
			"https://ghe.example.com/settings/installations/8"},
		"missing id": {`{"id":0}`, "SELF/settings/installations"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v3/repos/acme/app/installation" {
					w.Write([]byte(c.reply))
					return
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(ghe.Close)
			s := &Server{Log: slog.New(slog.DiscardHandler), App: ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3")}
			req := httptest.NewRequest(http.MethodGet, "/r/acme/app/today", nil)
			req.SetPathValue("owner", "acme")
			req.SetPathValue("name", "app")
			got := s.page(req, pageData{Repos: []string{}}).Head.SettingsURL
			want := strings.ReplaceAll(c.want, "SELF", "http://"+strings.TrimPrefix(ghe.URL, "http://"))
			if got != want {
				t.Errorf("settings link %q, want %q", got, want)
			}
		})
	}
}

// #4135: the tabs sit in the top bar, the page's H1 is the tab's name, the
// picked tab is the current one, and Open on GitHub, Help and Report a
// problem are in the account menu, not the bar.
func TestHeaderTabsInTopBar(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c, _ := signIn(t, site, "good")
	_, body := get(t, c, site.URL+"/r/acme/app/agents")
	top := body[:strings.Index(body, "</header>")]
	has(t, top,
		`<nav aria-label="Repository">`,
		`<a href="/r/acme/app/agents" aria-current="page">Agents</a>`,
		`<a href="/r/acme/app/today" >Today</a>`,
		`<a role="menuitem" href="https://github.com/acme/app" rel="noopener noreferrer">Open on GitHub ↗</a>`)
	lacks(t, top, `class="help-link" href="/docs`)
	has(t, body[strings.Index(body, "</header>"):], `<h1>Agents</h1>`)
	lacks(t, body[strings.Index(body, "</header>"):], `<h1>acme/app</h1>`)
}

// Phones (#4139): Today's status card, the rows on Today and Team and the
// Rules cards wrap and stack, so nothing is wider than 375 px.
func TestTodayTeamRulesFitPhone(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	// The rules must sit inside the phone media query, or they would also
	// change wide screens.
	i := strings.Index(string(css), "@media (max-width: 640px) {\n  .sc-actions")
	phone := string(css)[max(i, 0):]
	if i < 0 {
		t.Fatal("app.css has no phone block for Today, Team and Rules")
	}
	has(t, phone,
		`.sc-actions { flex-direction: column; align-items: stretch; }`,
		`.sc-actions .ui-act, .sc-actions .ui-act button { width: 100%; justify-content: center; }`,
		`.pill, .going, .status, .ui-pill, ul.rows .when, ol.rows .when { white-space: normal; }`,
		`ul.rows .who, ol.rows .who, ul.rows .what, ol.rows .what { min-width: 0; flex: 1 1 100%; overflow-wrap: anywhere; }`,
		`.choices { grid-template-columns: 1fr; }`,
		`fieldset { min-width: 0; max-width: 100%; }`)
}

// Phones (#5663): Rules and Team boxes are at least 24 px with the label as
// the tap target, long labels wrap, and Today's card wraps up to 640 px.
func TestPhoneTapTargetsAndWrap(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(css), "Phones (#5663)")
	if i < 0 {
		t.Fatal("app.css has no phone tap-target block")
	}
	has(t, string(css)[i:],
		`@media (max-width: 599px) {`,
		`:where(label:has(> input[type="checkbox"]), label:has(> input[type="radio"])) { display: flex;`,
		`min-height: 44px;`,
		`overflow-wrap: anywhere;`,
		`width: 24px; height: 24px;`)
}

// Dark theme (#4140): every text colour in both themes reads at 4.5:1 on the
// surface it sits on, and borders and pill outlines at 3:1.
func TestThemeContrast(t *testing.T) {
	t.Parallel()

	// The colours live in palette.css (shared with the website) and tokens.css.
	pal, err := os.ReadFile("static/palette.css")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("static/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	block := func(start string) map[string]string {
		i := strings.Index(css, start)
		if i < 0 {
			t.Fatalf("tokens.css has no %q", start)
		}
		j := strings.Index(css[i:], "}")
		vars := map[string]string{}
		for _, m := range regexp.MustCompile(`--([a-z-]+): (#[0-9a-fA-F]{6})`).FindAllStringSubmatch(css[i:i+j], -1) {
			vars[m[1]] = m[2]
		}
		return vars
	}
	light := block(":root {")
	dark := block("@media (prefers-color-scheme: dark) {")
	for _, m := range regexp.MustCompile(`--([a-z-]+): (#[0-9a-fA-F]{6})`).FindAllStringSubmatch(string(pal), -1) {
		if _, ok := light[m[1]]; !ok {
			light[m[1]] = m[2]
		}
	}
	lum := func(hex string) float64 {
		var c [3]float64
		for k := range c {
			var v int
			for _, d := range hex[1+2*k : 3+2*k] {
				v = v*16 + strings.IndexRune("0123456789abcdef", d|0x20)
			}
			x := float64(v) / 255
			if x <= 0.03928 {
				c[k] = x / 12.92
			} else {
				c[k] = math.Pow((x+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
	}
	ratio := func(a, b string) float64 {
		x, y := lum(a), lum(b)
		if x < y {
			x, y = y, x
		}
		return (x + 0.05) / (y + 0.05)
	}
	text := [][2]string{
		{"fg", "bg"}, {"fg", "card"}, {"muted", "bg"}, {"muted", "card"}, {"muted", "neutral-bg"},
		{"accent", "bg"}, {"accent", "card"}, {"accent-fg", "accent"},
		{"bad", "bad-bg"}, {"warn", "warn-bg"}, {"ok", "ok-bg"}, {"neutral", "neutral-bg"},
		{"bad", "card"}, {"warn", "card"}, {"ok", "card"}, {"good", "card"}, {"fg", "ok-bg"}, {"fg", "good-bg"},
	}
	edges := [][2]string{{"ctl", "bg"}, {"ctl", "card"}}
	for name, v := range map[string]map[string]string{"light": light, "dark": dark} {
		get := func(k string) string {
			if c, ok := v[k]; ok {
				return c
			}
			return light[k] // a dark set only names what differs
		}
		for _, p := range text {
			if r := ratio(get(p[0]), get(p[1])); r < 4.5 {
				t.Errorf("%s: %s on %s is %.2f:1, want 4.5:1", name, p[0], p[1], r)
			}
		}
		for _, p := range edges {
			if r := ratio(get(p[0]), get(p[1])); r < 3 {
				t.Errorf("%s: %s on %s is %.2f:1, want 3:1", name, p[0], p[1], r)
			}
		}
	}
	has(t, css, `--pill-line: color-mix(in srgb, currentColor 60%, transparent)`)
}

// Find is a box of its own in the bar (#1590), beside the button that changes
// repository: it says what it finds and its key. Its input is a combobox over
// the answers, which app.js moves through (#5678).
func TestFindIsABoxInTheBar(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "mergepace-x")
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/merging", "/", "/find"} {
		_, page := get(t, srv.Client(), srv.URL+path)
		box := between(page, `find-button"`, `id="find-failed"`)
		has(t, box, `aria-controls="find-menu"`, `aria-keyshortcuts="Control+K"`, `aria-label="Find a setting, task or person"`,
			`Find <span class="find-what">a setting, task or person</span>`, `<kbd class="find-key" aria-hidden="true" data-key="Ctrl K"></kbd>`,
			`id="find-box" role="combobox"`, `aria-controls="find-results"`, `aria-activedescendant=""`, `hx-get="/find"`,
			`<form action="/find" method="get"`, `id="find-said" class="sr-only" role="status"`)
		if n := strings.Count(page, `id="find-box"`); n != 1 {
			t.Errorf("%s has %d boxes, want 1", path, n)
		}
		lacks(t, between(page, `id="repo-menu"`, "Not in the list?"), "Find", `type="search"`)
	}
	_, repo := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	has(t, repo, `id="repo-opt-0"`, `id="repo-opt-0-0"`, `id="repo-opt-0-1"`, `name="in" value="acme/app"`)

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css), `@media (max-width: 1399px) { .find-words, .find-key { display: none; }`) // a magnifying glass when the bar is tight
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), "ArrowDown", "ArrowUp", `"Enter"`, "aria-activedescendant", `toLowerCase() !== "k"`, "e.metaKey", "e.ctrlKey", "isContentEditable")
}

// #5827: the switcher lists the organizations made with New organization
// that have no code account, and ends with New project and New
// organization: with no organization, one repository and several
// organizations; New organization only for someone signed in.
func TestHeaderPlacesEndsWithNewProjectAndNewOrganization(t *testing.T) {
	t.Parallel()
	app, _, _, f, _, _, signedIn := orgsAPISiteStore(t)
	home := func() *http.Request { return signedIn(httptest.NewRequest("GET", "/", nil)) }

	// No organization and no repository: both links are still there.
	var h header
	h.Who = "octo"
	app.headerPlaces(home(), pageData{}, &h)
	if h.NewProject != "/start" || h.NewOrg != "/organizations/new" {
		t.Errorf("no organization: New project %q, New organization %q", h.NewProject, h.NewOrg)
	}

	// One repository.
	h = header{Who: "octo"}
	app.headerPlaces(home(), pageData{Repos: []string{"acme/app"}}, &h)
	if h.NewProject != "/w/acme?open=group" || h.NewOrg != "/organizations/new" {
		t.Errorf("one repository: New project %q, New organization %q", h.NewProject, h.NewOrg)
	}

	// Several organizations: those with a repository and those made with
	// no code account, sorted, each once.
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000f1", Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	h = header{Who: "octo"}
	app.headerPlaces(home(), pageData{Repos: []string{"zed/x", "acme/app"}}, &h)
	var got []string
	for _, o := range h.Owners {
		got = append(got, o.Text+" "+o.Link)
	}
	if want := "acme /w/acme,Fresh /w/fresh,zed /w/zed"; strings.Join(got, ",") != want {
		t.Errorf("owners = %q, want %q", strings.Join(got, ","), want)
	}
	if h.NewOrg == "" {
		t.Error("several workspaces: New workspace is missing")
	}
	// The home page is in none of them, so it offers no New project: it
	// would pick one by name (#654). A workspace's own page still does.
	if h.NewProject != "" {
		t.Errorf("home with several workspaces: New project %q, want none", h.NewProject)
	}
	in := home()
	in.SetPathValue("owner", "zed")
	h = header{Who: "octo"}
	app.headerPlaces(in, pageData{Repos: []string{"zed/x", "acme/app"}}, &h)
	if h.NewProject != "/w/zed?open=group" {
		t.Errorf("in zed: New project %q, want zed's", h.NewProject)
	}

	// Someone not signed in has no New organization.
	h = header{}
	app.headerPlaces(httptest.NewRequest("GET", "/", nil), pageData{Repos: []string{"acme/app"}}, &h)
	if h.NewOrg != "" || h.NewProject == "" {
		t.Errorf("signed out: New project %q, New organization %q", h.NewProject, h.NewOrg)
	}
}

// #5917: the switcher links an owner by its organization's slug, so after a
// rename and another organization taking the old slug it still opens its
// own organization; an owner with no organization keeps the login link.
func TestHeaderPlacesLinksOwnersBySlug(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"loner/x"}, nil)
	ctx := context.Background()
	if _, err := f.RenameWorkspace(ctx, fabrikamID, "Fabrikam Inc", "fabrikam-inc", workspaces.Person{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b4", Name: "Fabrikam", Slug: "fabrikam"})
	o.app.levels.cache.Changed()
	var h header
	h.Who = "octo"
	r := o.signedIn(httptest.NewRequest("GET", "/", nil))
	o.app.headerPlaces(r, pageData{Repos: []string{"acme/app", "loner/x"}}, &h)
	var got []string
	for _, c := range h.Owners {
		got = append(got, c.Text+" "+c.Link)
	}
	if want := "Fabrikam Inc /w/fabrikam-inc,loner /w/loner"; !strings.Contains(strings.Join(got, ","), want) {
		t.Errorf("owners = %q, want to contain %q", strings.Join(got, ","), want)
	}
}

// Pause and Go away on Today must look like controls that work: they set
// their own colour (a muted grey once made Pause look switched off), and the layout slips beside it stay fixed (#541).
func TestPauseEverythingLooksEnabled(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, line := range strings.Split(string(css), "\n") {
		if strings.HasPrefix(line, ".today-head .panel-link { ") {
			found = true
			if !strings.Contains(line, "color: var(--fg)") {
				t.Fatalf("Pause keeps the muted colour: %s", line)
			}
		}
	}
	if !found {
		t.Fatal("Today's Pause rule is gone: update this test")
	}
	has(t, string(css),
		`.pause-form select, form[role="search"] input[type="search"] { min-height: 44px;`)
}

// #236: the switcher lists every workspace with its repositories under it,
// the one you are in first; one with no repository yet is there too, and a
// repository whose workspace is past the cap is never left out.
func TestMenuGroups(t *testing.T) {
	t.Parallel()

	owners := []crumb{{"acme", "/w/acme"}, {"Fresh", "/w/fresh"}, {"Zed", "/w/zed-2"}}
	repos := []string{"acme/app", "zed/x", "acme/web", "late/one"}
	places := map[string]crumb{"zed": {"Zed", "/w/zed-2"}}
	show := func(gs []menuGroup) string {
		var out []string
		for _, g := range gs {
			line := g.Name + " " + g.Link + ":"
			for _, p := range g.Projects {
				line += " [" + p.Text + "]"
			}
			for _, r := range g.Repos {
				line += " " + g.Short(r)
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n")
	}
	projects := []crumb{{"Mobile", "/w/zed-2/p/1"}}
	for _, c := range []struct{ name, here, want string }{
		{"home", "", "acme /w/acme: app web\nFresh /w/fresh:\nZed /w/zed-2: x\nlate /w/late: one"},
		{"in zed", "/w/zed-2", "Zed /w/zed-2: [Mobile] x\nacme /w/acme: app web\nFresh /w/fresh:\nlate /w/late: one"},
	} {
		if got := show(menuGroups(owners, places, repos, projects, c.here)); got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
	if got := menuGroups(nil, nil, nil, nil, ""); len(got) != 0 {
		t.Errorf("nothing to list: %+v", got)
	}
	if got := menuGroups(nil, nil, orgRepos("acme", menuLimit+5), nil, ""); len(got) != 1 || len(got[0].Repos) != menuLimit {
		t.Errorf("a long list isn't cut at %d", menuLimit)
	}
}

// requireCSS fails for each snippet that static/app.css lacks.
func requireCSS(t *testing.T, wants ...string) {
	t.Helper()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wants {
		if !strings.Contains(string(css), want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// A change's link on the line and a merge's on main are 44 px to press at
// every width, and a bar of Team's hours is a box of its own that keeps the
// columns it shares with the others.
func TestLineLinksAndHoursCSS(t *testing.T) {
	t.Parallel()
	requireCSS(t,
		".mp-line-who a { border: solid transparent; border-width: var(--sp-2) 0; margin: calc(-1 * var(--sp-2)) 0; }", // not padding: a cut-off line shows in it
		"-webkit-line-clamp: 2;",
		".mp-main li a { display: inline-flex; align-items: center; min-height: 44px; }",
		".mp-hours .mp-range { grid-column: 1 / -1; grid-template-columns: subgrid;",
	)
}

// TestAppBarFitsTabletsAndSmallPhonesCSS keeps the bar's tablet and
// 320 px rules, and the picked answer's accent border in Find (#1827).
func TestAppBarFitsTabletsAndSmallPhonesCSS(t *testing.T) {
	t.Parallel()
	requireCSS(t,
		"@media (min-width: 600px) and (max-width: 1199px) {\n  .top.appbar { flex-wrap: wrap; }",
		"@media (max-width: 359px) {",
		".top.appbar .needs-pill { padding: 0 var(--sp-1); white-space: normal;",
		"#find-results a.active { background: var(--neutral-bg); box-shadow: inset 0 0 0 2px var(--accent); }",
	)
}

// A long heading wraps inside its card, and the dates of two steps side by
// side keep a gap and never run into each other (#1827).
func TestLongWordsAndStepDatesFit(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css),
		`h2 { font-size: 1.1rem; font-weight: 600; margin: 0 0 .75rem; overflow-wrap: anywhere; }`,
		`column-gap: var(--sp-2);`,
		`.mp-step-when { font-size: var(--fs-sm); color: var(--muted); overflow-wrap: anywhere; }`)
}
