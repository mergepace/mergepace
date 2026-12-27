package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Saving the merge rules changes them in one step: another settings change
// saved while the save is under way (here while the repository's ID is
// read) isn't lost.
func TestMergeRulesSaveKeepsAChangeMadeMeanwhile(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	changed := false
	app.Settings.CurrentID = func(context.Context, string) (string, string) {
		if !changed { // the first read: another change is saved meanwhile
			changed = true
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MaxAgents = 7 }); err != nil {
				t.Error(err)
			}
		}
		return "github", "123"
	}
	v := rulesForm(url.Values{"name": {"Docs"}, "labels": {"docs"}, "lines": {"100"}, "then": {"agent_merges"}})
	v.Set("action", "save")
	if resp, _ := sendMergeConfirmed(t, noFollow(), srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || st.Merge == nil || len(st.Merge.Rules) != 1 || st.MaxAgents != 7 {
		t.Fatalf("saved %+v (merge %+v), want the rule and MaxAgents 7", st, st.Merge)
	}
}

func TestMergeRulesPage(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	code, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42")
	// The default rules are the only_docs set since #137 (they were
	// low_risk, whose line 5 decided #42): its 4 lines leave #42 to
	// "Everything else".
	if code != http.StatusOK || !strings.Contains(body, `class="chip on" aria-pressed="true"`) || !strings.Contains(body, `href="/r/acme/app/rules/merge">Change who may merge</a>`) ||
		!strings.Contains(body, "can&#39;t be merged yet") || !strings.Contains(body, "Everything else") || strings.Contains(body, "Low-risk by agents") {
		t.Fatalf("page: %d\n%s", code, body)
	}

	// A post that changes lines without saving (a preset, Add) saves
	// nothing; the page shows no rule lines to change (Customize does).
	for _, v := range []url.Values{
		{"action": {"preset:people_approve"}, "n": {"0"}, "default_then": {"never"}},
		{"action": {"add"}, "n": {"0"}, "default_then": {"people"}, "default_people": {"1"}},
	} {
		if resp, body := sendMerge(t, c, srv.URL, v); resp.StatusCode != http.StatusOK || !strings.Contains(body, "Not saved yet") || strings.Contains(body, `name="r1_`) {
			t.Fatalf("%s: %d", v.Get("action"), resp.StatusCode)
		}
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("a preset or Add saved")
	}

	// Save a custom rule: docs labelled PRs under 100 lines are merged by agents.
	v := rulesForm(url.Values{"name": {"Docs"}, "labels": {"docs"}, "lines": {"100"}, "then": {"agent_merges"}})
	v.Set("action", "save")
	resp, _ := sendMergeConfirmed(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/r/acme/app/rules?saved=rules&changed=merge") {
		t.Fatalf("save: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || st.Merge == nil || len(st.Merge.Rules) != 1 || st.Merge.Rules[0].When.MaxLines != 100 || st.Merge.Preset != "" {
		t.Fatalf("saved: %+v", st.Merge)
	}
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != true || out["rule_name"] != "Docs" {
		t.Fatalf("custom rule: %v", out)
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?saved=rules"); !strings.Contains(body, "Saved. The next question") || strings.Contains(body, "Nothing changed") {
		t.Fatalf("saved notice:\n%s", body)
	}
	// Saving the same rules again says nothing changed, not "Saved.".
	resp, _ = sendMerge(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=rules&unchanged=1" {
		t.Fatalf("same save: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := get(t, c, srv.URL+resp.Header.Get("Location")); !strings.Contains(body, "Nothing changed.") || strings.Contains(body, "Saved. The next question") {
		t.Fatalf("unchanged notice:\n%s", body)
	}
	// The general Settings page keeps the merge rules, on save and on reset.
	if resp, _ := sendForm(t, c, srv.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("general save: %d", resp.StatusCode)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || st.Label != "ready" {
		t.Fatalf("general save dropped the merge rules: %+v", st)
	}
	sendForm(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}})
	if st, ok := app.Settings.Get("acme/app"); !ok || st.Merge == nil || st.Label != "agent-ready" {
		t.Fatalf("general reset dropped the merge rules: %+v", st)
	}

	// Bad input is explained and not saved.
	for name, r := range map[string]url.Values{
		"bad number": {"lines": {"many"}, "then": {"never"}},
		"no people":  {"then": {"people"}, "people": {"0"}},
		"bad choice": {"ci": {"maybe"}, "then": {"never"}},
		"space":      {"touches": {"a b"}, "only": {"x y"}, "then": {"never"}},
	} {
		v := rulesForm(r)
		v.Set("action", "save")
		resp, body := sendMerge(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity && name != "space" {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
		if name == "space" && resp.StatusCode != http.StatusSeeOther {
			t.Errorf("spaces separate patterns: %d %s", resp.StatusCode, body)
		}
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil {
		t.Fatal("rules lost")
	}

	// Back to the server's rules.
	resp, _ = sendMergeConfirmed(t, c, srv.URL, url.Values{"action": {"reset"}})
	if st, _ := app.Settings.Get("acme/app"); resp.StatusCode != http.StatusSeeOther || st.Merge != nil {
		t.Fatalf("reset: %d %+v", resp.StatusCode, st.Merge)
	}
}

func TestMergeRulesOnlyAdmins(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"write", "admin"} {
		site, app := connectorApp(t, perm)
		browser, _ := signIn(t, site, "good")
		code, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
		if code != http.StatusOK || strings.Contains(body, `value="save_all" class="secondary">Save</button>`) == (perm != "admin") {
			t.Fatalf("%s page: %d", perm, code)
		}
		// The Only another person hint says how builders are found (#1991).
		if !strings.Contains(body, "the people whose agents took a task on the files it changes") || !strings.Contains(body, "not by their own GitHub review") ||
			!strings.Contains(body, "needs another person") || strings.Contains(body, "built outside a claim") {
			t.Errorf("%s page: the Only another person hint is out of date", perm)
		}
		v := rulesForm()
		v.Set("action", "save")
		resp, _ := sendMergeConfirmed(t, browser, site.URL, v)
		want := http.StatusForbidden
		if perm == "admin" {
			want = http.StatusSeeOther
		}
		if resp.StatusCode != want {
			t.Fatalf("%s save: %d", perm, resp.StatusCode)
		}
		if _, saved := app.Settings.Get("acme/app"); saved != (perm == "admin") {
			t.Fatalf("%s saved=%v", perm, saved)
		}
		if code, _ := get(t, browser, site.URL+"/r/other/secret/rules"); code != http.StatusNotFound {
			t.Fatalf("hidden repo: %d", code)
		}
	}
}

// enforcePanelOf is the panel of Merging that has the code host require
// Mergepace's check, as read from the host now.
func enforcePanelOf(t *testing.T, c *http.Client, site, query string) string {
	t.Helper()
	code, _, b := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/enforce?live=1"+query, nil)
	if code != http.StatusOK || !strings.Contains(b, `data-panel="enforce"`) {
		t.Fatalf("the panel: %d\n%s", code, b)
	}
	return b
}

func TestRequireCheck(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	page := func() string {
		app.forgetRequire("acme/app")
		return enforcePanelOf(t, c, srv.URL, "")
	}
	press := func(origin string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings/merge/require", nil)
		req.Header.Set("Origin", origin)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock() }
	if b := page(); !strings.Contains(b, "<strong>Off</strong>") || !strings.Contains(b, "is still possible on GitHub") || !strings.Contains(b, ">Require Mergepace's check</button>") {
		t.Fatalf("not required yet:\n%s", b)
	}
	set(func() {
		h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `"}]}}]`
	})
	if b := page(); !strings.Contains(b, "not tied to the Mergepace app") || !strings.Contains(b, ">Require Mergepace's check</button>") {
		t.Fatal("unpinned requirement not flagged")
	}
	set(func() {
		h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":15368}]}}]`
	})
	if b := page(); !strings.Contains(b, "from another app") || !strings.Contains(b, "nothing can merge") {
		t.Fatal("other app not flagged")
	}
	// Cross-site posts and non-admins are refused.
	if resp, _ := press("https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site: %d", resp.StatusCode)
	}
	// Require asks GitHub again: the pages above left "admin" in the cache,
	// and an admin who lost access is still refused.
	rulesets := func() (created, updated int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.created), len(h.updated)
	}
	set(func() { h.octo = "write" })
	if resp, b := press(srv.URL); resp.StatusCode != http.StatusForbidden || !strings.Contains(b, "Only the repository&#39;s admins") && !strings.Contains(b, "Only the repository's admins") {
		t.Fatalf("non-admin after a cached admin: %d", resp.StatusCode)
	}
	if c, u := rulesets(); c != 0 || u != 0 {
		t.Fatalf("non-admin: %d rulesets created, %d updated", c, u)
	}
	// GitHub can't answer: refused with what to do, never allowed from the
	// cached "admin".
	set(func() { h.octo = "" })
	page()
	set(func() { h.octo = "outage" })
	if resp, b := press(srv.URL); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(b, "Couldn&#39;t check your access with GitHub. Try again in a minute.") {
		t.Fatalf("Require during an outage: %d, want 503 with what to do", resp.StatusCode)
	}
	if c, u := rulesets(); c != 0 || u != 0 {
		t.Fatalf("outage: %d rulesets created, %d updated", c, u)
	}
	set(func() { h.octo = "" })
	// GitHub refuses (no Administration permission): explained, steps shown.
	set(func() { h.ruleset = "403" })
	if resp, b := press(srv.URL); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "Administration: Read and write") || !strings.Contains(b, "Or do it on GitHub yourself") {
		t.Fatalf("refused: %d", resp.StatusCode)
	}
	// The plan doesn't offer it.
	set(func() { h.ruleset = "plan" })
	if b := page(); !strings.Contains(b, "on a paid plan") || strings.Contains(b, ">Require Mergepace's check</button>") {
		t.Fatal("plan limit not explained")
	}
	if resp, b := press(srv.URL); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "paid plan") {
		t.Fatalf("plan press: %d", resp.StatusCode)
	}
	// A ruleset of that name exists (made by hand): it's fixed, not duplicated.
	set(func() { h.ruleset, h.sets = "", `[{"id":5,"name":"`+CheckName+`","source_type":"Repository"}]` })
	if resp, _ := press(srv.URL); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("fix existing: %d", resp.StatusCode)
	}
	h.mu.Lock()
	updated, created := strings.Join(h.updated, ""), len(h.created)
	h.mu.Unlock()
	if !strings.HasPrefix(updated, "PUT ") || !strings.Contains(updated, `"integration_id":99`) || created != 0 {
		t.Fatalf("existing ruleset: %q, %d created", updated, created)
	}
	// Everything else in it is kept: the other check, the review rule, the
	// other branch; it is turned on.
	// Its targets aren't widened: its other rules would apply to main too.
	if !strings.Contains(updated, `"exclude":["~DEFAULT_BRANCH"]`) || strings.Contains(updated, `"include":["refs/heads/release","~DEFAULT_BRANCH"]`) {
		t.Errorf("targets changed: %s", updated)
	}
	for _, keep := range []string{`"context":"CI / test"`, `"type":"pull_request"`, `"refs/heads/release"`, `"enforcement":"active"`, `"strict_required_status_checks_policy":true`} {
		if !strings.Contains(updated, keep) {
			t.Errorf("fixing the ruleset lost %s: %s", keep, updated)
		}
	}
	if strings.Count(updated, CheckName) != 2 { // the ruleset's name and one check, not two checks
		t.Errorf("our check doubled: %s", updated)
	}
	// None exists: one is added, tied to the app, on the default branch.
	set(func() { h.sets, h.rules = "", "" })
	resp, _ := press(srv.URL)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/merging?open=enforce&required=1" {
		t.Fatalf("press: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	h.mu.Lock()
	body := strings.Join(h.created, "")
	h.mu.Unlock()
	if !strings.Contains(body, `"integration_id":99`) || !strings.Contains(body, `"~DEFAULT_BRANCH"`) || !strings.Contains(body, `"enforcement":"active"`) {
		t.Fatalf("ruleset: %s", body)
	}
	if b := page(); !strings.Contains(b, "<strong>On</strong>") || !strings.Contains(b, "To undo it, delete the ruleset \""+CheckName+"\"") {
		t.Fatal("not shown as required, or no way to undo it")
	}
	press(srv.URL) // already required: nothing more
	h.mu.Lock()
	n := len(h.created)
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d rulesets created", n)
	}
}

