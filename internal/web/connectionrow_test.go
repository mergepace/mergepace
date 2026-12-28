package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// connSite is a Agents page signed in as octo (an admin), with two
// connections of a kind that takes a pasted token: a builder (l-b) and a
// reviewer (l-r), both running as mallory.
func connSite(t *testing.T) (site string, app *Server, db *startsDB, browser *http.Client, set func(string)) {
	t.Helper()
	srv, app, db, browser, set := runsAsSite(t)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	kinds := new(launcher.Registry)
	kinds.Register(&launcher.Fake{KindName: "pasted", Pasted: true})
	kinds.Register(&launcher.Fake{KindName: "made"})
	app.Launch.Sealer, app.Launch.Kinds = sealer, kinds
	db.mu.Lock()
	db.saved = map[string]launcher.Launcher{
		"l-b": {ID: "l-b", Repo: "acme/app", Kind: "pasted", Role: launcher.RoleBuilder, Tier: "standard", URL: fakeURL,
			RunsAs: "mallory", RunsAsID: 9, CreatedBy: "mallory", CreatedByID: 9, Sealed: sealer.Seal("l-b", "tok-old-b")},
		"l-r": {ID: "l-r", Repo: "acme/app", Kind: "pasted", Role: launcher.RoleReviewer, Tier: "standard", URL: fakeURL,
			RunsAs: "mallory", RunsAsID: 9, CreatedBy: "mallory", CreatedByID: 9, Sealed: sealer.Seal("l-r", "tok-old-r")},
	}
	db.mu.Unlock()
	return srv.URL, app, db, browser, set
}

// connOf is launcher id as saved now.
func connOf(t *testing.T, db *startsDB, id string) launcher.Launcher {
	t.Helper()
	db.mu.Lock()
	defer db.mu.Unlock()
	l, ok := db.saved[id]
	if !ok {
		t.Fatalf("launcher %s is gone", id)
	}
	return l
}

// changeForm is the Change form of launcher id over htmx, unescaped.
func changeForm(t *testing.T, browser *http.Client, site, id string) string {
	t.Helper()
	code, body := getHX(t, browser, site+"/r/acme/app/agents/launcher-change?launcher="+id)
	if code != http.StatusOK {
		t.Fatalf("form: %d\n%s", code, body)
	}
	return html.UnescapeString(body)
}

// formValue is the value of the hidden field name in body.
func formValue(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s in\n%s", name, body)
	}
	return m[1]
}

