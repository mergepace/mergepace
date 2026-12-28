package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func TestSetupButtonsShownToAdminsOnly(t *testing.T) {
	t.Parallel()

	removed := row(setupcheck.KeyPostCheck, setupcheck.Problem, "Every merge into main is blocked")
	removed.Problem = "checks_permission_removed"
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		removed, labelRow(), requireRow("ready"),
	}}}
	srv, _, _, c := setupSite(t, f)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Give agents something to do", `action="/r/acme/app/setup/label"`, "Create the label", "Open issues on GitHub ↗",
		"Require Mergepace&#39;s check", `action="/r/acme/app/setup/require"`, "Require it", "You can undo it here.", "Do it by hand on GitHub instead")
	inOrder(t, body, "Other checks", "Every merge into main is blocked", "Review on GitHub ↗", `action="/r/acme/app/setup/unrequire"`, "Undo the requirement")
	if n := strings.Count(body, "button primary") + strings.Count(body, `class="primary"`); n != 1 {
		t.Fatalf("%d filled buttons, want 1", n)
	}
	site, app := connectorApp(t, "write")
	app.Setup = f
	browser, _ := signIn(t, site, "good")
	_, body = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, `method="post" action="/r/acme/app/setup/`) || !strings.Contains(body, "You can see the setup but not change it") {
		t.Fatalf("a writer sees buttons, or no read-only line\n%s", body)
	}
}

func TestSetupButtonsForAnAdmin(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		labelRow(), requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
	}}}
	srv, app, h, c := setupSite(t, f)

	pressOK(t, c, srv.URL, "require")
	if w := h.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST /repos/acme/app/rulesets ") || !strings.Contains(w[0], `"integration_id":99`) {
		t.Fatalf("require: %q", w)
	}
	if f.count() != 1 {
		t.Fatalf("require: %d checks again, want 1", f.count())
	}

	pressLabelOK(t, c, srv.URL)
	if w := h.written(); len(w) != 2 || !strings.HasPrefix(w[1], "POST /repos/acme/app/labels ") || !strings.Contains(w[1], `"name":"agent-ready"`) {
		t.Fatalf("label: %q", w)
	}

	pressOK(t, c, srv.URL, "check")
	if f.count() != 3 || len(h.written()) != 2 {
		t.Fatalf("check again: %d checks, %d writes", f.count(), len(h.written()))
	}

	h.prHost.mu.Lock()
	h.sets = `[{"id":5,"name":"` + CheckName + `","source_type":"Repository"}]`
	h.prHost.mu.Unlock()
	pressOK(t, c, srv.URL, "unrequire")
	if w := h.written(); len(w) != 3 || !strings.Contains(w[2], "/repos/acme/app/rulesets/5") {
		t.Fatalf("unrequire: %q", w)
	}

	// "Not now" is only for the plan problem: refused while it's ready.
	if code, _, body := press(t, c, srv.URL, "put-off"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was put off") {
		t.Fatalf("put off while ready: %d\n%s", code, body)
	}
	if st := app.Settings.For("acme/app"); len(st.PutOff) != 0 {
		t.Fatalf("put off while ready saved: %+v", st.PutOff)
	}
	f.mu.Lock()
	f.rows[1] = requireRow("plan")
	f.mu.Unlock()
	pressOK(t, c, srv.URL, "put-off")
	if st := app.Settings.For("acme/app"); !slices.Equal(st.PutOff, []string{setupcheck.KeyRequired}) || st.UpdatedBy != "octo" {
		t.Fatalf("put off: %+v by %q", st.PutOff, st.UpdatedBy)
	}
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, "Not now") || strings.Contains(body, "Put off:") || !strings.Contains(body, "Still checking: three needed steps left") || !strings.Contains(body, ">3 left<") {
		t.Fatalf("after Not now:\n%s", body)
	}
	pressOK(t, c, srv.URL, "show-again")
	if st := app.Settings.For("acme/app"); len(st.PutOff) != 0 {
		t.Fatalf("show again: %+v", st.PutOff)
	}
	_, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, "Not now") || strings.Contains(body, "Put off:") {
		t.Fatalf("after Show it again:\n%s", body)
	}
	if f.count() != 7 {
		t.Fatalf("%d checks again after 7 presses", f.count())
	}

	if code, _, _ := press(t, c, srv.URL, "nonsense"); code != http.StatusNotFound {
		t.Fatalf("unknown button: %d", code)
	}
}

