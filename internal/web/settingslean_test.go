package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/setupcheck"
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
	for _, row := range []string{`id="feature-told"`, `id="feature-signin"`, `id="feature-delme"`, `id="feature-changes"`, `id="feature-setup"`, `id="feature-data"`, `id="feature-leave"`, `id="feature-down"`, `id="feature-help"`} {
		if n := strings.Count(plain, row); n != 1 {
			t.Errorf("Settings has %d of %s, want 1", n, row)
		}
	}
	if n := strings.Count(plain, `id="plan-title"`); n != 1 {
		t.Errorf("Settings has %d plan sections, want 1", n)
	}
	inOrder(t, plain, ">Settings</h1>", "What reaches you, and how do you sign in?", ">You</h2>", ">acme/app</h2>", ">Help</h2>")
	for _, id := range []string{"told", "signin", "delme", "changes", "setup", "data", "leave", "down", "help"} {
		if _, page := get(t, c, site+"/settings?repo=acme/app&open="+id); panelOf(page) == "" {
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
		"/r/acme/app/setup":              "/settings?repo=acme/app&open=setup",
		"/r/acme/app/setup?usage-test=1": "/settings?repo=acme/app&open=setup&usage-test=1",
		"/r/acme/app/stop":               "/settings?repo=acme/app&open=leave",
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
		_, page := get(t, c, site.URL+"/settings?repo=acme/app&open=setup")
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
		_, page := get(t, c, site+"/settings?repo=acme/app&open=changes")
		tokens := panelUndoRe.FindAllStringSubmatch(panelOf(page), -1)
		if len(tokens) != 1 || !strings.Contains(panelOf(page), "Merges per hour") {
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
	for _, want := range []string{`id="email-me"`, `id="digest"`, `id="your-digest"`, "Going away"} {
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
