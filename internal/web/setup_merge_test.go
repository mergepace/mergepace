package web

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

func TestSetupSectionsAndOrder(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	req := row(setupcheck.KeyRequired, setupcheck.Problem, "Require Mergepace's check")
	req.Problem, req.NoteTitle, req.NoteDetail = "permission", "Allow it first", "Accept the Administration permission."
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		{Key: setupcheck.KeyEvents, State: setupcheck.Unknown, Title: "GitHub reaches Mergepace", Detail: "Couldn't be read.", Hint: "Try again in a minute."},
		tests, req,
		row(setupcheck.KeyAlerts, setupcheck.Optional, "Tell me on GitHub"),
	}}
	body := setupBody(t, f, "admin")
	inOrder(t, body, "Setup", `Still checking: three needed steps, and <a href="#setup-other">one other check to look at</a>`, "checks this again when something here changes",
		"Who may merge", "Require Mergepace&#39;s check", "Allow it first", "Review on GitHub ↗",
		"Other checks", "Waiting for you", "Run your tests on pull requests", "GitHub reaches Mergepace", "Try again in a minute.",
		"already done", "Mergepace is installed", "Before uninstalling, press Stop using Mergepace in Settings. Once it&#39;s uninstalled from every repository of this account or organization, Mergepace deletes what it keeps 30 days later, unless you install it again.",
		"Optional", "Tell me on GitHub")
	// Unknown rows are never shown as done: "to do" holds them, the done list doesn't.
	if i := strings.Index(body, "already done"); strings.Contains(body[i:], "GitHub reaches Mergepace") {
		t.Fatal("an unknown row is in the done list")
	}
	if !strings.Contains(body, `<time datetime="2026-11-06T12:00:00Z">`) {
		t.Fatal("no checked time")
	}
	if strings.Contains(body, "<button") && strings.Contains(body, "Require it") {
		t.Fatal("setup has buttons already")
	}
	if strings.Contains(body, "You can see the setup but not change it") {
		t.Fatal("an admin sees the read-only line")
	}
	if n := strings.Count(body, "button primary") + strings.Count(body, `<button type="submit" class="primary">`); n != 1 {
		t.Fatalf("%d filled buttons, want 1", n)
	}
	// The row behind carries the same count.
	if !strings.Contains(between(body, `id="feature-setup"`, `</a>`), ">4 left<") {
		t.Fatal("no count")
	}
}

// With a step left above, the checks under the steps don't say that nothing
// waits for you (#529).
func TestSetupOtherChecksWithAStepLeft(t *testing.T) {
	t.Parallel()

	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyRequired, setupcheck.Problem, "Require Mergepace's check")}}
	body := setupBody(t, f, "admin")
	inOrder(t, body, "Still checking: three needed steps left", "Other checks", "Nothing else is waiting for you: only the steps above.")
	if strings.Contains(body, "Nothing is waiting for you") {
		t.Fatalf("says nothing waits with a step left:\n%s", body)
	}
}

func TestSetupNothingToDo(t *testing.T) {
	t.Parallel()

	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	browser, site, _ := doneApp(t, "admin", append(requiredDone(), f.rows[0]), true, true)
	_, body := get(t, browser, site+"/settings?repo=acme/app&open=setup")
	for _, want := range []string{"All set", "Nothing is waiting for you. If something breaks, it shows up here and on Today."} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "to do</span>") {
		t.Fatal("badge at 0")
	}
}

func TestSetupBeforeFirstCheckAndNoApp(t *testing.T) {
	t.Parallel()

	body := setupBody(t, &fakeSetup{}, "admin")
	if !strings.Contains(body, "Mergepace is checking this repository now. Reload in a minute.") || strings.Contains(body, "Nothing is waiting for you") {
		t.Fatalf("before the first check:\n%s", body)
	}
	if strings.Contains(body, "to do</span>") {
		t.Fatal("badge before the first check")
	}
	site, app := connectorApp(t, "admin")
	app.Setup = nil
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if code != http.StatusOK || !strings.Contains(body, "needs the Mergepace GitHub App") {
		t.Fatalf("no app: %d\n%s", code, body)
	}
}