// #3310: each connection row has Test, Pause and Change, and Change opens
// one form: what it starts, its tier, the account it runs as (picked from
// the ones Mergepace knows) and a new token, never the old one.
func TestConnectionChangeForm(t *testing.T) {
	t.Parallel()
	site, _, _, browser, set := connSite(t)

	_, page := getTeam(t, browser, site+"/r/acme/app/agents")
	for _, w := range []string{`hx-get="/r/acme/app/agents/launcher-change?launcher=l-r"`, `aria-label="Test Reviewer · standard"`, `aria-label="Pause l-r"`, `>Change<span class="sr-only"> Reviewer · standard</span>`} {
		if !strings.Contains(html.UnescapeString(page), w) {
			t.Errorf("the row lacks %q", w)
		}
	}

	form := changeForm(t, browser, site, "l-r")
	for _, w := range []string{
		`<legend>It starts</legend>`, `type="checkbox" name="role" value="reviewer" checked`, `type="checkbox" name="role" value="builder">`,
		`<legend>Task size</legend>`, `name="tier" value="standard" checked`, `name="tier" value="strong">`, "Security and sensitive code",
		`<option value="octo">octo (you)</option>`, `<option value="mallory" selected>mallory</option>`,
		"Builders run as mallory, so a reviewer on another account makes 2-reviewer rules possible.",
		`name="token" type="password"`, "never shown again", `id="change-ask-l-r"`, ">Save<",
		"Remove this connection", "Reviewers stop starting: no other connection starts them.",
	} {
		if !strings.Contains(form, w) {
			t.Errorf("the form lacks %q", w)
		}
	}
	if strings.Contains(form, "tok-old") || regexp.MustCompile(`name="token"[^>]*value=`).MatchString(form) {
		t.Error("the form shows the old token")
	}
	if strings.Contains(form, "l-r</") || strings.Contains(form, "Remove l-r") {
		t.Error("the form names the connection by its ID")
	}

	// Without script: the Agents page.
	if code, _ := postPage(t, browser, site, "/r/acme/app/agents/launcher-change", nil); code == http.StatusOK {
		t.Error("an empty post was taken")
	}
	req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/agents/launcher-change?launcher=l-r", nil)
	cc := *browser
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/agents?open=connections" {
		t.Errorf("a page load: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Write access only: the form is refused (asked fresh), and then the
	// row has no Change.
	set("write")
	if form := changeForm(t, browser, site, "l-r"); strings.Contains(form, `name="tier"`) || !strings.Contains(form, "Only the admins") {
		t.Errorf("a person without admin access gets the form:\n%s", form)
	}
	_, page = getTeam(t, browser, site+"/r/acme/app/agents")
	if strings.Contains(page, "/agents/launcher-change") {
		t.Error("a person without admin access sees Change")
	}
}

// #3310: a change that lets nothing more through saves at once and says
// what changed; one that lets more through lists every looser line and
// saves nothing until the yes button sends those exact lines; the account it
// runs as makes the person who saved it its maker; each part goes in What
// happened.
func TestConnectionChangeSaves(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := connSite(t)
	const path = "/r/acme/app/agents/launcher-change"
	v := func() string { return formValue(t, changeForm(t, browser, site, "l-r"), "v") }

	// Lower: saved at once, the row says what changed.
	code, hd, body := postHX(t, browser, site, path, url.Values{"launcher": {"l-r"}, "v": {v()}, "role": {"reviewer"}, "tier": {"light"}, "runs_as": {"mallory"}})
	onlyRow(t, code, hd, body, "Saved: tier Standard → Light.")
	if l := connOf(t, db, "l-r"); launcher.TierOf(l) != "light" {
		t.Fatalf("tier %q, want light", l.Tier)
	}

	// Looser: every line, nothing saved.
	ver := v()
	looser := url.Values{"launcher": {"l-r"}, "v": {ver}, "role": {"reviewer", "planner"}, "tier": {"strong"}, "runs_as": {"octo"}}
	code, hd, body = postHX(t, browser, site, path, looser)
	body = html.UnescapeString(body)
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-ask-l-r" || hd.Get("HX-Reswap") != "innerHTML" {
		t.Fatalf("looser: %d %v\n%s", code, hd, body)
	}
	for _, w := range []string{
		"Looser:</strong> It starts the planner too.",
		"Looser:</strong> Tier Light → Strong: it gets bigger tasks (Security and sensitive code).",
		"Looser:</strong> Reviewer approvals from this connection now count as another reviewer: it runs as octo, builders run as mallory.",
		">Let it do more<", "Keep it as it is",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the card lacks %q:\n%s", w, body)
		}
	}
	if l := connOf(t, db, "l-r"); launcher.TierOf(l) != "light" || l.RunsAs != "mallory" || l.ServesRole(launcher.RolePlanner) {
		t.Fatalf("saved before the yes button: %+v", l)
	}
	confirm := formValue(t, body, "confirm")

	// the yes button for other lines (fewer than now get looser): asked again.
	fewer := url.Values{"launcher": {"l-r"}, "v": {ver}, "role": {"reviewer", "planner", "builder"}, "tier": {"strong"}, "runs_as": {"octo"}, "confirm": {confirm}}
	if _, hd, _ := postHX(t, browser, site, path, fewer); hd.Get("HX-Retarget") != "#change-ask-l-r" || launcher.TierOf(connOf(t, db, "l-r")) != "light" {
		t.Fatal("a confirmation for other lines saved")
	}

	looser.Set("confirm", confirm)
	code, hd, body = postHX(t, browser, site, path, looser)
	onlyRow(t, code, hd, html.UnescapeString(body), "Saved: it starts reviewers → reviewers and the planner; tier Light → Strong; runs as mallory → octo.")
	l := connOf(t, db, "l-r")
	if !slices.Equal(l.Serves(), []launcher.Role{launcher.RoleReviewer, launcher.RolePlanner}) || l.Tier != "strong" || l.RunsAs != "octo" || l.RunsAsID != 1 ||
		l.CreatedBy != "octo" || l.CreatedByID != 1 {
		t.Fatalf("after the yes button: %+v", l)
	}
	kinds := map[string]string{}
	for _, e := range launcherEvents(app) {
		if e.Launcher == "l-r" && e.Agent == "octo" {
			kinds[e.Kind] = e.Detail
		}
	}
	if !strings.HasSuffix(kinds[events.LauncherTierChanged], ": now strong") || kinds[events.LauncherRolesChanged] == "" ||
		!strings.HasSuffix(kinds[events.LauncherRunsAsChanged], ": now runs as octo (was mallory)") {
		t.Errorf("What happened: %v", kinds)
	}

	// The same choices again: nothing to save.
	same := url.Values{"launcher": {"l-r"}, "v": {v()}, "role": {"planner", "reviewer"}, "tier": {"strong"}, "runs_as": {"octo"}}
	code, hd, body = postHX(t, browser, site, path, same)
	onlyRow(t, code, hd, body, connNothing)
}

