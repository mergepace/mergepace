package web

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// The usage row: a problem card with one tab per platform and copy buttons
// while fewer than 90% of the runs of the last 7 days reported.
func TestSetupUsageRowMissing(t *testing.T) {
	t.Parallel()
	body := usageSetupBody(t, "admin", "", 20, 12, 12)
	inOrder(t, body, "Set up the usage report",
		"Mergepace doesn&#39;t know how much 8 of 20 runs in the last 7 days used. Last run reported: yes (5 hours ago). Set up the usage report for each agent.",
		"Claude Code, option A", "Claude Code, option B", "mergepace work", "Codex", "Other agents",
		"Other agents: send usage with <code>POST /api/v1/usage</code> or the <code>report_usage</code> tool (see "+
			`<a href="/docs/reference/agent-tools-and-api#usage-and-pausing">the usage docs</a>).`)
	if strings.Contains(body, "can&#39;t report") {
		t.Error("the Other agents tab still says other agents can't report")
	}
	for _, want := range []string{`id="setup-usage_report"`, `data-copy="copy-usage-hook"`, `data-copy="copy-usage-settings"`, `data-copy="copy-usage-codex"`,
		"/settings?repo=acme/app&amp;open=setup&amp;usage-test=1#setup-usage_report", `data-copy="copy-usage-settings-b"`, "--repo acme/app",
		">Copy the hook</button>", ">Copy the snippet</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "Copy The") {
		t.Errorf("copy buttons are capitalised mid-sentence")
	}
	if strings.Contains(body, "couldn&#39;t check this just now") {
		t.Error("the checker's unknown row is still shown")
	}
	if strings.Contains(body, "Last report:") || strings.Contains(body, "No report yet") {
		t.Error("the Test result is shown before Test is pressed")
	}
}

// Done: 18 of 20 reported. The row is in the done list, with its Test and
// without the steps.
func TestSetupUsageRowDone(t *testing.T) {
	t.Parallel()
	body := usageSetupBody(t, "admin", "", 20, 18, 0)
	inOrder(t, body, "Mergepace is installed", "Agents report their usage",
		"18 of 20 runs in the last 7 days reported how much they used. Last run reported: yes (5 hours ago).", "Test")
	if strings.Contains(body, "Claude Code, option A") {
		t.Error("the steps are shown on a done row")
	}
	// 17 of 20 is a problem.
	if body := usageSetupBody(t, "admin", "", 20, 17, 0); !strings.Contains(body, "how much 3 of 20 runs in the last 7 days used") {
		t.Error("17 of 20 isn't a problem")
	}
}

// The pasted steps are for routines: they stay hidden when every launcher is
// a worker and every run came from one, and show when any is not, or when
// that can't be told.
func TestSetupUsageStepsOnlyForRoutines(t *testing.T) {
	t.Parallel()
	w := launcher.Launcher{ID: "w1", Repo: "acme/app", Kind: launcher.KindWorker}
	hosted := launcher.Launcher{ID: "h1", Repo: "acme/app", Kind: "webhook"}
	for _, c := range []struct {
		name      string
		ls        []launcher.Launcher
		startedBy string
		steps     bool
	}{
		{"only workers", []launcher.Launcher{w}, "w1", false},
		{"a hosted routine too", []launcher.Launcher{w, hosted}, "w1", true},
		{"a run from a routine", []launcher.Launcher{w}, "h1", true},
		{"no launchers", nil, "", true},
	} {
		_, body := usageSetupPageWith(t, "admin", "", nil, c.ls, c.startedBy, 20, 12, 12)
		if !strings.Contains(body, "how much 8 of 20 runs in the last 7 days used") {
			t.Errorf("%s: the row isn't a problem", c.name)
		}
		if got := strings.Contains(body, "Claude Code, option A"); got != c.steps {
			t.Errorf("%s: steps shown = %v, want %v", c.name, got, c.steps)
		}
		if !strings.Contains(body, "usage-test=1#setup-usage_report") && !c.steps && c.name == "only workers" {
			t.Errorf("%s: Test is gone", c.name)
		}
	}
}

