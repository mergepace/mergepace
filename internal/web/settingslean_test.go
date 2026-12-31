package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

// panelOf is the side panel a page was drawn with; "" when it has none.
func panelOf(page string) string {
	i := strings.Index(page, `<div id="panel" class="mp-panel"`)
	if i < 0 {
		return ""
	}
	return page[i:strings.Index(page, `<footer class="hint running"`)]
}

// Signing out everywhere, deleting the account and the plan are each on one
// page, Settings: the first two in one panel each, the plan in its section.
// The old addresses lead
// there with their query (TestSignInPanelOrder has the forms themselves).
func TestSettingsHoldsAccountOnce(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		p := planRowsServer(nil, "")
		s.Plans, s.OrgCapState = p.Plans, p.OrgCapState
	})
	_, plain := get(t, c, site+"/settings?repo=acme/app")
	for _, row := range []string{`id="feature-told"`, `id="feature-signin"`, `id="feature-delme"`, `id="feature-down"`, `id="feature-help"`} {
		if n := strings.Count(plain, row); n != 1 {
			t.Errorf("Settings has %d of %s, want 1", n, row)
		}
	}
	if n := strings.Count(plain, `id="plan-title"`); n != 1 {
		t.Errorf("Settings has %d plan sections, want 1", n)
	}
	inOrder(t, plain, ">Settings</h1>", "What reaches you, and how do you sign in?", ">You</h2>", ">Help</h2>")
	for _, gone := range []string{`id="feature-changes"`, `id="feature-setup"`, `id="feature-data"`, `id="feature-leave"`} {
		if strings.Contains(plain, gone) {
			t.Errorf("Settings still has %s: it is on the repository's page", gone)
		}
	}
	for _, id := range []string{"told", "signin", "delme", "changes", "setup", "data", "leave", "down", "help"} {
		if _, page := get(t, c, site+settingsAt("acme/app", id)); panelOf(page) == "" {
			t.Errorf("%s: no panel", id)
		}
	}
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for from, to := range map[string]string{
		"/account":                       "/settings?open=signin",
		"/account?open=delete":           "/settings?open=delme",
		"/account?open=everywhere":       "/settings?everywhere=1&open=signin",
		"/account?signed-out=browser":    "/settings?open=signin&signed-out=browser",
		"/account/digest":                "/settings?digest=1&open=told",
		"/notifications":                 "/needs",
		"/notifications?x=1":             "/needs?x=1",
		"/r/acme/app/setup?usage-test=1": "/r/acme/app/setup?open=setup&usage-test=1",
		"/r/acme/app/stop":               "/r/acme/app/setup?open=leave",
	} {
		resp, err := nc.Get(site + from)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != to {
			t.Errorf("%s leads to %q (%d), want %q", from, got, resp.StatusCode, to)
		}
	}
}

// Done steps leave the list and fold together; what is left stays with its
// button. A step only whoever runs the server can do is shown to nobody else.
func TestSetupDropsDoneSteps(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyRequired, setupcheck.Problem, "Require Mergepace's check"),
		row(setupcheck.KeyAgent, setupcheck.Problem, "Add an agent"),
	}
	for _, runs := range []bool{false, true} {
		site, app := connectorApp(t, "admin")
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: rows}
		if runs {
			app.ServerAdmins = []string{"octo"}
		}
		var err error
		if app.outbound, err = safehttp.ParseOutbound([]string{"10.0.0.0/8"}, ""); err != nil {
			t.Fatal(err)
		}
		c, _ := signIn(t, site, "good")
		_, page := get(t, c, site.URL+"/r/acme/app/setup?open=setup")
		p := panelOf(page)
		steps := between(p, `id="setup-flow"`, `</ol>`)
		if strings.Contains(steps, "Connect a repository") || strings.Contains(steps, "✓ Done") {
			t.Errorf("a done step is still in the list:\n%s", steps)
		}
		if !strings.Contains(steps, "Who may merge") || !strings.Contains(steps, "Connect your agents") {
			t.Errorf("a step that is left isn't in the list:\n%s", steps)
		}
		if !strings.Contains(between(p, `id="done"`, `</section>`), "Mergepace is installed") {
			t.Error("the done step isn't with what is done")
		}
		if got := strings.Contains(p, "Mergepace may call private addresses"); got != runs {
			t.Errorf("runs the server %v: the server's step shown %v", runs, got)
		}
		if strings.Contains(page, `class="tabs"`) || strings.Contains(page, `aria-current="page">Setup`) {
			t.Error("Setup is a tab still")
		}
	}
}