// #3310: a Save refuses, and saves nothing, what the form doesn't offer, a
// form made before someone else's change, a change landing meanwhile,
// people without admin access and keys.
func TestConnectionChangeRefuses(t *testing.T) {
	t.Parallel()
	site, _, db, browser, set := connSite(t)
	const path = "/r/acme/app/agents/launcher-change"
	before := connOf(t, db, "l-r")
	ver := formValue(t, changeForm(t, browser, site, "l-r"), "v")
	ok := url.Values{"launcher": {"l-r"}, "v": {ver}, "role": {"reviewer"}, "tier": {"light"}, "runs_as": {"mallory"}}
	with := func(k string, vs ...string) url.Values {
		out := url.Values{}
		for kk, vv := range ok {
			out[kk] = slices.Clone(vv)
		}
		if vs == nil {
			out.Del(k)
		} else {
			out[k] = vs
		}
		return out
	}
	unchanged := func(what string) {
		t.Helper()
		if l := connOf(t, db, "l-r"); !slices.Equal(l.Serves(), before.Serves()) || l.Tier != before.Tier || l.RunsAs != before.RunsAs || !slices.Equal(l.Sealed, before.Sealed) {
			t.Fatalf("%s saved: %+v", what, l)
		}
	}
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"no role":         {with("role"), "Pick at least one thing it starts."},
		"unknown role":    {with("role", "boss"), "Pick what it starts again"},
		"unknown tier":    {with("tier", "huge"), "Pick the tier again"},
		"unknown account": {with("runs_as", "eve"), "Pick the account it runs as again"},
		"token in parts":  {with("token", "tok new"), "again, on one line"},
		"several roles, no account": {func() url.Values {
			f := with("runs_as", "")
			f["role"] = []string{"builder", "reviewer"}
			return f
		}(), "Pick the account it runs as again"},
	} {
		code, hd, body := postHX(t, browser, site, path, c.form)
		if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-ask-l-r" || !strings.Contains(html.UnescapeString(body), c.want) {
			t.Errorf("%s: %d %v\n%s", name, code, hd, body)
		}
		if strings.Contains(body, "tok new") {
			t.Errorf("%s: the answer repeats the token", name)
		}
		unchanged(name)
	}

	// Someone changed it since the form was made: the form again, as it
	// is now.
	code, hd, body := postHX(t, browser, site, path, with("v", "0"))
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-body-l-r" || !strings.Contains(body, connChangedMeanwhile) || !strings.Contains(body, `name="tier"`) {
		t.Errorf("stale form: %d %v\n%s", code, hd, body)
	}
	unchanged("a stale form")

	// A change landing between the read and the save: refused, not
	// written over.
	db.mu.Lock()
	db.beforeChange = func() {
		db.mu.Lock()
		l := db.saved["l-r"]
		l.Tier = "strong"
		db.saved["l-r"] = l
		db.beforeChange = nil
		db.mu.Unlock()
	}
	db.mu.Unlock()
	if _, hd, body := postHX(t, browser, site, path, ok); hd.Get("HX-Retarget") != "#change-ask-l-r" || !strings.Contains(body, "changed since you opened") || connOf(t, db, "l-r").Tier != "strong" {
		t.Errorf("a change meanwhile: %v %s, tier %q", hd, body, connOf(t, db, "l-r").Tier)
	}
	db.mu.Lock()
	db.saved["l-r"] = before
	db.mu.Unlock()

	// Write access only, and a key.
	set("write")
	if code, _, body := postHX(t, browser, site, path, ok); code != http.StatusOK || !strings.Contains(body, "Only the admins") {
		t.Errorf("write access: %d %s", code, body)
	}
	unchanged("write access")
	set("admin")
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(ok.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a key: %d", resp.StatusCode)
	}
	unchanged("a key")
}