func TestSetupButtonsRefusedForNonAdmins(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	srv, app, h, c := setupSite(t, f)
	h.prHost.mu.Lock()
	h.octo = "write"
	h.prHost.mu.Unlock()
	for _, action := range []string{"require", "unrequire", "label", "check", "check-post", "put-off", "show-again"} {
		code, _, body := press(t, c, srv.URL, action)
		if code != http.StatusForbidden || !strings.Contains(body, "Only the repository&#39;s admins can do this.") {
			t.Fatalf("%s: %d\n%s", action, code, body)
		}
	}
	if w := h.written(); len(w) != 0 || f.count() != 0 {
		t.Fatalf("non-admin: %q written, %d checks", w, f.count())
	}
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("non-admin: settings saved")
	}
	// Another site's form is refused before anything.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/setup/label", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(h.written()) != 0 {
		t.Fatalf("cross-site: %d", resp.StatusCode)
	}
}

// The optional row "If Mergepace is down, nobody can merge here" offers
// "Add an admin bypass" with its "Looser:" line first; the press counts
// only with that line sent back, and the bypass covers merging pull
// requests only. The row doesn't count in the progress, and "Require it"
// carries the same choice, off.
func TestSetupAdminBypass(t *testing.T) {
	t.Parallel()

	bypass := setupcheck.Row{Key: setupcheck.KeyAdminBypass, State: setupcheck.Optional, Title: "If Mergepace is down, nobody can merge here",
		Detail: "Nobody can get around it.", NoteDetail: setupcheck.AdminBypassLooser()}
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"), bypass,
	}}}
	srv, _, h, c := setupSite(t, f)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, `action="/r/acme/app/setup/require"`, "Require it", `name="admin_bypass" value="1">`, "Let admins merge by hand if Mergepace is down",
		"Optional", "If Mergepace is down, nobody can merge here", "Looser: repository admins can merge without Mergepace&#39;s check.",
		`action="/r/acme/app/setup/admin-bypass"`, `name="confirm" value="Looser: repository admins can merge without Mergepace&#39;s check."`, "Add an admin bypass")
	if !strings.Contains(body, "2 of 7 needed steps done · 2 still being read") { // no optional check is counted as needed
		t.Fatalf("the optional row counts in the progress:\n%s", body)
	}

	h.prHost.mu.Lock()
	h.sets = `[{"id":5,"name":"` + CheckName + `","source_type":"Repository"}]`
	h.prHost.mu.Unlock()
	// Without the Looser: line: refused, nothing written.
	if code, _, body := press(t, c, srv.URL, "admin-bypass"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was changed") {
		t.Fatalf("unconfirmed: %d\n%s", code, body)
	}
	if w := h.written(); len(w) != 0 {
		t.Fatalf("unconfirmed wrote %q", w)
	}
	form := url.Values{"confirm": {setupcheck.AdminBypassLooser()}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/setup/admin-bypass", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/settings?repo=acme/app&open=setup" {
		t.Fatalf("confirmed: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if w := h.written(); len(w) != 1 || !strings.HasPrefix(w[0], "PUT /repos/acme/app/rulesets/5 ") ||
		!strings.Contains(w[0], `{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}`) {
		t.Fatalf("confirmed: %q", w)
	}
	if f.count() != 2 { // after each press
		t.Fatalf("%d checks again, want 2", f.count())
	}
}

// #1542: whoever runs the server sees on Setup the organizations at 80% or
// more of any cap, worst first, at most 20 rows; nobody else sees them.
func TestSetupOrgsNearCaps(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{requireRow("ready")}}}
	counts := map[string]orglimits.Counts{
		"calm":  {orglimits.Repositories: 399},
		"close": {orglimits.Repositories: 450, orglimits.Keys: 240},
		"full":  {orglimits.Launchers: 60},
	}
	for i := range 25 {
		counts[fmt.Sprintf("o%02d", i)] = orglimits.Counts{orglimits.Repositories: 400}
	}
	page := func(admin string) string {
		t.Helper()
		srv, app, _, c := setupSite(t, f)
		withOrgUse(app, counts)
		app.ServerAdmins = []string{admin}
		_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
		return body
	}

	body := page("octo")
	inOrder(t, body, "Workspaces near this server's limits",
		"full has 60 launchers; this server allows 50, so no more can be added.",
		"close uses 450 of 500 repositories this server allows. close uses 240 of 300 agent keys this server allows.",
		"o00 uses 400 of 500 repositories this server allows.")
	if strings.Contains(body, "calm") {
		t.Error("399 of 500 is listed")
	}
	if n := strings.Count(body, "this server allows"); n != 21 { // 20 rows, close's with two lines
		t.Errorf("%d lines, want 20 rows", n)
	}
	if strings.Contains(body, "o18 uses") {
		t.Error("more than 20 rows")
	}

	if body := page("someone-else"); strings.Contains(body, "this server allows") || strings.Contains(body, "near this server") {
		t.Error("someone who doesn't run the server sees other organizations' numbers")
	}
}

