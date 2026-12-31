package web

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// phonePage is one app page the phone and browser pass opens (#199,
// docs/design/app/README.md "Accessibility"). tabs is true when the page has
// the repository tabs, which a phone shows as a bar at the bottom.
type phonePage struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Tabs bool   `json:"tabs"`
}

// phonePages are every app page: Today, Work, a task page, First run, Agents,
// Knowledge, Merging, Report, Settings, the Going away dialog, the parts page and a few
// side panels over their page.
var phonePages = []phonePage{
	{"Today", "/r/acme/app/today", true},
	{"Work", "/r/acme/app/tasks", true},
	{"Task page", "/r/acme/app/task/%2341", true},
	{"First run", "/settings?repo=acme/app&open=setup", true},
	{"Agents", "/r/acme/app/agents", true},
	{"Panel with agents", "/r/acme/app/agents?open=builders", true},
	{"Panel with connections", "/r/acme/app/agents?open=connections", true},
	{"Panel that adds an agent", "/r/acme/app/agents?open=addagent", true},
	{"Panel that turns a job on", "/r/acme/app/agents?open=qa", true},
	{"Panel with keys", "/r/acme/app/agents?open=keys", true},
	{"Knowledge", "/r/acme/app/knowledge", true},
	{"Merging", "/r/acme/app/merging", true},
	{"Rule lines", "/r/acme/app/merging/rules", true},
	{"Report", "/r/acme/app/report", true},
	{"Changes merged", "/r/acme/app/report?open=rp1", true},
	{"Where time goes", "/r/acme/app/report?open=rp2", true},
	{"Tokens", "/r/acme/app/report?open=rp5", true},
	{"Suggestions", "/r/acme/app/report?open=rp7", true},
	{"Settings", "/settings", false},
	{"Settings from a repository", "/settings?repo=acme/app", true},
	{"What reaches you", "/settings?repo=acme/app&open=told", true},
	{"What changed here", "/settings?repo=acme/app&open=changes", true},
	{"Stop using", "/settings?repo=acme/app&open=leave", true},
	{"Needs you", "/needs", false},
	{"Going away", "/r/acme/app/today?away=1", true},
	{"Parts", "/dev/parts", false},
	{"Find", "/find?q=budget&in=acme/app", false},
	{"Panel with questions", "/r/acme/app/merging?open=broken", true},
	{"Panel with every rare value", "/r/acme/app/merging?open=eng", true},
	{"Panel with rare values", "/r/acme/app/agents?open=limits", true},
	{"Panel with a list", "/r/acme/app/tasks?open=z_one", true},
	{"Task in a panel", "/r/acme/app/tasks?open=acme/app/task/%2341", true},
	{"Task tools in a panel", "/r/acme/app/tasks?open=trackers", true},
	{"Panel that adds a document", "/r/acme/app/knowledge?open=docs2", true},
	{"Workspace Home", "/w/acme", true},
	{"Workspace Defaults", "/w/acme/defaults", true},
	{"Workspace People", "/w/acme/people", true},
	{"Workspace settings", "/w/acme/settings", true},
	{"Workspace default in a panel", "/w/acme/defaults?open=approval", true},
	{"Panel with a longer text", "/r/acme/app/knowledge?open=r3", true},
}

// TestPhonePagesAnswer checks every page the browser pass opens answers 200
// on the test site (no sign-in: everyone is an admin), so the browser test never checks an error page.
func TestPhonePagesAnswer(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "mergepace-x")
	for _, p := range phonePages {
		code, body := get(t, srv.Client(), srv.URL+p.Path)
		if code != http.StatusOK {
			t.Errorf("%s (%s) answered %d, want 200", p.Name, p.Path, code)
		}
		// A link is never "pressed": the chosen one of a set of links (Report's
		// period, a filter) says aria-current, which screen readers announce.
		if m := pressedLink.FindString(body); m != "" {
			t.Errorf("%s (%s): link with aria-pressed, use aria-current: %s", p.Name, p.Path, m)
		}
	}
}

var pressedLink = regexp.MustCompile(`<a\b[^>]*\baria-pressed=[^>]*>`)