// #3310: a new token is sealed under the connection's ID and never shown
// again; the old one is never shown.
func TestConnectionChangeToken(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := connSite(t)
	ver := formValue(t, changeForm(t, browser, site, "l-b"), "v")
	code, hd, body := postHX(t, browser, site, "/r/acme/app/agents/launcher-change",
		url.Values{"launcher": {"l-b"}, "v": {ver}, "role": {"builder"}, "tier": {"standard"}, "runs_as": {"mallory"}, "token": {" tok-new-secret "}})
	onlyRow(t, code, hd, body, "Saved: new token. Press Test")
	if strings.Contains(body, "tok-new-secret") || strings.Contains(body, "tok-old") {
		t.Fatalf("the answer shows a token:\n%s", body)
	}
	l := connOf(t, db, "l-b")
	if plain, err := app.Launch.Sealer.Open("l-b", l.Sealed); err != nil || plain != "tok-new-secret" {
		t.Fatalf("the saved token opens as %q, %v", plain, err)
	}
	// What happened records the replaced token, with no token in it (#3932).
	var replaced int
	for _, e := range launcherEvents(app) {
		if e.Kind == events.LauncherSecretReplaced {
			replaced++
			if e.Launcher != "l-b" || strings.Contains(e.Detail, "tok-") {
				t.Errorf("replaced-token event %+v", e)
			}
		}
	}
	if replaced != 1 {
		t.Errorf("%d replaced-token events, want 1", replaced)
	}
	if form := changeForm(t, browser, site, "l-b"); strings.Contains(form, "tok-") {
		t.Error("the form shows a token after the change")
	}
	// A kind whose secret Mergepace makes: no token field, and one sent is
	// refused.
	db.mu.Lock()
	m := db.saved["l-b"]
	m.Kind = "made"
	db.saved["l-b"] = m
	db.mu.Unlock()
	form := changeForm(t, browser, site, "l-b")
	if strings.Contains(form, `name="token"`) {
		t.Error("a made secret's kind offers a token")
	}
	code, hd, body = postHX(t, browser, site, "/r/acme/app/agents/launcher-change",
		url.Values{"launcher": {"l-b"}, "v": {formValue(t, form, "v")}, "role": {"builder"}, "tier": {"standard"}, "runs_as": {"mallory"}, "token": {"x"}})
	if hd.Get("HX-Retarget") != "#change-ask-l-b" || !strings.Contains(body, "takes no token") || !slices.Equal(connOf(t, db, "l-b").Sealed, l.Sealed) {
		t.Errorf("a token for a made secret: %d %v %s", code, hd, body)
	}
}