func TestRequireCheckNeedsSignIn(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	key := testAppKey(t)
	app.App = ghapp.New(99, key, "http://unused.invalid")
	if _, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=more"); strings.Contains(b, ">Require Mergepace's check</button>") || !strings.Contains(b, "Or do it on GitHub yourself") {
		t.Fatal("without sign-in the page offers a button that can't work")
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings/merge/require", nil)
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("without sign-in: %d", resp.StatusCode)
	}
}

// "Let admins merge by hand if Mergepace is down" (trust design, section
// 5): off by default, shown with its "Looser:" line, counted only with
// that line confirmed, and kept to merging pull requests (fail closed).
func TestRequireCheckAdminBypass(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	const looser = "Looser: repository admins can merge without Mergepace's check."
	press := func(form url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings/merge/require", strings.NewReader(form.Encode()))
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		app.forgetRequire("acme/app")
		return resp, string(b)
	}
	writes := func() (created, updated []string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.created), slices.Clone(h.updated)
	}
	b := enforcePanelOf(t, c, srv.URL, "")
	if !strings.Contains(b, `name="admin_bypass" value="1">`) || strings.Contains(b, `name="admin_bypass" value="1" checked`) ||
		!strings.Contains(b, "If Mergepace is down") || !strings.Contains(b, "Let admins merge by hand") || !strings.Contains(b, looser) {
		t.Fatalf("the choice, off, with its Looser: line:\n%s", b)
	}
	if !strings.Contains(b, "this keeps them to merging pull requests: they can't push to the default branch directly any more") {
		t.Fatalf("the page doesn't say a wider admin bypass is narrowed:\n%s", b)
	}
	// The panel always shows the Looser: line. On Setup it hides only while
	// the box is unticked (app.css), so a browser without :has() still shows
	// it. It's always sent back as confirm.
	if !strings.Contains(b, `name="confirm" value="`+looserKey([]string{looser})+`"`) {
		t.Fatalf("the Looser: line isn't sent back:\n%s", b)
	}
	if css, err := os.ReadFile("static/app.css"); err != nil ||
		!strings.Contains(string(css), ".admin-bypass:has(input[name=admin_bypass]:not(:checked)) .looser { display: none; }") ||
		strings.Contains(string(css), ".admin-bypass .looser { display: none; }") {
		t.Fatalf("app.css doesn't hide the Looser: line only while unticked: %v", err)
	}
	// Ticked without the Looser: line confirmed: nothing at all is changed.
	if resp, b := press(url.Values{"admin_bypass": {"1"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "Nothing was changed") {
		t.Fatalf("unconfirmed: %d", resp.StatusCode)
	}
	if cr, up := writes(); len(cr) != 0 || len(up) != 0 {
		t.Fatalf("unconfirmed: wrote %q %q", cr, up)
	}
	// Confirmed: the check is required, then admins get a bypass for
	// merging pull requests only.
	h.mu.Lock()
	h.sets = `[{"id":5,"name":"` + CheckName + `","source_type":"Repository"}]`
	h.mu.Unlock()
	resp, _ := press(url.Values{"admin_bypass": {"1"}, "confirm": {looser}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/merging?open=enforce&required=1&bypass=1" {
		t.Fatalf("confirmed: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, up := writes()
	if len(up) != 2 || strings.Contains(up[0], "RepositoryRole") ||
		!strings.Contains(up[1], `{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}`) {
		t.Fatalf("writes: %q", up)
	}
	if b := enforcePanelOf(t, c, srv.URL, "&required=1&bypass=1"); !strings.Contains(b, "Admins can still merge by hand if Mergepace is down") {
		t.Fatal("done line doesn't say admins can merge by hand")
	}
	// Unticked, as before: no bypass.
	h.mu.Lock()
	h.kept, h.updated, h.rules = "", nil, ""
	h.mu.Unlock()
	if resp, _ := press(url.Values{}); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/merging?open=enforce&required=1" {
		t.Fatalf("unticked: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, up := writes(); len(up) != 1 || strings.Contains(up[0], "RepositoryRole") {
		t.Fatalf("unticked wrote a bypass: %q", up)
	}
	// GitHub keeps the bypass for direct pushes too: it is taken out again,
	// and the page says nothing was changed.
	h.mu.Lock()
	h.always, h.updated = true, nil
	h.mu.Unlock()
	resp, b = press(url.Values{"admin_bypass": {"1"}, "confirm": {looser}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "couldn&#39;t limit the bypass to merging pull requests") ||
		!strings.Contains(b, "push to the repository&#39;s default branch directly") || strings.Contains(b, "push to the main branch") {
		t.Fatalf("not kept to pull requests: %d\n%s", resp.StatusCode, b)
	}
	h.mu.Lock()
	kept := h.kept
	h.mu.Unlock()
	if kept != "[]" {
		t.Fatalf("bypass left in place: %s", kept)
	}
	// Admins could already get around the rule for direct pushes, and
	// GitHub won't narrow it: the rule is put back as it was, and the page
	// says admins still can push directly, and how to stop that.
	const wide = `[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"}]`
	h.mu.Lock()
	h.kept, h.updated = wide, nil
	h.mu.Unlock()
	resp, b = press(url.Values{"admin_bypass": {"1"}, "confirm": {looser}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "admins can still push to the repository&#39;s default branch directly, as before") ||
		strings.Contains(b, "didn&#39;t add it") {
		t.Fatalf("was wide: %d\n%s", resp.StatusCode, b)
	}
	h.mu.Lock()
	kept = h.kept
	h.mu.Unlock()
	if !strings.Contains(kept, `"always"`) {
		t.Fatalf("old list not put back: %s", kept)
	}
}

// A preset's lines typed over on the page keep the hidden preset field,
// but the rules saved are no longer that preset's, so they are saved
// without its name; the preset's own lines keep it.
func TestHandEditedPresetDropsName(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	pre, _ := mergerule.Preset("small_changes")
	form := func(edit bool) url.Values {
		v := url.Values{"n": {fmtInt(len(pre.Rules))}, "preset": {"small_changes"}, "action": {"save"}}
		for i, r := range pre.Rules {
			n := "r" + fmtInt(i+1) + "_"
			v.Set(n+"name", r.Name)
			v.Set(n+"touches", strings.Join(r.When.Touches, " "))
			v.Set(n+"only", strings.Join(r.When.OnlyIn, " "))
			if r.When.MaxLines > 0 {
				v.Set(n+"lines", fmtInt(r.When.MaxLines))
			}
			if r.When.MaxFiles > 0 {
				v.Set(n+"files", fmtInt(r.When.MaxFiles))
			}
			v.Set(n+"labels", strings.Join(r.When.Labels, ","))
			v.Set(n+"ci", r.When.CI)
			v.Set(n+"alerts", r.When.Alerts)
			v.Set(n+"by", r.When.OpenedBy)
			if r.When.OutsidePaths {
				v.Set(n+"outside", "1")
			}
			v.Set(n+"then", r.Then.Kind)
			v.Set(n+"people", fmtInt(max(r.Then.People, 1)))
			v.Set(n+"reviewers", fmtInt(max(r.Then.Reviewers, 1)))
		}
		d := pre.Default
		v.Set("default_then", d.Kind)
		v.Set("default_people", fmtInt(max(d.People, 1)))
		v.Set("default_reviewers", fmtInt(max(d.Reviewers, 1)))
		if edit {
			v.Set("r1_name", "Typed over")
		}
		return v
	}
	for _, tc := range []struct {
		edit bool
		want string
	}{{true, ""}, {false, "small_changes"}} {
		if resp, body := sendMergeConfirmed(t, c, srv.URL, form(tc.edit)); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("edit %v: %d %s", tc.edit, resp.StatusCode, body)
		}
		st, _ := app.Settings.Get("acme/app")
		if st.Merge == nil || st.Merge.Preset != tc.want {
			t.Fatalf("edit %v: saved %+v", tc.edit, st.Merge)
		}
	}
}

// Entries found in the repository's own files join the risky-files list
// in force (ui design, "Lists found in each repository"): a pull request
// touching one gets the Risky files outcome, a task touching one is strong,
// and the repository's risky_found_off removes only the entries it names.
func TestFoundEntriesJoinTheRiskyList(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"ledger/books.go", "web/app.ts", "CODEOWNERS"}}, "/ledger/ @acme/money\n"}
	h.mu.Lock()
	h.files = `[{"filename":"ledger/books.go"}]`
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["rule_name"] != mergerule.LineRisky || !strings.Contains(str(out["needs"]), "1 person") {
		t.Fatalf("a found entry: %v", out)
	}
	if got := route.TaskTier(nil, []string{"ledger/books.go"}, app.RiskyPaths(context.Background(), "acme/app"), "", ""); got != route.TierStrong {
		t.Errorf("task tier %q, want strong", got)
	}
	if !slices.Contains(app.RiskyPaths(context.Background(), "acme/app"), "CODEOWNERS") {
		t.Errorf("risky paths %v", app.RiskyPaths(context.Background(), "acme/app"))
	}
	// The rules form shows (and a save keeps) the lines as saved: found
	// entries are joined only where the rules are used.
	saved, err := app.repoConfigSaved(context.Background(), "acme/app")
	if err != nil || slices.Contains(saved.Merge.RiskyPaths(), "ledger/**") {
		t.Errorf("saved rules have the found entry: %v %v", err, saved.Merge.RiskyPaths())
	}

	// Turned off: only that entry.
	st := settings.From("acme/app", app.Settings.Base)
	st.RiskyFoundOff, st.UpdatedAt = []string{"ledger/**"}, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["rule_name"] == mergerule.LineRisky || out["outcome"].(map[string]any)["kind"] != mergerule.ReviewerAgent {
		t.Fatalf("turned off: %v", out)
	}
	if got := route.TaskTier(nil, []string{"ledger/books.go"}, app.RiskyPaths(context.Background(), "acme/app"), "", ""); got == route.TierStrong {
		t.Error("a task touching a turned-off entry is still strong")
	}
	if !slices.Contains(app.RiskyPaths(context.Background(), "acme/app"), "CODEOWNERS") {
		t.Errorf("turning one off dropped another: %v", app.RiskyPaths(context.Background(), "acme/app"))
	}
}

// The Rules page's open pull requests list decides as the rules in force
// do: with the found entries joined in, minus risky_found_off.
func TestRulesPageListSeesFoundEntries(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, _, now, _, page, _ := rulesSite(t, src)
	app.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"ledger/books.go", "web/app.ts", "CODEOWNERS"}}, "/ledger/ @acme/money\n"}
	keepFacts(app, 42, "abc123", mergerule.Facts{Files: []string{"ledger/books.go"}, Lines: 3, CI: mergerule.Passing}, now.Now())
	if r := prRow(t, page("/r/acme/app/rules?open=more"), 42); !strings.Contains(r, "Risky files") {
		t.Errorf("a found entry: %s", r)
	}

	st := settings.From("acme/app", app.Settings.Base)
	st.RiskyFoundOff, st.UpdatedAt = []string{"ledger/**"}, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if r := prRow(t, page("/r/acme/app/rules?open=more"), 42); strings.Contains(r, "Risky files") || !strings.Contains(strings.ToLower(r), "reviewer agent") {
		t.Errorf("turned off: %s", r)
	}
}

