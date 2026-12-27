package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// "Add agents › CI" for an admin: the settings line and the workflow file
// open on GitHub already filled in, with a Copy fallback; the secrets page;
// fail-closed reading of the start event; others get the docs.
func TestAgentsScreenCIFile(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "admin"
	h.mu.Unlock()
	forgetPerms(app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.PublicURL = "https://mp.example.com"
	app.RepoFiles = fakeRepoFiles{}
	page := func(q string) string {
		t.Helper()
		code, b := getTeam(t, c, srv.URL+"/r/acme/app/agents"+q)
		if code != http.StatusOK {
			t.Fatalf("agents page: %d", code)
		}
		return b
	}
	href := func(b, words string) *url.URL {
		t.Helper()
		m := regexp.MustCompile(`href="([^"]*)"[^>]*>` + regexp.QuoteMeta(words)).FindStringSubmatch(b)
		if m == nil {
			t.Fatalf("no link %q:\n%s", words, b)
		}
		u, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		return u
	}

	// One button opens the pull request; no copy steps by default.
	b := page("?where=ci")
	if !strings.Contains(b, `action="/r/acme/app/settings-change?change=start-event&amp;back=`) || !strings.Contains(b, "Open the pull request") || strings.Contains(b, "Open the settings change") {
		t.Errorf("start event button:\n%s", b)
	}
	// When it couldn't be opened: why, and no file yet opens as a new file.
	b = page("?where=ci&change=start-event&why=write")
	if !strings.Contains(b, "Contents and Pull requests") {
		t.Errorf("no reason shown:\n%s", b)
	}
	u := href(b, "Open the settings change ↗")
	if !strings.HasSuffix(u.Path, "/acme/app/new/main") || u.Query().Get("filename") != ".mergepace.yml" || u.Query().Get("value") != startEventLines {
		t.Errorf("settings change: %s", u)
	}
	for _, w := range []string{"Make the file", "a pull request Mergepace opens for you", "/acme/app/settings/secrets/actions", "AGENT_GITHUB_TOKEN", "mergepace-launcher.yml"} {
		if !strings.Contains(b, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Contains(b, "Open the file on GitHub") {
		t.Error("the file is offered before it was made")
	}

	// Made: the file opens on GitHub's new-file page, filled in.
	b = page("?where=ci&ci_agent=claude")
	if !strings.Contains(b, `action="/r/acme/app/agents/ci-file"`) || !strings.Contains(b, "Open the file on GitHub ↗") {
		t.Fatal("no Open the file on GitHub button")
	}
	// The button posts the choices and goes on to the file on GitHub
	// (without a launcher store, no offer is kept: the step says how to
	// add the launcher by hand).
	if !strings.Contains(b, "add the connection with the file&#39;s name") && !strings.Contains(b, "add the connection with the file's name") {
		t.Error("no way to add the launcher by hand")
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/ci-file",
		strings.NewReader(url.Values{"ci_agent": {"claude"}, "ci_role": {"builder"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("open the file: %d", resp.StatusCode)
	}
	u, _ = url.Parse(resp.Header.Get("Location"))
	file := u.Query().Get("value")
	if !strings.HasSuffix(u.Path, "/acme/app/new/main") || u.Query().Get("filename") != ".github/workflows/mergepace-launcher.yml" ||
		!strings.Contains(file, "name: Mergepace launcher") || !strings.Contains(file, `MERGEPACE_URL: "https://mp.example.com"`) ||
		!strings.Contains(file, "ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}") {
		t.Errorf("file link: %s", u)
	}
	if !strings.Contains(b, `id="ci-file"`) || !strings.Contains(b, "ANTHROPIC_API_KEY, and AGENT_GITHUB_TOKEN") {
		t.Error("no Copy fallback or secrets line")
	}

	// An agent whose adapter names its key is never asked for it: the
	// file names that secret, whatever was typed.
	for name, key := range map[string]string{"claude": "ANTHROPIC_API_KEY", "codex": "CODEX_API_KEY"} {
		b = page("?where=ci&ci_agent=" + name + "&ci_key=IGNORED_KEY")
		if !strings.Contains(b, key+": ${{ secrets."+key+" }}") || strings.Contains(b, "IGNORED_KEY: ") {
			t.Errorf("%s: the file doesn't name %s", name, key)
		}
	}

	// The key field stays empty for a named agent and keeps the typed name
	// for Any command.
	keyField := regexp.MustCompile(`id="ci-key" name="ci_key" value="([^"]*)"`)
	for q, want := range map[string]string{
		"&ci_agent=claude&ci_key=MY_KEY":                  "",
		"&ci_agent=codex&ci_key=MY_KEY":                   "",
		"&ci_agent=any&ci_command=./run.sh&ci_key=MY_KEY": "MY_KEY",
	} {
		m := keyField.FindStringSubmatch(page("?where=ci" + q))
		if m == nil || m[1] != want {
			t.Errorf("%s: key field %q, want %q", q, m, want)
		}
	}

	// A bad choice says what to change and makes no file.
	for q, want := range map[string]string{
		"&ci_agent=any&ci_command=./run.sh&ci_key=lower": "can&#39;t be a secret",
		"&ci_agent=nope&ci_key=MY_KEY":                   "Pick an agent from the list.",
		"&ci_agent=any&ci_command=&ci_key=MY_KEY":        "Say which agent runs",
	} {
		b = page("?where=ci" + q)
		if !strings.Contains(b, want) || strings.Contains(b, `id="ci-file"`) {
			t.Errorf("%s: want %q and no file", q, want)
		}
	}

	// Already on: no settings change. A file that turns it on wrongly counts as off.
	app.RepoFiles = fakeRepoFiles{file: "launch:\n  start_event: true\n", found: true}
	app.statusIssue.mu.Lock()
	app.statusIssue.alerts = nil // read the file again
	app.statusIssue.mu.Unlock()
	if b = page("?where=ci"); !strings.Contains(b, "The start event is on") {
		t.Error("start event on, but the line is offered")
	}

	// Without an https address the job can't sign in.
	app.PublicURL = ""
	if b = page("?where=ci"); !strings.Contains(b, "MERGEPACE_PUBLIC_URL") || strings.Contains(b, "Make the file") {
		t.Error("no address, but the file is offered")
	}

	// Write access only: the docs, no form.
	app.PublicURL = "https://mp.example.com"
	h.mu.Lock()
	h.perm, h.octo = "write", "write"
	h.mu.Unlock()
	forgetPerms(app)
	if b = page("?where=ci"); !strings.Contains(b, "needs admin access") || strings.Contains(b, "Make the file") {
		t.Error("a non-admin is offered the file")
	}
}