// Read-only: the steps show, with no copy buttons and no Test.
func TestSetupUsageRowReadOnly(t *testing.T) {
	t.Parallel()
	body := usageSetupBody(t, "read", "&usage-test=1", 20, 12, 12)
	if !strings.Contains(body, "how much 8 of 20 runs in the last 7 days used") || !strings.Contains(body, "Claude Code, option A") {
		t.Fatal("a reader doesn't see the problem and its steps")
	}
	// The first run's line for an agent is anyone's to copy: only the
	// usage row is read-only.
	body = strings.Replace(body, `data-copy="first-agent-line"`, "", 1)
	for _, not := range []string{"data-copy=", "usage-test=1#", "No report yet", "Last report:"} {
		if strings.Contains(body, not) {
			t.Errorf("a reader sees %q", not)
		}
	}
}

// Test shows the last report stored for this repository, or says none yet.
func TestSetupUsageTest(t *testing.T) {
	t.Parallel()
	body := usageSetupBody(t, "admin", "&usage-test=1", 20, 0, 0)
	if !strings.Contains(body, "No report yet.") {
		t.Errorf("no report: %s", body)
	}
	now := time.Now()
	old, last := store.UsageReport{ReceivedAt: now.Add(-3 * time.Hour)}, store.UsageReport{ReceivedAt: now.Add(-4*time.Minute - 10*time.Second)}
	old.Repo, old.Agent, old.StartID = "acme/app", "builder-old", "s-0000"
	last.Repo, last.Agent, last.StartID, last.Report.Tokens.Read = "acme/app", "builder-a", "s-7f3c", ptr(int64(180000))
	body = usageSetupBody(t, "admin", "&usage-test=1", 20, 0, 0, old, last)
	if !strings.Contains(body, "Last report: 4 minutes ago from builder-a, run s-7f3c, about 180k tokens.") {
		t.Errorf("last report line missing:\n%s", body)
	}
}

// #2917: the steps name this server (the address the page is served on),
// not the code host, and what they copy carries MERGEPACE_URL filled in.
func TestSetupUsageStepsNameThisServer(t *testing.T) {
	t.Parallel()
	server, body := usageSetupPage(t, "admin", "", nil, 20, 12, 12)
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Hostname()
	for _, want := range []string{
		"add " + host + " to its allowed domains.",
		"add it as a network secret for " + host + ".",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the steps lack %q", want)
		}
	}
	if strings.Contains(body, "github.com to") || strings.Contains(body, "network secret for github.com") {
		t.Error("the steps name the code host instead of this server")
	}
	snip := usageSnippets(t, body)
	type settings struct {
		Env   map[string]string `json:"env"`
		Hooks map[string]any    `json:"hooks"`
	}
	var a, b settings
	if err := json.Unmarshal([]byte(snip["copy-usage-settings"]), &a); err != nil {
		t.Fatalf("option A's snippet isn't JSON: %v\n%s", err, snip["copy-usage-settings"])
	}
	if a.Env["MERGEPACE_URL"] != server || len(a.Hooks) != 3 {
		t.Errorf("option A's snippet: env %v, %d hooks; want MERGEPACE_URL %s and 3 hooks", a.Env, len(a.Hooks), server)
	}
	if err := json.Unmarshal([]byte(snip["copy-usage-settings-b"]), &b); err != nil {
		t.Fatalf("option B's snippet isn't JSON: %v", err)
	}
	if b.Env["MERGEPACE_USAGE_MODE"] != "agent" || b.Env["MERGEPACE_URL"] != "" || len(b.Hooks) != 3 {
		t.Errorf("option B's snippet: env %v, %d hooks; want only MERGEPACE_USAGE_MODE=agent", b.Env, len(b.Hooks))
	}
	if snip["copy-usage-hook"] != usageHookScript || snip["copy-usage-hook-b"] != usageHookScript {
		t.Error("a hook box isn't the hook")
	}
	if !strings.Contains(snip["copy-usage-codex"], "MERGEPACE_URL="+server+" mergepace usage codex --repo acme/app") {
		t.Errorf("the Codex filter lacks this server's address: %s", snip["copy-usage-codex"])
	}
	for _, id := range []string{"copy-usage-settings", "copy-usage-settings-b", "copy-usage-codex"} {
		if strings.Contains(snip[id], usageExampleURL) {
			t.Errorf("%s still holds the example address", id)
		}
	}
	// The hook points people at the docs on the web, not at a repository path.
	if strings.Contains(usageHookScript, "See docs/usage.md") || !strings.Contains(usageHookScript, "docs=https://") {
		t.Error("the hook's messages name a repository path instead of the docs page")
	}
}

