package web

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// filledRe finds the filled buttons in a page: a button, a.button or
// summary.button with the primary class.
var filledRe = regexp.MustCompile(`<(?:button|a|summary)\b[^>]*\bclass="[^"]*\bprimary\b[^"]*"[^>]*>([^<]*)`)

// filled is the labels of the page's filled buttons.
func filled(page string) []string {
	var out []string
	for _, m := range filledRe.FindAllStringSubmatch(page, -1) {
		out = append(out, strings.TrimSpace(m[1]))
	}
	return out
}

// UI design, "Rules for every screen": one filled button per page, on the
// next step. The tabs of a repository, sign-in and Add agents.
func TestOneFilledButtonPerPage(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()

	for _, tab := range []string{"/today", "/rules", "/agents", "/setup"} {
		_, page := get(t, c, srv.URL+tabAt(tab))
		got := filled(page)
		if len(got) > 1 {
			t.Errorf("%q has %d filled buttons, want at most 1: %q", tab, len(got), got)
		}
		// Pause is a quiet control, never the filled button (#2762).
		// It shows on the Overview only, as before.
		if strings.Contains(page, `class="primary">Pause</button>`) || strings.Contains(page, `class="panel-link" href="/r/acme/app/today?open=pause"`) != (tab == "/today") {
			t.Errorf("%q: Pause isn't the quiet control", tab)
		}
		for _, l := range got {
			if strings.HasPrefix(l, "Pause") {
				t.Errorf("%q: %s is a filled button", tab, l)
			}
		}
	}

	_, live := get(t, c, srv.URL+"/r/acme/app/live")
	if got := filled(live); len(got) > 1 {
		t.Errorf("the Overview's live part has %d filled buttons: %q", len(got), got)
	}

	// Sign-in: one filled button.
	_, page := get(t, http.DefaultClient, srv.URL+"/login")
	if got := filled(page); len(got) > 1 {
		t.Errorf("sign-in has %d filled buttons: %q", len(got), got)
	}
}

// Add agents on a computer (#1070's screen): one filled button in each
// state. No code yet: "Make the line to copy". A line waiting: its Copy.
// A machine used a code: Approve. The full-width rule leaves the inline
// Approve alone.
func TestAddAgentsOneFilledButton(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	page := func() string {
		t.Helper()
		_, b := get(t, c, srv.URL+"/cli/setup")
		return b
	}
	want := func(state, page, label string) {
		t.Helper()
		if got := filled(page); len(got) != 1 || got[0] != label {
			t.Errorf("%s: filled buttons %q, want only %q", state, got, label)
		}
	}

	want("no code yet", page(), "Make the line to copy")
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	want("a line waiting", page(), "Copy")
	_, part := get(t, c, srv.URL+"/cli/setup/part")
	want("a line waiting (refreshed part)", part, "Copy")

	if st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"box-1"}`); st != http.StatusOK {
		t.Fatalf("use: %d %v", st, out)
	}
	want("a machine used the code", page(), "Approve")
	_, part = get(t, c, srv.URL+"/cli/setup/part")
	want("a machine used the code (refreshed part)", part, "Approve")

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(css), "body.plain form button.primary {") || !strings.Contains(string(css), "body.plain form:not(.row) button.primary {") {
		t.Error("the full-width button rule must leave the inline forms (form.row) alone")
	}
	// A code finishing refreshes only #setup-rows: app.css fills "Make the
	// line to copy" again once no row has a filled button.
	if !strings.Contains(string(css), "main:has(#setup-rows):not(:has(#setup-rows .primary)) button.make-line {") {
		t.Error("app.css doesn't fill Make the line to copy again once the rows hold no next step")
	}
	if !strings.Contains(page(), `class="make-line"`) {
		t.Error("Make the line to copy lacks its make-line class while a row is busy")
	}
}

// Cancelling an access key is outlined in red and asks first: the row's
// Cancel opens the question, and only the button inside it posts.
func TestCancelAccessKeyAsksFirst(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	c, _ := signIn(t, site, "good")
	if code, _ := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}}); code != http.StatusOK {
		t.Fatalf("make: %d", code)
	}
	_, page := getTeam(t, c, site.URL+"/r/acme/app/agents")
	i := strings.Index(page, `action="/connect/tokens/cancel"`)
	if i < 0 {
		t.Fatalf("no Cancel for the key:\n%s", page)
	}
	row := page[strings.LastIndex(page[:i], `<details class="ask-first">`):]
	row = row[:strings.Index(row, "</details>")]
	for _, want := range []string{`<details class="ask-first">`, `<summary class="button danger"`, `Cancel the key "`, `<button type="submit" class="danger">Cancel the key</button>`} {
		if !strings.Contains(row, want) {
			t.Errorf("Cancel lacks %q:\n%s", want, row)
		}
	}
	if strings.Index(row, "<summary") > strings.Index(row, "<form") {
		t.Error("the form must sit behind the question, not before it")
	}
	if got := filled(page); len(got) > 1 {
		t.Errorf("Agents has %d filled buttons: %q", len(got), got)
	}
	// The Budget row (folded settings) says what it limits, in tokens.
	words := strings.ReplaceAll(page, ">The most tokens your agents may use in a day or a week.<", "><")
	if strings.Contains(strings.ToLower(words), "token") && regexp.MustCompile(`>[^<]*\b[Tt]okens?\b[^<]*<`).MatchString(words) {
		t.Errorf("Agents still says token: %q", regexp.MustCompile(`>[^<]*\b[Tt]okens?\b[^<]*<`).FindAllString(words, -1))
	}
}