func TestSetupReadOnlyLine(t *testing.T) {
	t.Parallel()

	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	const line = "You can see the setup but not change it. People with admin access to the repository can fix these."
	if body := setupBody(t, f, "write"); !strings.Contains(body, line) {
		t.Fatal("a writer doesn't see the read-only line")
	}
	if body := setupBody(t, f, "admin"); strings.Contains(body, line) {
		t.Fatal("an admin sees the read-only line")
	}
}

// Setup is no tab: Settings' row says how much is left, and leads to it: the
// two checks here, Who works here and Write a first task.
func TestSetupRowSaysWhatIsLeft(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	p := row(setupcheck.KeyTests, setupcheck.Problem, "Tests")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{p, p, row(setupcheck.KeyInstalled, setupcheck.Done, "x")}}
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app")
	if at := between(body, `id="feature-setup"`, `</a>`); !strings.Contains(at, `href="/settings?repo=acme/app&amp;open=setup"`) || !strings.Contains(at, ">4 left<") {
		t.Fatalf("Settings doesn't say 4 steps are left\n%s", at)
	}
}

func TestSetupHiddenRepositoryIs404(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{}
	browser, _ := signIn(t, site, "good")
	if code, _ := get(t, browser, site.URL+"/r/other/secret/setup"); code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", code)
	}
}

// Optional rows are choices, not steps: they never count in "x of N done",
// so a repository with every step done is all set whatever they say.
func TestSetupOptionalRowsNotCounted(t *testing.T) {
	t.Parallel()

	rows := []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyRequired, setupcheck.Problem, "Require Mergepace's check"),
		row(setupcheck.KeyAlerts, setupcheck.Optional, "Code scanning alerts"),
		row(setupcheck.KeyDocsWatch, setupcheck.Optional, "Docs kept in step"),
		row(setupcheck.KeyAdminBypass, setupcheck.Optional, "If Mergepace is down, nobody can merge here"),
	}
	d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
	if d.Total != 2 || d.Progress != "1 of 2 done" || len(d.Optional) != 3 {
		t.Fatalf("total %d, progress %q, optional %d", d.Total, d.Progress, len(d.Optional))
	}
	rows[1].State = setupcheck.Done
	d = setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
	if d.Progress != "2 of 2 done" || d.Problems != 0 {
		t.Fatalf("all steps done: %q, %d problems", d.Progress, d.Problems)
	}
}

// "Require Mergepace's check" blocked by the plan is an info line under
// Done with a plain link (#2930): never a card, never a button, put off or
// not, and it doesn't make Setup unfinished.
func TestSetupPlanStepIsAnInfoLine(t *testing.T) {
	t.Parallel()

	rows := []setupcheck.Row{requireRow("plan"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}
	billing := []codehost.Link{{Text: "GitHub Team for this organization", URL: "https://host.example/acme/billing"}, {Text: "Pro plan", URL: "https://host.example/billing"}}
	for _, off := range [][]string{nil, {setupcheck.KeyRequired}} {
		d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true, Require: true, Billing: billing}, off)
		if d.Headline != "All set" || d.Progress != "2 of 2 done" || d.PutOff || len(d.Todo) != 0 || len(d.Done) != 2 {
			t.Fatalf("put off %v: %q %q %+v", off, d.Headline, d.Progress, d.Todo)
		}
		if got := d.Done[0]; got.Title != "Note for plan" || got.Detail != "Note detail." {
			t.Fatalf("info line says why: %+v", got)
		}
		if got := d.Done[0]; got.Key != putOffRequired || got.Link != "GitHub Team for this organization ↗" || got.Href != "https://host.example/acme/billing" || len(got.Links) != 0 {
			t.Fatalf("info line: %+v", got)
		}
	}
	// A host with nowhere to send the person: no link.
	d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
	if d.Done[0].Link != "" || len(d.Todo) != 0 {
		t.Fatalf("no billing links: %+v", d.Done[0])
	}
	// Any other problem on that row is still a step.
	for _, problem := range []string{"unpinned", "other_app", "ready"} {
		d = setupRows("https://github.com", "acme/app", "", []setupcheck.Row{requireRow(problem), rows[1]}, setupCan{Edit: true, Require: true}, nil)
		if len(d.Todo) != 1 {
			t.Fatalf("%s: %q %+v", problem, d.Headline, d.Todo)
		}
	}

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: rows}}
	srv, app, _, c := setupSite(t, f)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	for _, want := range []string{"Still checking: two needed steps left", `aria-valuetext="2 of 6 needed steps done · 2 still being read · 1 blocked by your plan"`, `<span class="hint">2 of 6 needed steps done · 2 still being read · 1 blocked by your plan</span>`, `/organizations/acme/settings/billing" rel="noopener noreferrer">GitHub Team for this organization ↗</a>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
	if !strings.Contains(body, "Note for plan") || !strings.Contains(body, "Note detail.") {
		t.Fatalf("the plan note is missing\n%s", body)
	}
	for _, bad := range []string{"Not now", "Put off", "Pick your team", "to do</span>"} {
		if strings.Contains(body, bad) {
			t.Fatalf("page has %q\n%s", bad, body)
		}
	}
	if n, _ := app.setupTab(t.Context(), "acme/app"); n != 2 { // Who works here, Write a first task
		t.Fatalf("badge counts the plan step: %d", n)
	}
	// No filled button on the page links off-site.
	if strings.Contains(body, `<a class="button primary" href="https://`) {
		t.Fatalf("a filled button leaves the site\n%s", body)
	}
}