// Recent changes have one home. Undo there puts a setting back in place, asks
// first when that is looser, and saves nothing for somebody who may not.
func TestChangesPanelUndo(t *testing.T) {
	t.Parallel()
	const at = "/r/acme/app/panel/changes"
	for _, tc := range []struct {
		saves  []int
		looser bool
		want   int
	}{{[]int{2, 3}, false, 2}, {[]int{3, 2}, true, 3}} {
		site, app, h, hl, c := restoreSite(t, tc.saves...)
		_, page := get(t, c, site+"/r/acme/app/setup?open=changes")
		tokens := panelUndoRe.FindAllStringSubmatch(panelOf(page), -1)
		if len(tokens) != 1 || !strings.Contains(panelOf(page), "Merges an hour") {
			t.Fatalf("want one Undo, on the newest change of a setting: %v\n%s", tokens, panelOf(page))
		}
		form := url.Values{"undo": {html.UnescapeString(tokens[0][1])}}
		h.mu.Lock()
		h.octo = "write"
		h.mu.Unlock()
		forgetPerms(app)
		if _, _, body := panelHX(t, c, site, http.MethodPost, at, form); perHourOwn(hl) != tc.saves[1] || !strings.Contains(body, `role="alert"`) {
			t.Fatalf("somebody without admin access undid it, or wasn't told: %v\n%s", perHourOwn(hl), body)
		}
		h.mu.Lock()
		h.octo = "admin"
		h.mu.Unlock()
		forgetPerms(app)
		_, _, body := panelHX(t, c, site, http.MethodPost, at, form)
		if strings.Contains(body, `class="ui-looser"`) != tc.looser {
			t.Fatalf("saves %v: asks first %v, want %v\n%s", tc.saves, !tc.looser, tc.looser, body)
		}
		if tc.looser {
			if perHourOwn(hl) != tc.saves[1] {
				t.Fatal("saved before the yes")
			}
			_, _, body = panelHX(t, c, site, http.MethodPost, at, panelUseIt(body))
		}
		if perHourOwn(hl) != tc.want || !strings.Contains(body, "Saved: back as it was") || !strings.Contains(body, `data-panel="changes"`) {
			t.Fatalf("saves %v: now %v, want %d\n%s", tc.saves, perHourOwn(hl), tc.want, body)
		}
	}
}

// The daily digest's settings and the emails are both under What reaches you,
// and Rules has no copy.
func TestToldHoldsTheDigest(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		s.Connectables = &integration.Registry[integration.Connectable]{}
		integration.RegisterConnectableIn(s.Connectables, &digest.Webhook{})
	})
	_, page := get(t, c, site+"/settings?repo=acme/app&open=told")
	p := panelOf(page)
	for _, want := range []string{`id="email-me"`, `id="digest"`, `id="your-digest"`, "Go away"} {
		if !strings.Contains(p, want) {
			t.Errorf("What reaches you lacks %s", want)
		}
	}
	if _, rules := get(t, c, site+"/r/acme/app/rules?open=more"); strings.Contains(rules, `id="digest-title"`) {
		t.Error("Rules still has the digest's settings")
	}
}