// The address the steps name: the public one, else the one the page came
// in on; nothing that isn't a plain https address (plain http only for this
// computer, as the hook sends a key there).
func TestSetupUsageServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		public, host, want string
	}{
		{public: "https://mp.acme.test/", host: "other.test", want: "https://mp.acme.test"},
		{host: "localhost:8080", want: "http://localhost:8080"},
		{host: "mp.acme.test"},    // plain http elsewhere
		{host: "mp.acme.test\"x"}, // not a plain address
		{public: "http://mp.acme.test"},
	} {
		s := &Server{PublicURL: c.public}
		r := httptest.NewRequest(http.MethodGet, "/r/acme/app/setup", nil)
		r.Host = c.host
		got, err := s.usageServer(r)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("public %q, host %q: got %q, %v; want %q", c.public, c.host, got, err, c.want)
		}
	}
	// Without an address, the steps say so and copy the example address.
	tabs := usageTabs("", "acme/app", usageGuideHelp)
	if !strings.Contains(string(tabs[0].Steps[0]), "this server&#39;s address") || !strings.Contains(tabs[0].Snippets[1].Text, usageExampleURL) {
		t.Errorf("tabs without an address: %+v", tabs[0])
	}
}

// #2917: with no report, Test says which step is missing, from the hook
// and the settings on the default branch.
func TestSetupUsageTestNamesMissingStep(t *testing.T) {
	t.Parallel()
	const server = "https://mp.acme.test"
	hook := map[string]string{usageHookPath: usageHookScript}
	with := func(settings string) map[string]string {
		return map[string]string{usageHookPath: usageHookScript, usageSettingsPath: settings}
	}
	for _, c := range []struct {
		name   string
		files  route.RepoFiles
		server string
		want   string
	}{
		{"no code host", nil, server, "Check each step below"},
		{"code host down", failingFiles{}, server, "Check each step below"},
		{"no hook", &mapFiles{head: "h", files: map[string]string{}}, server, "The hook isn't on main yet: copy it into .claude/hooks/mergepace-usage.sh"},
		{"no settings", &mapFiles{head: "h", files: hook}, server, "doesn't run it: merge the settings snippet"},
		{"settings without the hook", &mapFiles{head: "h", files: with(`{"hooks":{}}`)}, server, "doesn't run it: merge the settings snippet"},
		{"settings not JSON", &mapFiles{head: "h", files: with(`{"hooks": "mergepace-usage.sh",`)}, server, "isn't valid JSON"},
		{"no MERGEPACE_URL", &mapFiles{head: "h", files: with(strings.Replace(usageSettingsSnippet, `"env": { "MERGEPACE_URL": "https://mergepace.example.com" },`, "", 1))}, server, "doesn't set MERGEPACE_URL, so the hook doesn't know where to send. Merge the settings snippet into it again (it sets it) and commit it, or set MERGEPACE_URL in the environment's variables."},
		{"example address", &mapFiles{head: "h", files: with(usageSettingsSnippet)}, server, "sends to https://mergepace.example.com, not to this server"},
		{"network", &mapFiles{head: "h", files: with(usageSettingsFor(server+"/", false))}, server, "check mp.acme.test is in the environment's allowed domains and the access key is a network secret for mp.acme.test"},
		{"address unknown", &mapFiles{head: "h", files: with(usageSettingsSnippet)}, "", "check mergepace.example.com is in the environment's allowed domains"},
		{"option B", &mapFiles{head: "h", files: with(usageSettingsFor(server, true))}, server, "set up for option B"},
	} {
		s := &Server{RepoFiles: c.files, Log: slog.New(slog.DiscardHandler)}
		got := s.usageMissingStep(context.Background(), "acme/app", c.server)
		if !strings.HasPrefix(got, "No report yet. ") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// On the page: Test with no report names the missing hook.
	_, body := usageSetupPage(t, "admin", "&usage-test=1", &mapFiles{head: "h", files: map[string]string{}}, 20, 0, 0)
	if !strings.Contains(body, "The hook isn&#39;t on main yet") {
		t.Errorf("Test doesn't name the missing step:\n%s", body)
	}
}

// What the steps copy is the docs' hook and settings snippet, word for
// word.
func TestSetupUsageSnippetsAreTheDocs(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]string{"mergepace-usage.sh": usageHookScript, "settings.json": usageSettingsSnippet} {
		want, err := os.ReadFile("../../docs/agents/claude-code/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s: the Setup page's copy differs from docs/agents/claude-code/%s; copy the file's text into setup.go", name, name)
		}
	}
}