// The plan links come from the code host's adapter: the App's web
// address (an Enterprise server's too), or github.com without the App.
func TestSetupBillingFromTheCodeHost(t *testing.T) {
	t.Parallel()

	s := &Server{}
	got := s.billing("acme/app")
	if len(got) != 2 || got[0].URL != "https://github.com/organizations/acme/settings/billing" || got[1].URL != "https://github.com/settings/billing" {
		t.Fatalf("without the App: %+v", got)
	}
	key := testAppKey(t)
	s.App = ghapp.New(1, key, "https://ghe.example.com/api/v3")
	got = s.billing("acme/app")
	if len(got) != 2 || got[0].URL != "https://ghe.example.com/organizations/acme/settings/billing" || !strings.Contains(got[0].Text, "organization") {
		t.Fatalf("with the App (web %s): %+v", s.webBase(), got)
	}
}

// #2667: the Setup page's security alerts row keeps the open count for
// people who may see the repository's alerts (can.Alerts: a writer, or
// sign-in off) and leaves it out for anyone else; a text it can't take
// the number out of is left out whole (fail closed). The row Mergepace
// keeps is unchanged.
func TestSetupAlertsRowCount(t *testing.T) {
	t.Parallel()
	on := setupcheck.Row{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Title: "Security alerts are on", Detail: "Dependabot alerts are on. 12 open.", Count: 12}
	detail := func(row setupcheck.Row, can setupCan) string {
		for _, list := range func(d setupData) [][]setupRow { return [][]setupRow{d.Todo, d.Done, d.Optional} }(setupRows("https://github.com", "acme/app", "", []setupcheck.Row{row}, can, nil)) {
			for _, r := range list {
				if r.Key == setupcheck.KeyAlerts {
					if !can.Alerts && r.Count != 0 {
						t.Errorf("row keeps Count %d", r.Count)
					}
					return r.Detail
				}
			}
		}
		t.Fatal("no security alerts row")
		return ""
	}
	if got := detail(on, setupCan{Alerts: true}); got != on.Detail {
		t.Errorf("may see alerts: %q", got)
	}
	if got := detail(on, setupCan{Edit: true}); got != "Dependabot alerts are on." {
		t.Errorf("may not see alerts: %q", got)
	}
	odd := on
	odd.Detail = "12 Dependabot alerts are open."
	if got := detail(odd, setupCan{}); got != "" {
		t.Errorf("a text without the usual ending: %q, want none", got)
	}
	off := setupcheck.Row{Key: setupcheck.KeyAlerts, State: setupcheck.Optional, Title: "Security alerts are off", Detail: "Turn on alerts."}
	if got := detail(off, setupCan{}); got != off.Detail {
		t.Errorf("off: %q", got)
	}
	if on.Count != 12 || on.Detail != "Dependabot alerts are on. 12 open." {
		t.Errorf("kept row changed: %+v", on)
	}
}

func TestSetupSaysConflictFixesAddStarts(t *testing.T) {
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	if body := setupBody(t, f, "admin"); !strings.Contains(body, "adds builder starts") || !strings.Contains(body, "/merging?open=conflict") || strings.Contains(body, "under Settings") {
		t.Fatalf("no line about conflict fixes\n%s", body)
	}
	// It sits below the checks with the other lines, not at the top.
	body := setupBody(t, f, "admin")
	inOrder(t, body, "Nothing else is waiting for you", `id="setup-conflicts"`)
}

