package web

import (
	"html"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #5641: each row under "How agents start" says which launcher it is (its
// kind and where it runs) with the role and size under it, and a launcher
// that matches an earlier one is flagged.
func TestAgentsLauncherRowsTitleAndDuplicate(t *testing.T) {
	t.Parallel()
	site, _, db, browser, _ := runsAsSite(t)
	db.saved["l-4"] = launcher.Launcher{ID: "l-4", Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: "claude_code_task",
		Role: launcher.RoleReviewer, Tier: "standard"}
	_, body := getTeam(t, browser, site.URL+"/r/acme/app/agents")
	page := html.UnescapeString(body)
	_, rows, ok := strings.Cut(page, `data-panel="connections"`)
	if !ok {
		t.Fatalf("no Connections\n%s", body)
	}
	const same = "Same as "
	if n := strings.Count(rows, same); n != 1 {
		t.Fatalf("%d duplicate notes, want 1 (l-4 matches l-1)\n%s", n, rows)
	}
	if !strings.Contains(rows, "Reviewer · standard") || !strings.Contains(rows, "Reviewer · strong") {
		t.Errorf("rows lost their role and size\n%s", rows)
	}
}

// launcherTitle names a launcher by its kind and the host it runs at.
func TestLauncherTitle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, addr, want string }{
		{"Webhook", "https://ci.example.com/hook", "Webhook at ci.example.com"},
		{"Claude Code", "", "Claude Code"},
		{"", "https://x.example", ""},
	} {
		if got := launcherTitle(c.kind, c.addr); got != c.want {
			t.Errorf("launcherTitle(%q, %q) = %q, want %q", c.kind, c.addr, got, c.want)
		}
	}
}

// #1623: a start event connection's row names its file, and two that run
// different files aren't flagged as the same; two running one file are.
func TestCIConnectionsNamedByFile(t *testing.T) {
	t.Parallel()
	first := launcher.Launcher{Kind: launcher.KindStartEvent, Role: launcher.RoleBuilder, URL: "mergepace-launcher.yml"}
	second := first
	second.URL = "mergepace-launcher-2.yml"
	if got := connTitle("Start event (CI workflow)", second); got != "Start event (CI workflow): mergepace-launcher-2.yml" {
		t.Errorf("title %q", got)
	}
	if got := connTitle("Webhook", launcher.Launcher{Kind: "webhook", URL: "https://ci.example.com/hook"}); got != "Webhook at ci.example.com" {
		t.Errorf("webhook title %q", got)
	}
	seen := map[string][]seenLauncher{}
	sameLauncher(seen, first, connTitle("Start event", first))
	if got := sameLauncher(seen, second, connTitle("Start event", second)); got != "" {
		t.Errorf("a second file flagged as the same: %q", got)
	}
	if got := sameLauncher(seen, first, connTitle("Start event", first)); !strings.HasPrefix(got, "Same as Start event: mergepace-launcher.yml") {
		t.Errorf("the same file not flagged: %q", got)
	}
}

// sameLauncher flags the second launcher of one kind, roles, size and account.
func TestSameLauncher(t *testing.T) {
	t.Parallel()
	seen := map[string][]seenLauncher{}
	a := launcher.Launcher{Kind: "webhook", Role: launcher.RoleBuilder}
	if got := sameLauncher(seen, a, "Webhook at a.example"); got != "" {
		t.Errorf("first launcher flagged: %q", got)
	}
	if got := sameLauncher(seen, a, "Webhook at b.example"); !strings.HasPrefix(got, "Same as Webhook at a.example") {
		t.Errorf("duplicate note (neither has an account) = %q", got)
	}
	b := a
	b.Tier = "strong"
	if got := sameLauncher(seen, b, "Webhook at c.example"); got != "" {
		t.Errorf("another size flagged: %q", got)
	}
}

func TestSameLauncherAccounts(t *testing.T) {
	t.Parallel()
	base := launcher.Launcher{Kind: "claude-code", Role: launcher.RoleBuilder}
	with := func(login string, id int64) launcher.Launcher {
		l := base
		l.RunsAs, l.RunsAsID = login, id
		return l
	}
	for _, c := range []struct {
		name string
		a, b launcher.Launcher
		same bool
	}{
		{"different logins", with("octo", 0), with("hubot", 0), false},
		{"different IDs", with("octo", 1), with("octo", 2), false},
		{"same ID, renamed login", with("octo", 1), with("octocat", 1), true},
		{"same login, different case", with("Octo", 0), with("octo", 0), true},
		{"ID wins over login", with("octo", 1), with("OCTO", 2), false},
		{"only one has an account", with("octo", 1), with("", 0), false},
		{"only one has a login", with("octo", 0), with("", 0), false},
		{"neither has one", with("", 0), with("", 0), true},
	} {
		seen := map[string][]seenLauncher{}
		sameLauncher(seen, c.a, "One")
		got := sameLauncher(seen, c.b, "Two")
		if (got != "") != c.same {
			t.Errorf("%s: note = %q, want same=%v", c.name, got, c.same)
		}
		if c.same && c.b.RunsAs != "" && !strings.Contains(got, "("+c.b.RunsAs+")") {
			t.Errorf("%s: note doesn't name the account: %q", c.name, got)
		}
	}
}