// What waits is answered where it shows: the same buttons as Today's, whose
// answer on this page is the page's own list, one shorter, or why not.
func TestNeedsAnsweredInPlace(t *testing.T) {
	t.Parallel()
	srv, _, c := stuckNeedsSite(t, 2)
	_, page := get(t, c, srv.URL+"/needs")
	inOrder(t, page, ">Needs you</h1>", "What waits for you, everywhere?", `id="live"`, `id="notes"`, `class="needs-item"`)
	if n := strings.Count(page, `class="needs-item"`); n != firstNumber(notesHeading, page) || n < 3 {
		t.Errorf("%d items under a heading of %d", n, firstNumber(notesHeading, page))
	}
	press := func(problem bool) string {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/hand-out-again", strings.NewReader(url.Values{"task": {"nothing"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "live")
		if problem {
			req.Header.Set("HX-Current-URL", srv.URL+"/needs")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if body := press(true); !strings.Contains(body, `id="notes"`) || !strings.Contains(body, `role="alert"`) || strings.Contains(body, `id="waiting"`) {
		t.Errorf("a refusal on Needs you isn't answered there:\n%s", body)
	}
	if body := press(false); strings.Contains(body, `id="notes"`) {
		t.Error("Today got the other page's answer")
	}
}

// needsItem draws row as an item of Needs you.
func needsItem(t *testing.T, app *Server, repo string, row uiRow) string {
	t.Helper()
	out, err := app.partial("needs", "needs-item", map[string]any{"Item": rowItem(repo, row), "Primary": true})
	if err != nil {
		t.Fatal(err)
	}
	return html.UnescapeString(string(out))
}

var (
	formRefRe = regexp.MustCompile(` form="([^"]+)"`)
	copyRefRe = regexp.MustCompile(` data-copy="([^"]+)"`)
)

// Every kind of item says on Needs you what it says on Today, and each of
// its answers is there and works: no button for a form, or a text to copy,
// that only Today has.
func TestNeedsItemsAreWhole(t *testing.T) {
	t.Parallel()
	app := newWebTest(t).App
	for name, d := range needRowsFixture() {
		for _, row := range d.NeedRows() {
			out := needsItem(t, app, d.Repo, row)
			for _, m := range slices.Concat(formRefRe.FindAllStringSubmatch(out, -1), copyRefRe.FindAllStringSubmatch(out, -1)) {
				if !strings.Contains(out, ` id="`+m[1]+`"`) {
					t.Errorf("%s: a button for %q, which isn't on the page:\n%s", name, m[1], out)
				}
			}
			want := []string{row.Pill.Text}
			for _, l := range row.Details {
				want = append(want, strings.TrimSpace(l))
			}
			if f := row.Fold; f != nil && f.Extra != "" {
				want = append(want, f.Summary)
			}
			for _, a := range append(slices.Clone(row.Also), row.Action) {
				if a != nil && a.Form == "" && a.Label != "Why" {
					want = append(want, ">"+a.Label+"<")
				}
			}
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("%s: %q isn't there:\n%s", name, w, out)
				}
			}
		}
	}
	row := needRowsFixture()["repo ask"].NeedRows()[0]
	if out := needsItem(t, app, "acme/app", row); !strings.Contains(out, `href="/r/acme/app/setup?open=setup"`) || strings.Contains(out, "Pick below") {
		t.Errorf("the required files don't lead to Setup:\n%s", out)
	}
	// Two repositories' texts to copy are two.
	d := needRowsFixture()["stuck copy"]
	one := copyRefRe.FindString(needsItem(t, app, d.Repo, d.NeedRows()[0]))
	d.Repo = "acme/web"
	if two := copyRefRe.FindString(needsItem(t, app, d.Repo, d.NeedRows()[0])); one == two {
		t.Errorf("two repositories copy the same text: %s", one)
	}
}

// An answer that loosens says so, and what it is about, before its button.
func TestNeedsSaysLooserBeforeTheButton(t *testing.T) {
	t.Parallel()
	app := newWebTest(t).App
	inOrder(t, needsItem(t, app, "acme/app", needRowsFixture()["test files"].NeedRows()[0]), `class="ui-looser"`, "Looser:", "**/*.spec.js", ">Accept<")
	inOrder(t, needsItem(t, app, "acme/app", needRowsFixture()["waive"].NeedRows()[0]), `class="ui-looser"`, "Looser:", ">Let it merge<")
	if out := needsItem(t, app, "acme/app", needRowsFixture()["test files reader"].NeedRows()[0]); strings.Contains(out, `class="ui-looser"`) {
		t.Errorf("a reader, who can't accept, is asked:\n%s", out)
	}
}

// asOneRepo answers for acme/web as for acme/app.
type asOneRepo struct{ base http.RoundTripper }

func (a asOneRepo) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Path = strings.Replace(r.URL.Path, "/repos/acme/web", "/repos/acme/app", 1)
	return a.base.RoundTrip(r)
}