// #1751: the server-wide count behind "Organizations near this server's
// limits" runs once a minute per copy, not on every Setup view; a count
// that failed is tried again on the next view.
func TestSetupOrgsNearCapsIsCountedOnceAMinute(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	f := withOrgUse(app, map[string]orglimits.Counts{"full": {orglimits.Launchers: 60}})
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	asked := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) }
	ctx := context.Background()

	f.down = true
	if got := app.orgsNearCaps(ctx); got != nil {
		t.Fatalf("down: %v", got)
	}
	app.orgsNearCaps(ctx)
	if n := asked(); n != 2 {
		t.Fatalf("a failed count was kept: %d reads over two views, want 2", n)
	}
	f.down = false
	for range 3 {
		if got := app.orgsNearCaps(ctx); len(got) != 1 {
			t.Fatalf("lines = %v", got)
		}
	}
	if n := asked(); n != 3 {
		t.Fatalf("%d reads over three views, want one more (3 in all)", n)
	}
	now = now.Add(59 * time.Second)
	app.orgsNearCaps(ctx)
	if n := asked(); n != 3 {
		t.Fatalf("counted again after 59s: %d", n)
	}
	now = now.Add(2 * time.Second)
	app.orgsNearCaps(ctx)
	if n := asked(); n != 4 {
		t.Fatalf("not counted again after a minute: %d", n)
	}
}

// #1810: whoever runs the server sees on Setup what the server's file
// allows beyond public addresses, starting with what gets looser; nobody
// else sees it, and with nothing set there is no row.
func TestSetupShowsOutboundToServerAdminsOnly(t *testing.T) {
	t.Parallel()

	o, err := safehttp.ParseOutbound([]string{"10.0.0.0/8", "tracker.corp.example"}, "http://user:hunter2@proxy.corp.example:3128")
	if err != nil {
		t.Fatal(err)
	}
	page := func(admin string, o safehttp.Outbound) string {
		t.Helper()
		f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{requireRow("ready")}}}
		srv, app, _, c := setupSite(t, f)
		app.ServerAdmins = []string{admin}
		app.outbound = o
		_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
		return body
	}

	body := page("octo", o)
	inOrder(t, body, `id="setup-outbound"`, "Mergepace may call private addresses",
		"Looser: Mergepace may call these private addresses: 10.0.0.0/8, tracker.corp.example.",
		"Looser: those calls go through the proxy http://proxy.corp.example:3128",
		"Set in the server&#39;s file (outbound)")
	if strings.Contains(body, "hunter2") {
		t.Error("the proxy's password is on the page")
	}

	if body := page("someone-else", o); strings.Contains(body, "setup-outbound") || strings.Contains(body, "10.0.0.0/8") || strings.Contains(body, "proxy.corp") {
		t.Error("someone who doesn't run the server sees the outbound rules")
	}
	if body := page("octo", safehttp.Outbound{}); strings.Contains(body, "setup-outbound") || strings.Contains(body, "private addresses") {
		t.Error("an outbound row with nothing set")
	}
}