// Reports that can't be read leave the checker's row as it is.
func TestSetupUsageRowUnreadable(t *testing.T) {
	t.Parallel()
	app := &Server{Usage: &usageSetupDB{fail: true}, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	app.Launch.Store = newStartsDB()
	rows := []setupcheck.Row{{Key: setupcheck.KeyUsageReport, State: setupcheck.Unknown}}
	if got := app.withUsageRow(context.Background(), "acme/app", rows); got[0].State != setupcheck.Unknown {
		t.Errorf("row %+v, want the checker's unknown row", got[0])
	}
}

// #3258: the "Other agents" step links to the usage docs' "Ways in" when
// the docs are published (MERGEPACE_DOCS_URL), to the in-app guide
// otherwise, and the steps' text is escaped.
func TestSetupUsageOtherAgentsLink(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ base, want string }{
		{"", usageGuideHelp},
		{"https://docs.acme.test/mp/", "https://docs.acme.test/mp/usage.md#ways-in"},
		{"javascript:alert(1)", usageGuideHelp},
		{"docs.acme.test", usageGuideHelp},
	} {
		s := &Server{DocsBase: c.base}
		if got := s.usageDocsURL(); got != c.want {
			t.Errorf("docs base %q: got %q, want %q", c.base, got, c.want)
		}
	}
	name, frag, _ := strings.Cut(strings.TrimPrefix(usageGuideHelp, "/docs/"), "#")
	if p, ok := guideSite(t).pages[name]; !ok || !p.IDs[frag] {
		t.Errorf("%s doesn't land on a guide page and anchor", usageGuideHelp)
	}
	tabs := usageTabs("https://mp.acme.test", "acme/app", `https://docs.acme.test/"><b>x`)
	other := tabs[len(tabs)-1]
	if other.Title != "Other agents" || len(other.Steps) != 1 {
		t.Fatalf("last tab: %+v", other)
	}
	if got := string(other.Steps[0]); !strings.Contains(got, `href="https://docs.acme.test/&#34;&gt;&lt;b&gt;x"`) || strings.Contains(got, "<b>") {
		t.Errorf("the docs link isn't escaped: %s", got)
	}
	tabs = usageTabs("https://<i>.test", "acme/app", usageGuideHelp)
	if got := string(tabs[0].Steps[0]); strings.Contains(got, "<i>") {
		t.Errorf("a step isn't escaped: %s", got)
	}
}