// Items of two repositories are answered in place, each in its own
// repository: the list comes back one shorter, the other's still on it.
func TestNeedsAnsweredForEachRepository(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.GitHub.HTTP.Transport = asOneRepo{app.GitHub.HTTP.Transport}
	forgetPerms(app)
	app.Notify = notify.NewMemory()
	repos := []string{"acme/app", "acme/web"}
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return repos, nil }
	app.mu.Unlock()
	db := &memPatterns{rows: map[string]principles.Patterns{"acme/app": {Code: []string{"**/*.js"}, Tests: []string{"**/*.test.js"}, Waiting: []string{"**/*.spec.js"}}}}
	app.KeepPrinciplePatterns(db)
	for _, repo := range repos {
		app.firstLabels.noteDone(repo)
		get(t, c, srv.URL+"/r/"+repo+"/live")
	}
	settleBackground(t, app)
	for _, repo := range repos {
		seedCards(app, liveData{Repo: repo, Waiting: 1, Stuck: stuckLines(changeLinks{}, repo, []stuck.Item{{Kind: stuck.CINotStarted, Since: time.Now().Add(-time.Hour), Why: "CI has not started on 2 runs in a row."}})})
		app.needLinesStale(repo)
	}
	blockReads(t, app)
	_, page := get(t, c, srv.URL+"/needs")
	press := func(path string, v url.Values) {
		t.Helper()
		if !strings.Contains(page, `action="`+path+`"`) {
			t.Fatalf("no button for %s:\n%s", path, page)
		}
		was := strings.Count(page, `class="needs-item"`)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(v.Encode()))
		for k, v := range map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": srv.URL, "HX-Request": "true", "HX-Target": "live", "HX-Current-URL": srv.URL + "/needs"} {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		page = string(b)
		if n := strings.Count(page, `class="needs-item"`); resp.StatusCode != http.StatusOK || !strings.Contains(page, `id="notes"`) || n != was-1 || strings.Contains(page, `action="`+path+`"`) {
			t.Fatalf("%s: %d, %d items after %d:\n%s", path, resp.StatusCode, n, was, page)
		}
	}
	press("/r/acme/web/ci-fixed", nil)
	press("/r/acme/app/test-files/accept", url.Values{"test": {"**/*.spec.js"}})
	if p := db.row("acme/app"); len(p.Tests) != 2 {
		t.Errorf("not accepted: %+v", p)
	}
	press("/r/acme/app/ci-fixed", nil)
}

// A slow code host never holds Settings: its frame answers at once, with the
// repository's tabs, and then the page with its panel.
func TestSettingsAnswersWhileTheHostIsSlow(t *testing.T) {
	t.Parallel()
	for _, panel := range []string{"setup", "leave"} {
		t.Run(panel, func(t *testing.T) {
			t.Parallel()
			site, app, c := settingsPageSite(t, "admin", nil)
			get(t, c, site+"/settings") // the header's own list is kept, as after any page
			settleBackground(t, app)
			// The page is late once the host holds one of its reads, and no
			// read ends before the frame was seen: no clock decides.
			held, gate := make(chan time.Time), make(chan struct{})
			hold := sync.OnceFunc(func() { close(held) })
			free := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(free)
			base := app.GitHub.HTTP.Transport
			app.GitHub.HTTP.Transport = budgetRoundTrip(func(r *http.Request) (*http.Response, error) {
				hold()
				<-gate
				return base.RoundTrip(r)
			})
			app.soons.late = func(asked bool) <-chan time.Time {
				if asked {
					return nil
				}
				return held
			}
			at := settingsAt("acme/app", panel)
			c.Timeout = 30 * time.Second
			code, frame := get(t, c, site+at)
			if code != http.StatusOK || !strings.Contains(frame, `data-page-soon="`+html.EscapeString(at)+`"`) || !strings.Contains(frame, `href="/r/acme/app/merging"`) {
				t.Fatalf("no frame: %d\n%s", code, frame)
			}
			free()
			req, _ := http.NewRequest(http.MethodGet, site+at, nil)
			req.Header.Set(soonHeader, "1")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(panelOf(string(b)), `data-panel="`+panel+`"`) {
				t.Errorf("then %d, no panel:\n%s", resp.StatusCode, b)
			}
		})
	}
}

// The old addresses of Setup, what changed, the data and Stop using lead to
// the repository's own page with the rest of their query; the repository menu
// has Setup on every page of the repository.
func TestSetupOldSettingsAddressesLead(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", nil)
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for from, to := range map[string]string{
		"/settings?repo=acme/app&open=setup":              "/r/acme/app/setup?open=setup",
		"/settings?repo=acme/app&open=changes":            "/r/acme/app/setup?open=changes",
		"/settings?repo=acme/app&open=data":               "/r/acme/app/setup?open=data",
		"/settings?repo=acme/app&open=leave&x=1":          "/r/acme/app/setup?open=leave&x=1",
		"/settings?repo=acme/app&open=setup&usage-test=1": "/r/acme/app/setup?open=setup&usage-test=1",
	} {
		resp, err := nc.Get(site + from)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != to {
			t.Errorf("%s leads to %q (%d), want %q", from, got, resp.StatusCode, to)
		}
	}
	// A repository the person can't open is not led to.
	resp, err := nc.Get(site + "/settings?repo=other/secret&open=setup")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Location"); strings.Contains(got, "other/secret") {
		t.Errorf("leads to %q", got)
	}
	for _, at := range []string{"/r/acme/app/today", "/r/acme/app/setup", "/settings?repo=acme/app"} {
		if _, page := get(t, c, site+at); !strings.Contains(page, `id="repo-opt-setup" href="/r/acme/app/setup"`) {
			t.Errorf("%s: the repository menu has no Setup", at)
		}
	}
}