// #2768: the Setup tab is the one checklist: Get started's steps first,
// then the checks, then "Your team", which links to Agents.
func TestSetupIsTheOneChecklist(t *testing.T) {
	t.Parallel()

	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	body := setupBody(t, f, "admin")
	inOrder(t, body, `id="first-run"`, `data-step="agent"`, `aria-label="Steps to get started"`, `id="setup-step-4"`, `href="/r/acme/app/agents?open=z_team"`, "Nothing else is waiting for you")
	if strings.Contains(body, "Get started, step") {
		t.Fatalf("the steps are shown twice\n%s", body)
	}
	if i := strings.Index(body, `id="setup-conflicts"`); i >= 0 && i < strings.Index(body, `id="first-run"`) {
		t.Fatal("the conflict note opens the page")
	}
}

// Every link Setup renders to Rules, Agents or Setup ends in the id of the
// control it is about, and that id is on the page it names (#3220).
func TestSetupLinksNameTheControlTheyFix(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyAgent, setupcheck.Problem, "No agent yet"),
		row(setupcheck.KeyReviewers, setupcheck.Problem, "A rule needs 2 reviewer agents"),
	}}
	browser, _ := signIn(t, site, "good")
	_, setup := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	// The tabs at the top are pages, not fixes.
	_, afterTabs, _ := strings.Cut(setup, "</nav>")
	links := regexp.MustCompile(`href="(/r/acme/app/(?:rules|agents)[^"#]*)(#[^"]*)?"`).FindAllStringSubmatch(afterTabs, -1)
	if len(links) == 0 {
		t.Fatalf("Setup links to no other page\n%s", setup)
	}
	pages := map[string]string{}
	for _, m := range links {
		page, id := m[1], strings.TrimPrefix(m[2], "#")
		if _, panel, ok := strings.Cut(page, "/agents?open="); ok && id == "" {
			panel, _, _ = strings.Cut(panel, "&")
			if _, body := get(t, browser, site.URL+html.UnescapeString(page)); !strings.Contains(body, `data-panel="`+panel+`"`) {
				t.Errorf("link to %s opens no panel", page)
			}
			continue
		}
		if strings.HasSuffix(page, "/agents") {
			continue // the whole page
		}
		if id == "" {
			t.Errorf("link to %s names no control", page)
			continue
		}
		body, ok := pages[page]
		if !ok {
			_, body = get(t, browser, site.URL+page)
			_, body = get(t, browser, site.URL+page+openMore(page))
		}
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Errorf("link to %s#%s: the page has no such id", page, id)
		}
	}
	if !strings.Contains(setup, `href="/r/acme/app/merging?open=level">Open the reviewer count on Merging<`) {
		t.Errorf("the reviewers row doesn't land on the reviewer count\n%s", setup)
	}
}

// One state, one number: the tab, Overview, All repositories, the Setup
// headline and Agents all show the same count of Setup steps left, and a
// step still being read or one only a paid plan allows isn't in it (#2921).
func TestSetupLeftIsOneNumberEverywhere(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	app.firstLabels.noteDone("acme/app")
	plan := setupcheck.Row{Key: putOffRequired, State: setupcheck.Problem, Problem: string(setupcheck.RequirePlan), Title: "Require"}
	unknown := setupcheck.Row{Key: setupcheck.KeyEvents, State: setupcheck.Unknown, Title: "GitHub reaches Mergepace", Detail: "Couldn't be read."}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "x"),
		row(setupcheck.KeyTests, setupcheck.Problem, "Tests"), plan, unknown,
	}}
	browser, _ := signIn(t, site, "good")
	_, setup := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	_, over := get(t, browser, site.URL+"/r/acme/app/live")
	_, agents := getTeam(t, browser, site.URL+"/r/acme/app/agents")
	for name, w := range map[string][2]string{
		"Setup page": {setup, "One other check to look at"}, "Settings' row": {setup, ">1 left<"},
		"Today": {over, "Finish setup"},
	} {
		if !strings.Contains(w[0], w[1]) {
			t.Errorf("%s doesn't show %q", name, w[1])
		}
	}
	if strings.Contains(agents, "Everything it needs is connected") {
		t.Error("Agents says everything is connected with a Setup step left")
	}
	org := app.orgPage(context.Background(), []string{"acme/app"})
	found := false
	for _, g := range org.Groups {
		for _, r := range g.Rows {
			if r.Name == "acme/app" {
				found = true
				if r.setupTodo != 1 {
					t.Errorf("All repositories shows %d Setup steps, want 1", r.setupTodo)
				}
			}
		}
	}
	if !found {
		t.Error("All repositories has no row for the repository")
	}

	// Done: 0 everywhere.
	browser, done, _ := doneApp(t, "admin", requiredDone(), true, true)
	_, setup = get(t, browser, done+"/settings?repo=acme/app&open=setup")
	_, over = get(t, browser, done+"/r/acme/app/today")
	if !strings.Contains(setup, "All set") || strings.Contains(setup, "Setup (") || strings.Contains(over, "Finish setup") {
		t.Error("a finished repository still shows Setup steps left")
	}
}