// Setup, All repositories, the Report and Agents show the same coverage
// from the same stored runs at the same minute: one fake clock, one count
// (#3092). Setup also says whether the last run reported.
func TestUsageCoverageSameEverywhere(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	db := &usageSetupDB{ran: 28, unknown: 4}
	r := store.UsageReport{ReceivedAt: now.Add(-10 * time.Minute)}
	r.Repo, r.StartID, r.Kind = "acme/app", "s-0001", "final"
	db.reports = []store.UsageReport{r}
	starts := newStartsDB(launcher.Start{ID: "s-0001", Repo: "acme/app", LauncherID: "l1", At: now.Add(-time.Hour),
		CalledIn: now.Add(-time.Hour), Result: launcher.ResultSent})
	s := &Server{Now: func() time.Time { return now }, Usage: db, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.Launch.Store = starts
	ctx := context.Background()
	const want = "28 of 32 runs"

	facts, ok := s.usageFacts(ctx, "acme/app")
	if !ok || facts.Cover.Text() != want || facts.Last == nil || !facts.Last.Reported {
		t.Fatalf("setup: %+v %v", facts, ok)
	}
	row := setupcheck.UsageRow(facts)
	if !strings.Contains(row.Detail, "Last run reported: yes (1 hour ago)") {
		t.Errorf("setup row: %q", row.Detail)
	}
	by, ok := s.orgUsageOf(ctx, db, []string{"acme/app"})
	if !ok || by["acme/app"].cover.Text() != want {
		t.Errorf("all repositories: %+v", by)
	}
	if got := orgUsageCell(by["acme/app"], true, orgRow{hasReport: true, merged: 1}); !strings.Contains(got, "from "+want) {
		t.Errorf("all repositories' cell: %q", got)
	}
	agents := s.launcherReports(ctx, "acme/app", false, now)
	if got := agents["l1"].Text; !strings.Contains(got, "from "+want+", last 7 days") {
		t.Errorf("agents: %q", got)
	}
	cover, ok := s.repoCoverage(ctx, db, "acme/app")
	if !ok || cover.Text() != want {
		t.Errorf("repoCoverage: %+v", cover)
	}
}

// #2993: the usage row's one button opens the pull request; the copy
// steps sit under "Other agents". People who may not change the setup see
// it greyed, and pressing it anyway writes nothing.
func TestSetupAddUsageReport(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	f := newFakeChanges(map[string]string{usageSettingsPath: `{"model":"opus"}`})
	app.ChangeHost = f
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Set up the usage report", `action="/r/acme/app/setup/usage-report"`, ">Add the usage report</button>",
		"each run sends its report to 127.0.0.1, which your runs already reach with an access key.",
		"Other agents, or copy the files by hand", "Claude Code, option A")
	if strings.Contains(body, `<details name="usage-platform" open>`) {
		t.Error("the copy steps are open next to the button")
	}
	code, body := pressUsage(t, browser, site.URL)
	if code != http.StatusOK || !strings.Contains(body, `Opened pull request #41. Merge it on GitHub`) || !strings.Contains(body, `href="https://github.com/acme/app/pull/41" rel="noopener noreferrer">Open it ↗</a>`) {
		t.Fatalf("press: %d\n%s", code, body)
	}
	if f.file("mergepace/usage-report", usageHookPath) != usageHookScript || !strings.Contains(f.file("mergepace/usage-report", usageSettingsPath), `"model": "opus"`) ||
		!strings.Contains(f.file("mergepace/usage-report", usageSettingsPath), `"MERGEPACE_URL": "`+site.URL+`"`) {
		t.Fatal("the pull request lacks the hook or the merged settings")
	}
	// Pressed again: the same pull request.
	if _, body = pressUsage(t, browser, site.URL); !strings.Contains(body, "Updated pull request #41.") {
		t.Fatalf("again:\n%s", body)
	}

	// Write access only: greyed, and a press is refused.
	site, app, browser = usageSetupApp(t, "write", nil, "", 20, 12, 12)
	f = newFakeChanges(map[string]string{})
	app.ChangeHost = f
	_, body = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, `<button type="button" disabled>Add the usage report</button> <span class="hint">Ask a repository admin.</span>`) ||
		strings.Contains(body, `action="/r/acme/app/setup/usage-report"`) {
		t.Fatalf("a writer's button:\n%s", body)
	}
	if code, _ := pressUsage(t, browser, site.URL); code != http.StatusForbidden || len(f.written()) != 0 {
		t.Fatalf("a writer pressed: %d, %q", code, f.written())
	}
}