// connLooser lists every line that gets looser, and nothing for a change
// that lets less through.
func TestConnLooser(t *testing.T) {
	t.Parallel()
	b := launcher.Launcher{ID: "l-b", Role: launcher.RoleBuilder, RunsAs: "octo"}
	r := launcher.Launcher{ID: "l-r", Role: launcher.RoleReviewer, RunsAs: "octo"}
	all := []launcher.Launcher{b, r}
	with := func(l launcher.Launcher, f func(*launcher.Launcher)) launcher.Launcher { f(&l); return l }
	for name, c := range map[string]struct {
		was, now launcher.Launcher
		want     []string
	}{
		"nothing":                      {r, r, nil},
		"tier down":                    {with(r, func(l *launcher.Launcher) { l.Tier = "strong" }), with(r, func(l *launcher.Launcher) { l.Tier = "light" }), nil},
		"a role off":                   {with(r, func(l *launcher.Launcher) { l.Roles = []launcher.Role{launcher.RoleReviewer, launcher.RolePlanner} }), r, nil},
		"tier up":                      {r, with(r, func(l *launcher.Launcher) { l.Tier = "strong" }), []string{"Tier Standard → Strong: it gets bigger tasks (Security and sensitive code)."}},
		"an unknown tier counts as up": {r, with(r, func(l *launcher.Launcher) { l.Tier = "huge" }), []string{"Tier Standard → huge: it gets bigger tasks ()."}},
		"roles on": {r, with(r, func(l *launcher.Launcher) {
			l.Roles = []launcher.Role{launcher.RoleReviewer, launcher.RolePlanner, launcher.RoleImprover}
		}), []string{"It starts the planner too.", "It starts the improver too."}},
		"another reviewer": {r, with(r, func(l *launcher.Launcher) { l.RunsAs = "mona" }),
			[]string{"Reviewer approvals from this connection now count as another reviewer: it runs as mona, builders run as octo."}},
		"the builders' account again": {with(r, func(l *launcher.Launcher) { l.RunsAs = "mona" }), r, nil},
		"reviewing its own builds": {with(b, func(l *launcher.Launcher) { l.RunsAs = "mona" }), with(b, func(l *launcher.Launcher) {
			l.RunsAs, l.Roles = "mona", []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
		}), []string{"It starts reviewers too."}},
	} {
		if got := connLooser(c.was, c.now, all); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if connConfirm([]string{"a", "b"}) == connConfirm([]string{"a"}) || connConfirm([]string{"ab"}) == connConfirm([]string{"a", "b"}) {
		t.Error("two sets of lines confirm alike")
	}
}

// #3056: a connection paused by a paused agent says so and offers no
// Resume (pressing it would be refused); a paused connection keeps the
// cause of its failed test.
func TestConnectionRowPaused(t *testing.T) {
	t.Parallel()
	app, u, db := launcherServer(t)
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now().UTC()
	held := sealedLauncher(t, app, "l-1", "acme/app")
	held.Paused = true
	own := sealedLauncher(t, app, "l-2", "acme/app")
	own.Paused = true
	db.saved["l-1"], db.saved["l-2"] = held, own
	db.starts = append(db.starts, launcher.Start{ID: "s-0000000001", Repo: "acme/app", LauncherID: "l-2", Rule: testRule, At: now.Add(-time.Minute), Result: launcher.ResultFailed, Role: launcher.RoleBuilder})
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) {
		s.PausedAgents = []settings.AgentPause{{Name: "builder-a", By: "octo", Since: now, Launcher: "l-1"}}
	}); err != nil {
		t.Fatal(err)
	}
	rows := app.launcherStatuses(context.Background(), "acme/app", now)
	byID := map[string]agentStatus{}
	for _, r := range rows {
		byID[r.Name] = r
	}
	if r := byID["l-1"]; r.Status != statusPaused || r.Detail != "Paused with builder-a · Resume the agent" {
		t.Errorf("held row: %q %q", r.Status, r.Detail)
	}
	if r := byID["l-2"]; r.Status != statusPaused || r.Detail != launcherPausedText || len(r.Also) == 0 || !strings.HasPrefix(r.Also[0], statusTestFailed+": ") {
		t.Errorf("paused after a failed test: %q %q %q", r.Status, r.Detail, r.Also)
	}

	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	if !strings.Contains(body, "Paused with builder-a · Resume the agent") || strings.Contains(body, `aria-label="Resume l-1"`) {
		t.Error("the held row offers Resume or doesn't say why it's paused")
	}
	if !strings.Contains(body, `aria-label="Resume l-2"`) {
		t.Error("a connection an admin paused has no Resume")
	}
	if (agentRow{IsLauncher: true, Paused: true, Detail: launcherPausedText}).HeldByAgent() ||
		!(agentRow{IsLauncher: true, Paused: true, Detail: "x", Also: []string{"Paused with a · Resume the agent"}}).HeldByAgent() {
		t.Error("HeldByAgent reads the wrong rows")
	}
}

// #3072: a test of a working connection doesn't say it starts agents
// again, and the Test button waits while a test runs.
func TestConnectionTestNotice(t *testing.T) {
	t.Parallel()
	app, u, db := launcherServer(t)
	app.Launch.testNow = true
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	code, hd, body := postHX(t, http.DefaultClient, site, "/r/acme/app/agents/test", url.Values{"launcher": {"l-1"}})
	onlyRow(t, code, hd, body, testedWorkingNotice)
	if strings.Contains(body, "starts agents again") {
		t.Errorf("a working connection's test says it starts again:\n%s", body)
	}
	if !strings.Contains(body, `disabled title="A test is running`) || !strings.Contains(body, ">Testing…</button>") {
		t.Errorf("Test doesn't wait while the test runs:\n%s", body)
	}
}