// #3588: the usage report's change keeps .claude/settings.json's own key
// order and indent, adding ours after what's there, so the pull request's
// diff shows only added lines: every line of the file is still there, in
// the same order (one may gain a comma).
func TestMergeUsageSettingsKeepsOrder(t *testing.T) {
	t.Parallel()

	const server = "https://mp.acme.test"
	for name, existing := range map[string]string{
		"two spaces": `{
  "model": "opus",
  "permissions": {
    "deny": [],
    "allow": [
      "Bash(go test:*)"
    ]
  },
  "env": {
    "ZED": "1",
    "ALPHA": "2"
  },
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "echo <stop> & done"
          }
        ]
      }
    ],
    "PostToolUse": []
  },
  "cleanupPeriodDays": 30
}
`,
		"tabs": "{\n\t\"zeta\": true,\n\t\"env\": {\n\t\t\"B\": \"x\"\n\t},\n\t\"alpha\": null\n}\n",
	} {
		got, err := mergeUsageSettings([]byte(existing), true, server, false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out := strings.Split(string(got), "\n")
		at := 0
		for _, line := range strings.Split(existing, "\n") {
			for at < len(out) && out[at] != line && out[at] != line+"," {
				at++
			}
			if at == len(out) {
				t.Fatalf("%s: line %q changed, moved or went:\n%s", name, line, got)
			}
			at++
		}
		if n := strings.Count(string(got), "mergepace-usage.sh"); n != 3 {
			t.Errorf("%s: the hook runs %d times, want 3", name, n)
		}
		if !strings.Contains(string(got), `"MERGEPACE_URL": "`+server+`"`) {
			t.Errorf("%s: no MERGEPACE_URL:\n%s", name, got)
		}
		if again, err := mergeUsageSettings(got, true, server, false); err != nil || !bytes.Equal(again, got) {
			t.Errorf("%s: merging again changed it:\n%s", name, again)
		}
	}
	// Ours goes after what is there: env's own keys first, then ours.
	got, _ := mergeUsageSettings([]byte(`{"env":{"ZED":"1"},"model":"opus"}`), true, server, true)
	if i, j, k := bytes.Index(got, []byte(`"ZED"`)), bytes.Index(got, []byte(`"MERGEPACE_USAGE_MODE"`)), bytes.Index(got, []byte(`"model"`)); i < 0 || j < i || k < j {
		t.Errorf("order: %s", got)
	}
}

// #3588: every link from Setup to Agents › Add an agent opens the box
// (?add), not only when no agent is there yet: one click fewer.
func TestSetupAddAgentLinksOpenTheBox(t *testing.T) {
	t.Parallel()

	const want = "/r/acme/app/agents?open=addagent"
	if got := setupPickAccountHref("acme/app"); got != want {
		t.Errorf("Pick an account: %q", got)
	}
	const wantTeam = "/r/acme/app/agents?open=addagent"
	if got := reviewersFixHref("acme/app"); got != wantTeam {
		t.Errorf("reviewers' fix: %q", got)
	}
	for _, key := range []string{setupcheck.KeyAgent, keyAgentPlan, keyReviewerAccount, setupcheck.KeyReviewers} {
		found := false
		for _, l := range cardActions("https://github.com", "acme/app", "", setupcheck.Row{Key: key, State: setupcheck.Problem}, setupCan{Edit: true}) {
			if strings.Contains(l.Href, "/agents#add") {
				t.Errorf("%s: %q scrolls without opening the box", key, l.Href)
			}
			found = found || l.Href == want || (key == setupcheck.KeyReviewers && l.Href == wantTeam)
		}
		if !found {
			t.Errorf("%s: no link to %s", key, want)
		}
	}
	rows := requiredDone()
	for i := range rows {
		if rows[i].Key == setupcheck.KeyAgent {
			rows[i].State = setupcheck.Problem
		}
	}
	rows = append(rows, setupcheck.Row{Key: setupcheck.KeyReviewers, State: setupcheck.Problem, Title: "Reviewers"})
	d := flowOf(rows, false)
	opens := 0
	for _, st := range d.Flow {
		links := st.Links
		if st.Row != nil {
			links = append(slices.Clone(links), st.Row.Links...)
		}
		for _, l := range links {
			if strings.Contains(l.Href, "/agents#add") {
				t.Errorf("step %q: %q scrolls without opening the box", st.Title, l.Href)
			}
			if l.Href == want || l.Href == wantTeam {
				opens++
			}
		}
	}
	if opens < 2 { // Connect your agents, A second reviewer account
		t.Errorf("%d links open the box, want 2 or more: %+v", opens, d.Flow)
	}
}

// #3588 (from #3569): Pause is under Today's answer only, where the design
// puts it, and opens its panel; the other tabs show no Pause, and no page a
// second form of it.
func TestPauseFormOnlyOnToday(t *testing.T) {
	t.Parallel()

	browser, site, _ := doneApp(t, "admin", requiredDone(), true, true)
	const form, open = `action="/r/acme/app/pause"`, `id="pause-open"`
	code, body := get(t, browser, site+"/r/acme/app/today")
	if code != http.StatusOK || strings.Contains(body, form) || strings.Count(body, open) != 1 {
		t.Fatalf("Today: %d, want Pause once and no form:\n%s", code, body)
	}
	if code, body = get(t, browser, site+"/r/acme/app/today?open=pause"); code != http.StatusOK || strings.Count(body, form) != 1 {
		t.Fatalf("Pause's panel: %d, want the form once:\n%s", code, body)
	}
	for _, path := range []string{"/setup", "/merging", "/agents"} {
		code, body := get(t, browser, site+tabAt(path))
		if code != http.StatusOK || strings.Contains(body, form) || strings.Contains(body, open) {
			t.Errorf("%s: %d, has a Pause form", path, code)
		}
	}
}

// #5644: the page has one count of its steps. "Setup is done" shows exactly
// when it says every needed step is done, and optional or plan-blocked steps
// are named in it, never counted as needed.
func TestSetupOneStepCount(t *testing.T) {
	t.Parallel()

	d := &setupData{Flow: []setupStep{
		{Done: true}, {Done: true}, {},
		{Optional: true}, {Optional: true, Done: true}, {Note: true},
	}}
	d.Count = setupCountOf(d.Flow, nil)
	if got, want := d.StepsLine(), "2 of 3 needed steps done · 1 optional left · 1 blocked by your plan"; got != want || d.AllDone() {
		t.Fatalf("steps line %q (all done %v), want %q and not done", got, d.AllDone(), want)
	}
	d.Flow[2].Done = true
	d.Count = setupCountOf(d.Flow, nil)
	if got, want := d.StepsLine(), "3 of 3 needed steps done · 1 optional left · 1 blocked by your plan"; got != want || !d.AllDone() {
		t.Fatalf("steps line %q (all done %v), want %q and done", got, d.AllDone(), want)
	}
	if text := d.DoneCard().Text; !strings.Contains(text, d.StepsLine()) || strings.Contains(text, "All 6") {
		t.Fatalf("the done card counts differently from the progress line: %q", text)
	}
	if d.StepNeed() != 3 || d.StepNeedDone() != 3 {
		t.Fatalf("progress bar %d of %d, want 3 of 3", d.StepNeedDone(), d.StepNeed())
	}
}

// The heading says what is left by its kind; the other checks part is the
// link to them, with the number their own section shows.
func TestSetupHeading(t *testing.T) {
	t.Parallel()
	needed, open, done := setupStep{}, setupStep{Optional: true}, setupStep{Optional: true, Done: true}
	reading := setupStep{Unread: true}
	broken := setupRow{Row: row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")}
	unread := setupRow{Row: row(setupcheck.KeyEvents, setupcheck.Unknown, "GitHub reaches Mergepace")}
	server := setupRow{Row: row(setupcheck.KeyProxy, setupcheck.Problem, "Only whoever runs the server sees it")}
	for name, tc := range map[string]struct {
		flow        []setupStep
		todo        []setupRow
		want, other string
	}{
		"one optional":             {[]setupStep{open, done}, nil, "One optional step left", ""},
		"two optional":             {[]setupStep{open, open}, nil, "Two optional steps left", ""},
		"nothing left":             {[]setupStep{done}, nil, "as counted", ""},
		"a needed step left":       {[]setupStep{needed}, nil, "One needed step left", ""},
		"a step the plan blocks":   {[]setupStep{{Note: true}}, nil, "as counted", ""},
		"needed and optional":      {[]setupStep{needed, needed, open}, nil, "Two needed steps and one optional step left", ""},
		"all three":                {[]setupStep{needed, open}, []setupRow{broken}, "One needed step, one optional step, and", "one other check to look at"},
		"optional and one check":   {[]setupStep{open, open}, []setupRow{broken}, "Two optional steps, and", "one other check to look at"},
		"optional and two checks":  {[]setupStep{open}, []setupRow{broken, broken}, "One optional step, and", "two other checks to look at"},
		"only a check":             {[]setupStep{done}, []setupRow{broken}, "", "One other check to look at"},
		"a check still being read": {[]setupStep{open}, []setupRow{unread}, "One optional step left", ""},
		"a step still being read":  {[]setupStep{reading}, nil, stillChecking, ""},
		"some still being read":    {[]setupStep{needed, reading}, nil, "Still checking: one needed step left", ""},
		"the server's own check":   {[]setupStep{done}, []setupRow{server}, "as counted", ""},
	} {
		d := &setupData{Flow: append([]setupStep{{Done: true}}, tc.flow...), Todo: tc.todo, Headline: "as counted"}
		d.Count = setupCountOf(d.Flow, d.Todo)
		if got, other := d.Heading(), d.HeadingOther(); got != tc.want || other != tc.other {
			t.Errorf("%s: %q and %q, want %q and %q", name, got, other, tc.want, tc.other)
		}
	}
}

// With every needed step done, Setup, Team and Today answer "am I done?"
// the same way: optional steps are optional on all three, and what needs a
// person is one number on Agents and Today.
func TestSetupDoneIsSaidTheSameWay(t *testing.T) {
	t.Parallel()
	usage := row(setupcheck.KeyUsageReport, setupcheck.Problem, "Set up the usage report")
	usage.Problem = "usage_none"
	pages := func(rows []setupcheck.Row) (setup, team, today string) {
		browser, site, app := doneApp(t, "admin", rows, true, true)
		_, setup = get(t, browser, site+"/settings?repo=acme/app&open=setup")
		_, today = get(t, browser, site+"/r/acme/app/live")
		// Team's card with every agent it needs connected.
		d := pageData{Repo: "acme/app", Tab: tabAgents}
		r := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
		r.Header.Set("HX-Request", "true")
		app.agentsAdd(r, &d)
		d.Add.PlanOK, d.Add.PlanLoading, d.Add.Everything = true, false, true
		w := httptest.NewRecorder()
		app.renderHX(w, r, "agents", "needs", d)
		return setup, w.Body.String(), today
	}

	const optional = `Optional, when you like: <a href="/settings?repo=acme/app&amp;open=setup#setup-step-7">Usage reports</a>.`
	setup, team, today := pages(append(requiredDone(), usage))
	has(t, setup, "One optional step left")
	has(t, today, optional)
	has(t, team, "Everything it needs is connected.", optional)

	broken := row(setupcheck.KeyReferences, setupcheck.Problem, "Agent rules name a file that is gone")
	setup, team, today = pages(append(requiredDone(), usage, broken))
	// The choice of rules is optional: nothing to look at.
	has(t, setup, `One optional step, and <a href="#setup-other">one other check to look at</a>`, "Other checks · 1 to look at")
	has(t, today, broken.Title)
	has(t, team, `<a href="/settings?repo=acme/app&amp;open=setup">1 Setup step left</a>`)
	if strings.Contains(setup, "things left") || strings.Contains(team, "Everything it needs") {
		t.Errorf("a page still says it another way: Setup %v, Team:\n%s", strings.Contains(setup, "things left"), team)
	}
}

// Every reason a start is held for has its own words on the Report: it said
// "for another reason (review parallel)".
func TestEveryHoldHasWords(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../dispatch/decide.go")
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile(`(?m)^\s+Hold[A-Z]\w+\s+HoldCode = "(\w+)"`).FindAllSubmatch(src, -1)
	if len(codes) < 10 {
		t.Fatalf("found %d hold codes in internal/dispatch/decide.go", len(codes))
	}
	for _, c := range codes {
		if string(c[1]) == "main_broken" {
			continue // only merges wait then: no start is held, so the Report doesn't count it
		}
		if startHeldWords[string(c[1])] == "" {
			t.Errorf("no words for a start held for %q", c[1])
		}
	}
}

// #5644: runs marked reported with no usage numbers behind them are not
// known, so Setup's usage row and the home page agree.
func TestUsageCoverageNeedsNumbers(t *testing.T) {
	t.Parallel()

	noNumbers := orgRepoUsage{rows: true, cover: usage.Coverage{Ran: 992, Unknown: 3}}
	if c := noNumbers.coverage(); c.Ran != 0 || c.Unknown != 995 {
		t.Fatalf("coverage with no numbers: %+v, want 0 of 995 known", c)
	}
	withNumbers := orgRepoUsage{rows: true, reported: true, usage: 5, cover: usage.Coverage{Ran: 992, Unknown: 3}}
	if c := withNumbers.coverage(); c.Ran != 992 || c.Unknown != 3 {
		t.Fatalf("coverage with numbers: %+v", c)
	}
}

// #5630: whoever runs the server sees on Setup the server file's code
// accounts that wait for GitHub to confirm them, with the one next step;
// nobody else sees them, and with none there is no row. Accounts on
// another code host aren't this server's to confirm.
func TestSetupShowsPendingLinksToServerAdmins(t *testing.T) {
	t.Parallel()
	page := func(admin string, list []store.PendingLink) string {
		t.Helper()
		f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{requireRow("ready")}}}
		srv, app, _, c := setupSite(t, f)
		app.ServerAdmins = []string{admin}
		// The test's GitHub has its own address: the fake's links on
		// "github.com" are on this server's code host.
		for i := range list {
			if list[i].Host == "github.com" {
				list[i].Host = app.GitHub.Host()
			}
		}
		db := &fakePendingLinks{list: list}
		app.LevelsDB = func() LevelsStore { return db }
		_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
		return body
	}
	list := func() []store.PendingLink {
		return []store.PendingLink{{Host: "github.com", Owner: "beta", Org: "FABRIKAM"}, {Host: "gitlab.example", Owner: "gamma", Org: "FABRIKAM"}}
	}
	body := page("octo", list())
	inOrder(t, body, `id="setup-pending_links"`, "Waiting for GitHub to confirm beta",
		"The server&#39;s file adds beta to the workspace FABRIKAM. Install Mergepace on beta on GitHub: it joins FABRIKAM as soon as GitHub confirms.")
	if strings.Contains(body, "gamma") {
		t.Error("an account on another code host is shown")
	}
	if body := page("someone-else", list()); strings.Contains(body, "setup-pending_links") || strings.Contains(body, "beta") {
		t.Error("someone who doesn't run the server sees the pending links")
	}
	if body := page("octo", nil); strings.Contains(body, "setup-pending_links") || strings.Contains(body, "to confirm") {
		t.Error("a pending links row with none")
	}
}

// The pending links card's one action installs the app on another
// account.
func TestPendingLinksCardInstalls(t *testing.T) {
	t.Parallel()
	row, _ := setupcheck.PendingLinksRow("GitHub", []setupcheck.PendingLink{{Account: "beta", Org: "FABRIKAM"}}, false)
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{row}, setupCan{Admin: true, AppInstall: "https://github.com/apps/mergepace/installations/new"}, nil)
	if len(d.Todo) != 1 || len(d.Todo[0].Links) != 1 || d.Todo[0].Links[0].Text != "Install on GitHub ↗" ||
		d.Todo[0].Links[0].Href != "https://github.com/apps/mergepace/installations/new" {
		t.Fatalf("card: %+v", d.Todo)
	}
	d = setupRows("https://github.com", "acme/app", "", []setupcheck.Row{row}, setupCan{Admin: true}, nil)
	if len(d.Todo) != 1 || len(d.Todo[0].Links) != 0 {
		t.Fatalf("without the app's address: %+v", d.Todo)
	}
}