// Without write access, or with settings that aren't JSON, the press says
// why in one line and opens the copy steps.
func TestSetupAddUsageReportFallsBack(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	f := newFakeChanges(map[string]string{usageSettingsPath: `{"hooks": `})
	app.ChangeHost = f
	code, body := pressUsage(t, browser, site.URL)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "isn&#39;t valid JSON, so Mergepace can&#39;t add to it") ||
		!strings.Contains(body, "<details open><summary>Other agents, or copy the files by hand") || len(f.written()) != 0 {
		t.Fatalf("invalid JSON: %d %q\n%s", code, f.written(), body)
	}
	f = newFakeChanges(map[string]string{})
	f.refuse = http.StatusForbidden
	app.ChangeHost = f
	if _, body = pressUsage(t, browser, site.URL); !strings.Contains(body, html.EscapeString(changeNoWrite)) {
		t.Fatalf("no write access:\n%s", body)
	}
}

// Option A only when the runs reach Mergepace's address with a key; any
// run through the connector, or none at all, means option B.
func TestUsageViaConnector(t *testing.T) {
	t.Parallel()
	now := time.Now()
	direct := launcher.Start{ID: "s-1", Repo: "acme/app", At: now.Add(-time.Hour), CalledIn: now.Add(-time.Hour), Result: launcher.ResultSent}
	viaMCP := direct
	viaMCP.ID, viaMCP.MCPLogin = "s-2", "octo"
	for name, c := range map[string]struct {
		starts []launcher.Start
		want   bool
	}{
		"no runs":       {nil, true},
		"direct only":   {[]launcher.Start{direct}, false},
		"one connector": {[]launcher.Start{direct, viaMCP}, true},
	} {
		s := &Server{Now: time.Now, Log: slog.New(slog.DiscardHandler)}
		s.Launch.Store = newStartsDB(c.starts...)
		if got := s.usageViaConnector(context.Background(), "acme/app"); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// After the usage report's pull request merged, the runs since it decide:
// the row turns done on the next report, without a Test click, though most
// runs of the last 7 days came before it.
func TestSetupUsageDoneAfterMerge(t *testing.T) {
	t.Parallel()
	// 20 runs, the newest 2 reported (5 and 6 hours ago).
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 2, 0)
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	if _, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, "how much 18 of 20 runs in the last 7 days used") {
		t.Fatalf("before the merge:\n%s", body)
	}
	f.mu.Lock()
	f.merged = time.Now().Add(-7 * time.Hour)
	f.mu.Unlock()
	app.usageMerged = usageMergedCache{} // as after usageMergedFor
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, "2 of 2 runs since the usage report was added reported how much they used.") || strings.Contains(body, "how much 18 of 20") {
		t.Fatalf("after the merge:\n%s", body)
	}
	// A run since the merge that didn't report keeps it a problem.
	app.usageMerged.put("acme/app", time.Now().Add(-8*time.Hour), time.Now())
	if _, body = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, "how much 18 of 20 runs in the last 7 days used") {
		t.Fatalf("a run since didn't report:\n%s", body)
	}
}