// #2101: when GitHub's rate limit refused the read of which checks the
// base branch requires, a refused answer says to wait, not to check the
// App's permissions.
func TestRequiredWhy(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		who  prWho
		want string
	}{
		{prWho{}, ""},
		{prWho{requiredUnread: true}, requiredUnreadWhy},
		{prWho{requiredLimited: true}, requiredLimitedWhy},
	} {
		if got := requiredWhy(c.who); got != c.want {
			t.Errorf("%+v: %q, want %q", c.who, got, c.want)
		}
	}
	if !strings.Contains(requiredLimitedWhy, "Try again in a few minutes") || strings.Contains(requiredLimitedWhy, "permission") {
		t.Errorf("rate limited: %q", requiredLimitedWhy)
	}
}

// #154: with merge.agent_checks on, a pull request merges only once every
// check reported on its head passed. None reported, one failed, reports on
// an older commit (stale after a push) or checks that can't be read keep
// it from merging; the code host's CI still decides first.
func TestAgentChecksRequiredByTheRules(t *testing.T) {
	t.Parallel()
	srv, app, h := mergeSite(t)
	mem := &agentChecksMem{}
	app.AgentChecks = mem
	useRules(t, app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}, AgentChecks: true})
	ask := func() map[string]any {
		t.Helper()
		app.forgetMerge("acme/app")
		_, out := canMerge(t, srv.URL, 42)
		return out
	}

	if out := ask(); out["allowed"] == true || !strings.Contains(str(out["needs"]), "report the checks it ran") {
		t.Fatalf("none reported: %v", out)
	}
	// Reports on an earlier commit (the head before a push) don't count.
	ctx := context.Background()
	if err := mem.ReportAgentChecks(ctx, "acme/app", 42, "0ld0ld", "octo/builder-a", []store.AgentCheck{{Name: "tests", Passed: true}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if out := ask(); out["allowed"] == true || strings.Contains(str(out["why"]), "Agent checks on") {
		t.Fatalf("stale report: %v", out)
	}
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"vet","result":"passed"},{"name":"tests","result":"failed","summary":"2 failed"}]`); code != http.StatusOK {
		t.Fatalf("report: %d %v", code, out)
	}
	out := ask()
	if out["allowed"] == true || !strings.Contains(str(out["needs"]), "Agent checks failed on this commit: `tests`.") ||
		!strings.Contains(str(out["why"]), "`vet` passed; `tests` failed") {
		t.Fatalf("one failed: %v", out)
	}
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"tests","result":"passed"}]`); code != http.StatusOK {
		t.Fatalf("report again: %d %v", code, out)
	}
	if out := ask(); out["allowed"] != true || !strings.Contains(str(out["why"]), "and agent checks pass") {
		t.Fatalf("all passed: %v", out)
	}
	// They never stand in for CI: failing tests still block.
	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	if out := ask(); out["allowed"] == true {
		t.Fatalf("CI red, checks passed: %v", out)
	}
	h.mu.Lock()
	h.ci = "success"
	h.mu.Unlock()
	// Checks that can't be read count as not passed (fail closed).
	mem.mu.Lock()
	mem.err = errors.New("database down")
	mem.mu.Unlock()
	if out := ask(); out["allowed"] == true || !strings.Contains(str(out["needs"]), "can't read the checks") {
		t.Fatalf("unreadable: %v", out)
	}
	// No database at all: a report is refused, and nothing merges.
	app.AgentChecks = nil
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"tests","result":"passed"}]`); code != http.StatusServiceUnavailable || !strings.Contains(str(out["error"]), "no database") {
		t.Fatalf("no database: %d %v", code, out)
	}
	if out := ask(); out["allowed"] == true {
		t.Fatalf("no database, rule on: %v", out)
	}
}

// merge.agent_checks is a checkbox in the rules page's advanced options
// (#154): it saves, a preset keeps it as ticked, and turning it off saves
// only once its "Looser:" line is confirmed.
func TestRulesAgentChecks(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	form := func(on bool) url.Values {
		v := rulesForm()
		v.Set("action", "save")
		if on {
			v.Set("agent_checks", "1")
		}
		return v
	}
	saved := func() bool {
		st, _ := app.Settings.Get("acme/app")
		return st.Merge != nil && st.Merge.AgentChecks
	}
	if resp, _ := sendMergeConfirmed(t, c, srv.URL, form(true)); resp.StatusCode != http.StatusSeeOther || !saved() {
		t.Fatalf("turn on: %d, saved %v", resp.StatusCode, saved())
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `name="agent_checks" value="1" checked`) {
		t.Fatal("the box isn't ticked after the save")
	}
	v := rulesForm()
	v.Set("action", "preset:people_approve")
	v.Set("agent_checks", "1")
	if _, body := sendMerge(t, c, srv.URL, v); !strings.Contains(body, `name="agent_checks" value="1" checked`) {
		t.Fatalf("a preset cleared the box:\n%s", body)
	}
	// Off is looser: nothing is saved until the line is confirmed.
	resp, body := sendMerge(t, c, srv.URL, form(false))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Looser: a pull request no longer needs the checks agents report on it to pass.") || !saved() {
		t.Fatalf("turn off unconfirmed: %d, saved %v", resp.StatusCode, saved())
	}
	if resp, _ := sendMergeConfirmed(t, c, srv.URL, form(false)); resp.StatusCode != http.StatusSeeOther || saved() {
		t.Fatalf("turn off confirmed: %d, saved %v", resp.StatusCode, saved())
	}
}