// #5641: "Runs that did nothing" links to the suggestion's own page when
// there is one, and keeps the Report link either way.
func TestRunsThatDidNothingLinksToWhatToChange(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("templates/agents.html")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^.*Runs that did nothing:.*$`).Find(src)
	if line == nil {
		t.Fatal("no Runs that did nothing line")
	}
	tmpl := template.Must(template.New("idle").Parse(string(line)))
	for link, want := range map[string]bool{"/r/acme/app/rules#handout": true, "": false} {
		var out strings.Builder
		d := map[string]any{"AgentsIdleShow": true, "AgentsIdle": 5, "AgentsIdleDays": 7, "AgentsIdleLink": link, "Repo": "acme/app"}
		if err := tmpl.Execute(&out, d); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if has := strings.Contains(got, `href="`+link+`"`) && link != ""; has != want {
			t.Errorf("link %q: page %q", link, got)
		}
		if !strings.Contains(got, "/r/acme/app/report?days=7") {
			t.Errorf("the Report link is gone: %q", got)
		}
	}
}

// #843: a connection's row names every role it starts, in the words of
// its Change form.
func TestLauncherRowNamesEveryRole(t *testing.T) {
	t.Parallel()
	_, app, db, _, _ := connSite(t)
	db.mu.Lock()
	l := db.saved["l-b"]
	l.Roles = []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
	db.saved["l-b"] = l
	db.mu.Unlock()
	for _, a := range app.launcherStatuses(t.Context(), "acme/app", time.Now()) {
		if a.Name != "l-b" {
			continue
		}
		if got := (agentRow{Slot: slotText(a.Role, a.Tier)}).ConnName(); got != connName(l) || got != "Builder, reviewer · standard" {
			t.Errorf("row named %q, form %q", got, connName(l))
		}
		return
	}
	t.Fatal("no row for l-b")
}

// #843: after a new address the row asks for Test, as a new connection's
// does, until a test after it.
func TestLauncherRowAsksTestAfterNewAddress(t *testing.T) {
	t.Parallel()
	_, app, db, _, _ := connSite(t)
	now := time.Now()
	status := func() string {
		t.Helper()
		for _, a := range app.launcherStatuses(t.Context(), "acme/app", now) {
			if a.Name == "l-b" {
				return a.Status
			}
		}
		t.Fatal("no row for l-b")
		return ""
	}
	db.mu.Lock()
	l := db.saved["l-b"]
	l.CreatedBy, l.CreatedByID = "", 0 // no adder to check: the row shows its tests alone
	db.saved["l-b"] = l
	db.starts = append(db.starts, launcher.Start{ID: "s-old", Repo: "acme/app", LauncherID: "l-b", Rule: testRule, Result: launcher.ResultSent,
		At: now.Add(-20 * time.Minute), CalledIn: now.Add(-19 * time.Minute)})
	db.mu.Unlock()
	if got := status(); got != statusConnected {
		t.Fatalf("before: %q, want %q", got, statusConnected)
	}
	app.Events.Add(events.Event{At: now.Add(-10 * time.Minute), Repo: "acme/app", Kind: events.LauncherAddressChanged, Agent: "octo", Launcher: "l-b",
		Detail: "l-b (pasted builder, new.example.com): was at hooks.example.com"})
	if got := status(); got != statusNotTested {
		t.Fatalf("after a new address: %q, want %q", got, statusNotTested)
	}
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-new", Repo: "acme/app", LauncherID: "l-b", Rule: testRule, Result: launcher.ResultSent,
		At: now.Add(-2 * time.Minute), CalledIn: now.Add(-time.Minute), Ended: now.Add(-time.Second)})
	db.mu.Unlock()
	if got := status(); got != statusConnected {
		t.Fatalf("after a test: %q, want %q", got, statusConnected)
	}
}

// #843: a test that failed for its address says to change it under
// Change, never to remove the connection.
func TestTestFailureTextSaysChange(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"", "it answered 404"} {
		got := testFailureText(d)
		if !strings.Contains(got, "under Change on this row") || strings.Contains(got, "Remove") {
			t.Errorf("testFailureText(%q) = %q", d, got)
		}
	}
}

// #1509: a connection whose account is known says "Runs as <login>" on its
// row; one whose account isn't known says nothing.
func TestLauncherRowRunsAs(t *testing.T) {
	t.Parallel()
	_, app, db, _, _ := connSite(t)
	db.mu.Lock()
	a := db.saved["l-b"]
	a.RunsAs, a.RunsAsID = "octo-bot", 77
	db.saved["l-b"] = a
	for id, l := range db.saved {
		if id != "l-b" {
			l.RunsAs, l.RunsAsID = "", 0
			db.saved[id] = l
		}
	}
	db.mu.Unlock()
	seenWith, seenWithout := false, false
	for _, st := range app.launcherStatuses(t.Context(), "acme/app", time.Now()) {
		has := slices.Contains(st.Also, "Runs as octo-bot")
		if st.Name == "l-b" {
			seenWith = true
			if !has {
				t.Errorf("l-b has no Runs as line: %v", st.Also)
			}
			continue
		}
		seenWithout = true
		for _, x := range st.Also {
			if strings.HasPrefix(x, "Runs as ") {
				t.Errorf("%s says %q with no known account", st.Name, x)
			}
		}
	}
	if !seenWith || !seenWithout {
		t.Fatalf("rows missing: with=%v without=%v", seenWith, seenWithout)
	}
}