// TestPhoneTargetsInCSS keeps the phone pass's 44 px fixes in app.css: links
// that stand on their own (back links, row titles, the app bar's name,
// Settings' list) are 44 px tall on a phone (#199). The browser test
// measures them; this catches the rules being dropped without a browser.
func TestPhoneTargetsInCSS(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("static", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	// A stacked row's text box takes its own height, not the 14rem width
	// it has beside its side part (Rules › When work gets stuck was 260 px a row).
	if !strings.Contains(css, "  .ui-row { flex-direction: column; align-items: stretch; }\n  .ui-row-main { flex-basis: auto; }") {
		t.Error("app.css: a stacked .ui-row on a phone must reset .ui-row-main's flex-basis")
	}
	at := strings.Index(css, "/* Phone pass")
	if at < 0 {
		t.Fatal("app.css has no /* Phone pass */ block")
	}
	block := css[at:]
	for _, want := range []string{
		".work-filters a { min-width: 44px;",
		".settings-nav a { min-height: 44px;",
		".appbar .brand { min-height: 44px; }",
		".task-back a, a.back, .ui-row-title > a, ul.rows li > a, ol.rows li > a { display: inline-flex; align-items: center; min-height: 44px; min-width: 44px; }",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the Phone pass block lacks %q", want)
		}
	}
}

// The rules behind what the browser pass found on 23 December: each is the
// one line that keeps its bug away, so dropping it fails without a browser.
func TestPhoneLayoutInCSS(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("static", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), ".appbar > .help-link:not(") {
		t.Error("app.css hides app bar links on phones without checking for the account menu (.appbar:has(.account-button))")
	}
	for _, c := range []struct{ rule, keeps string }{
		{`label:not(.choice):has(> input[type="checkbox"]), label:not(.choice):has(> input[type="radio"]) { padding:`, "a choice card's own padding"},
		{".mp-step { min-width: 0;", "a task's six step labels from running into each other"},
		{".mp-board { grid-auto-flow: row;", "Work's columns wide enough to read, one under the other"},
		{".top.appbar:has(.account-button) { flex-wrap: nowrap; }", "the app bar on one line"},
		{".appbar:has(.account-button) > .settings-link, .appbar:has(.account-button) > .org-link { display: none; }", "Help, Organizations and Settings in the bar when there is no account menu to hold them"},
		{"body.plain.signin main { max-width: 420px; display: block; flex: 0 0 auto; }", "the sign-in card as tall as what is in it"},
	} {
		if !strings.Contains(string(b), c.rule) {
			t.Errorf("app.css lacks %q, which keeps %s", c.rule, c.keeps)
		}
	}
}

// TestPhonePassBrowser opens every app page in a real browser in light and
// dark at 390 and 1280 px, and in light at 1360 px (e2e/phone.mjs): no sideways scroll, 44 px targets
// and the bottom tab bar on phones, visible focus, and an accessibility scan
// with no serious findings. It needs Node and the e2e packages, so it runs
// only with MERGEPACE_E2E=1 (e2e/README.md says how).
func TestPhonePassBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	browserPass(t, appServer(t, "mergepace-x").URL, phonePages)
}

// browserPass runs e2e/phone.mjs on pages of the test site at base.
func browserPass(t *testing.T, base string, pages []phonePage, env ...string) {
	t.Helper()
	pagesJSON, _ := json.Marshal(pages)
	runE2E(t, "phone.mjs", append(env, "E2E_BASE="+base, "E2E_PAGES="+string(pagesJSON))...)
}

// runE2E runs a script of e2e/ with env added to the environment. It fails
// the test when the script does.
func runE2E(t *testing.T, name string, env ...string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "e2e", name))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", script)
	cmd.Dir = filepath.Dir(script)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser pass failed (%v); each line above is one problem", err)
	}
}

// TestPhoneAppBarLinksHaveAMenuHome keeps every app bar link a phone hides
// (Organizations, Settings) in the account menu as a phone-only item.
func TestPhoneAppBarLinksHaveAMenuHome(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("templates", "layout.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{`class="phone-only"><a role="menuitem" href="/admin">Cases`, `class="phone-only"><a role="menuitem" href="{{settingsHref .Repo}}">Settings`} {
		if !strings.Contains(string(b), item) {
			t.Errorf("layout.html lacks the phone-only account menu item %q", item)
		}
	}
}