// #4554: an existing .claude/settings.json keeps its text byte for byte
// (spacing, blank lines, one-line lists); only Mergepace's entries are added.
func TestMergeUsageSettingsKeepsTheFilesText(t *testing.T) {
	t.Parallel()

	const server = "https://mp.example"
	existing := "{\n" +
		"  \"permissions\": {\"allow\": [\"Bash(ls)\", \"Read\"]},\n" +
		"\n" +
		"  \"env\": {\"ZED\": \"1\"},\n" +
		"  \"hooks\": {\n" +
		"    \"Stop\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"echo done\"}]}]\n" +
		"  },\n" +
		"  \"model\": \"opus\"\n" +
		"}\n"
	got, err := mergeUsageSettings([]byte(existing), true, server, false)
	if err != nil {
		t.Fatal(err)
	}
	// Every line of the file, up to its last character before a comma, is
	// still there in order, except the ones we add to on the same line.
	for _, keep := range []string{
		"  \"permissions\": {\"allow\": [\"Bash(ls)\", \"Read\"]},\n\n  \"env\": {\"ZED\": \"1\", \"MERGEPACE_URL\": \"" + server + "\"},\n",
		"  \"model\": \"opus\"\n}\n",
	} {
		if !strings.Contains(string(got), keep) {
			t.Errorf("text changed, want %q in:\n%s", keep, got)
		}
	}
	if n := strings.Count(string(got), "mergepace-usage.sh"); n != 3 {
		t.Errorf("the hook runs %d times, want 3:\n%s", n, got)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, got)
	}
	if again, err := mergeUsageSettings(got, true, server, false); err != nil || !bytes.Equal(again, got) {
		t.Errorf("merging again changed it: %v\n%s", err, again)
	}
}

// #4554: a file that already has Mergepace's entries comes back unchanged,
// whatever its layout.
func TestMergeUsageSettingsLeavesFinishedFileAlone(t *testing.T) {
	t.Parallel()

	const server = "https://mp.example"
	fresh, err := mergeUsageSettings(nil, false, server, false)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, fresh); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string][]byte{"snippet": fresh, "one line": compact.Bytes()} {
		got, err := mergeUsageSettings(in, true, server, false)
		if err != nil || !bytes.Equal(got, in) {
			t.Errorf("%s: changed (%v):\n%s", name, err, got)
		}
	}
}

// #4554: a one-line object that ends in a newline is written out indented,
// not spliced into one long line.
func TestMergeUsageSettingsOneLineWithNewlineIsIndented(t *testing.T) {
	t.Parallel()

	got, err := mergeUsageSettings([]byte("{\"model\": \"opus\"}\n"), true, "https://mp.example", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "{\n  ") {
		t.Errorf("not the indented rewrite:\n%s", got)
	}
	for _, line := range strings.Split(string(got), "\n") {
		if len(line) > 300 {
			t.Errorf("a line of %d characters:\n%s", len(line), got)
		}
	}
}

// #4629: a settings file with Windows line endings stays CRLF throughout,
// in the splice and in the full rewrite; an LF file gets no \r.
func TestMergeUsageSettingsKeepsCRLF(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"splice":  "{\n  \"env\": {\n    \"ZED\": \"1\"\n  },\n  \"model\": \"opus\"\n}\n",
		"rewrite": "{\"model\": \"opus\"}\n",
	}
	for name, lf := range cases {
		crlf := strings.ReplaceAll(lf, "\n", "\r\n")
		got, err := mergeUsageSettings([]byte(crlf), true, "https://mp.example", false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Contains(got, []byte("\r\n")) || bytes.Contains(bytes.ReplaceAll(got, []byte("\r\n"), nil), []byte("\n")) {
			t.Errorf("%s: a lone \\n in a CRLF file:\n%q", name, got)
		}
		lfGot, err := mergeUsageSettings([]byte(lf), true, "https://mp.example", false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bytes.Contains(lfGot, []byte("\r")) {
			t.Errorf("%s: LF file got a \\r:\n%q", name, lfGot)
		}
		if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), lfGot) {
			t.Errorf("%s: CRLF result differs from LF result apart from endings", name)
		}
	}
}

// The usage steps name where access keys are now: on Team (#529).
func TestUsageStepsNameTeam(t *testing.T) {
	t.Parallel()

	var steps strings.Builder
	for _, tab := range usageTabs("https://mergepace.example", "acme/app", "") {
		for _, s := range tab.Steps {
			steps.WriteString(string(s) + "\n")
		}
	}
	if got := steps.String(); !strings.Contains(got, "Team › Advanced › Access keys") || strings.Contains(got, "Agents, Access keys") {
		t.Fatalf("steps:\n%s", got)
	}
}
