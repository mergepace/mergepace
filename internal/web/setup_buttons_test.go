package web

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// The one filled button goes on the first to-do row that has a link, not
// on an Unknown row without one.
func TestSetupPrimaryButtonSkipsRowsWithoutLinks(t *testing.T) {
	t.Parallel()

	d := setupRows("https://github.com", "acme/app", "https://docs.example/ci.md", []setupcheck.Row{
		{Key: setupcheck.KeyRequired, State: setupcheck.Problem, Problem: "other", Title: "No links"},
		{Key: setupcheck.KeyTests, State: setupcheck.Problem, Title: "Run your tests"},
	}, setupCan{Edit: true, Require: true}, nil)
	if len(d.Todo) != 2 || len(d.Todo[0].Links) != 0 || len(d.Todo[1].Links) == 0 {
		t.Fatalf("rows: %+v", d.Todo)
	}
	if !d.Todo[1].Links[0].Primary {
		t.Error("no filled button on the first row with a link")
	}
	if d.Todo[1].Links[0].Href != "https://docs.example/ci.md" {
		t.Errorf("docs link: %+v", d.Todo[1].Links[0])
	}
}

// GitHub's 422 already_exists (the label was made meanwhile) counts as
// done for "Create the label"; any other 422 is still an error.
func TestSetupLabelAlreadyThere(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	srv, _, h, c := setupSite(t, f)
	h.label = http.StatusUnprocessableEntity
	h.labelBody = `{"message":"Validation Failed","errors":[{"resource":"Label","code":"already_exists","field":"name"}]}`
	pressLabelOK(t, c, srv.URL)

	h.labelBody = `{"message":"Validation Failed","errors":[{"resource":"Label","code":"invalid","field":"color"}]}`
	if code, _, body := press(t, c, srv.URL, "label"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Couldn&#39;t reach GitHub just now. Try again in a minute.") {
		t.Fatalf("another 422: %d\n%s", code, body)
	}
}

func TestSetupButtonsWhenGitHubRefuses(t *testing.T) {
	t.Parallel()

	removed := row(setupcheck.KeyPostCheck, setupcheck.Problem, "Every merge into main is blocked")
	removed.Problem = "checks_permission_removed"
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{removed, labelRow(), requireRow("ready")}}}
	srv, _, h, c := setupSite(t, f)

	h.label = http.StatusForbidden
	code, _, body := press(t, c, srv.URL, "label")
	inOrder(t, body, "Give agents something to do", "Create the label", "Open issues on GitHub ↗", "Review on GitHub ↗",
		"Creating it needs &#34;Let Mergepace manage labels&#34;. Without it: on GitHub, open Issues, then Labels, then New label, and name it agent-ready.", "Require Mergepace&#39;s check")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("label refused: %d", code)
	}
	h.label = http.StatusInternalServerError
	if code, _, body := press(t, c, srv.URL, "label"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Couldn&#39;t reach GitHub just now. Try again in a minute.") {
		t.Fatalf("label failed: %d\n%s", code, body)
	}

	h.prHost.mu.Lock()
	h.ruleset = "403"
	h.prHost.mu.Unlock()
	code, _, body = press(t, c, srv.URL, "require")
	inOrder(t, body, "Require Mergepace&#39;s check", "Administration: Read and write", "Do it by hand on GitHub instead")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("require refused: %d", code)
	}

	h.prHost.mu.Lock()
	h.ruleset, h.sets = "", `[{"id":5,"name":"`+CheckName+`","source_type":"Repository"}]`
	h.prHost.mu.Unlock()
	h.rulesErr = http.StatusForbidden
	code, _, body = press(t, c, srv.URL, "unrequire")
	// Shown on the card the button is on: "Every merge into main is blocked".
	inOrder(t, body, "Require Mergepace&#39;s check", "Every merge into main is blocked", "GitHub refused. Mergepace may not change rulesets here")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("unrequire refused: %d", code)
	}

	// Checking again fails before anything is kept: said, with what to do.
	f.mu.Lock()
	f.err = errors.New("network down")
	f.mu.Unlock()
	if code, _, body := press(t, c, srv.URL, "check"); code != http.StatusServiceUnavailable || !strings.Contains(body, "Couldn&#39;t reach GitHub just now. Try again in a minute.") {
		t.Fatalf("check again failed: %d\n%s", code, body)
	}
	f.mu.Lock()
	f.err = setupcheck.ErrNotListed
	f.mu.Unlock()
	// The Runner forgets the repository: the page says why, not that a
	// check is running.
	if code, _, body := press(t, c, srv.URL, "check"); code != http.StatusServiceUnavailable || !strings.Contains(body, "doesn&#39;t list this repository") ||
		strings.Contains(body, "checking this repository now") {
		t.Fatalf("check again, not listed: %d\n%s", code, body)
	}
}

// With nothing to do, the one filled button is the status issue's "Turn it
// on ↗", even when the admin bypass row (which makes merging looser) comes
// first; that one is never filled.
func TestSetupPrimaryButtonMovesToOptionalWhenAllDone(t *testing.T) {
	t.Parallel()

	view := &statusIssueView{Web: "https://ghe.example.com", Repo: "acme/app", Branch: "main", CanEdit: true}
	installed := setupcheck.Row{Key: setupcheck.KeyInstalled, State: setupcheck.Done, Title: "Installed"}
	bypass := setupcheck.Row{Key: setupcheck.KeyAdminBypass, State: setupcheck.Optional, Title: "Admin bypass"}
	status := setupcheck.Row{Key: setupcheck.KeyStatusIssue, State: setupcheck.Optional, Title: "Tell me on GitHub"}
	primary := func(rows []setupRow) (out []string) {
		for _, r := range rows {
			for _, l := range r.Links {
				if l.Primary {
					out = append(out, r.Key+": "+l.Text)
				}
			}
		}
		return out
	}
	for _, tc := range []struct {
		name string
		rows []setupcheck.Row
		want string
	}{
		{"status issue only", []setupcheck.Row{installed, status}, "status_issue: Open the pull request"},
		{"admin bypass first", []setupcheck.Row{installed, bypass, status}, "status_issue: Open the pull request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setupRows("https://ghe.example.com", "acme/app", "", tc.rows,
				setupCan{Edit: true, Require: true, StatusIssue: view}, nil)
			if len(d.Todo) != 0 || len(d.Optional) != len(tc.rows)-1 {
				t.Fatalf("rows: %+v", d)
			}
			if got := primary(d.Optional); len(got) != 1 || got[0] != tc.want {
				t.Errorf("filled buttons %q, want only %q", got, tc.want)
			}
		})
	}
	// With only the admin bypass left, no button is filled.
	d := setupRows("https://ghe.example.com", "acme/app", "", []setupcheck.Row{installed, bypass},
		setupCan{Edit: true, Require: true}, nil)
	if len(d.Optional) != 1 || len(d.Optional[0].Links) == 0 {
		t.Fatalf("admin bypass row has no button: %+v", d.Optional)
	}
	if got := primary(d.Optional); len(got) != 0 {
		t.Errorf("filled %q, want none: it makes merging looser", got)
	}
}

// #2367: the task label row's cases are told by their Problem names, not
// by the words of the detail; a row saved before the names (no Label) is
// read by its detail until the next check. A label not known is neither
// missing (nothing offered to create it) nor there.
func TestLabelMissingOrThereByName(t *testing.T) {
	t.Parallel()

	const offer = "Mergepace can create the label; then add it."
	row := func(st setupcheck.State, problem, label, detail string) setupcheck.Row {
		return setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: st, Problem: problem, Label: label, Detail: detail}
	}
	for _, c := range []struct {
		name           string
		r              setupcheck.Row
		missing, there bool
	}{
		{"done", row(setupcheck.Done, "", "agent-ready", ""), false, true},
		{"missing", row(setupcheck.Problem, setupcheck.ProblemNoTaskLabel, "agent-ready", "Other words."), true, false},
		{"missing, whatever the words", row(setupcheck.Problem, setupcheck.ProblemNoTaskLabel, "agent-ready", "Add it to the issues."), true, false},
		{"no labelled issues", row(setupcheck.Problem, setupcheck.ProblemNoLabelledIssues, "agent-ready", offer), false, true},
		{"not known", row(setupcheck.Problem, setupcheck.ProblemTaskLabelNotKnown, "agent-ready", offer), false, false},
		{"unknown", row(setupcheck.Unknown, "", "agent-ready", offer), false, false},
		{"saved before: missing", row(setupcheck.Problem, setupcheck.ProblemNoTaskLabel, "", offer), true, false},
		{"saved before: no labelled issues", row(setupcheck.Problem, setupcheck.ProblemNoTaskLabel, "", "Add it to the issues."), false, true},
	} {
		if m, th := labelMissing(c.r), labelThere(c.r); m != c.missing || th != c.there {
			t.Errorf("%s: missing %v there %v, want %v %v", c.name, m, th, c.missing, c.there)
		}
	}
}

// No reloads (#2981): each Setup button, pressed with script, answers with
// only its own card and the steps-left count out of band; the same press
// without script still redirects (pressOK above).
func TestSetupButtonsAnswerOnlyTheirCard(t *testing.T) {
	t.Parallel()
	cases := []struct{ action, card, in string }{
		{"require", `id="setup-required"`, "todo"},
		{"check", `id="setup-required"`, "todo"},
		{"label", `id="setup-task_label"`, "todo"},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
			srv, _, _, c := setupSite(t, f)
			resp, body := pressHX(t, c, srv.URL, tc.action, tc.in)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("HX-Retarget") != "" {
				t.Fatalf("%d %v\n%s", resp.StatusCode, resp.Header, body)
			}
			if !strings.Contains(body, tc.card) || !strings.Contains(body, `hx-swap-oob="outerHTML:.tabs a[href='/r/acme/app/setup']"`) {
				t.Fatalf("no card %s or no count:\n%s", tc.card, body)
			}
			if strings.Contains(body, `id="setup-part"`) || strings.Contains(body, "<html") || strings.Count(body, `<div class="card" id=`) != 1 {
				t.Fatalf("more than the card and the count:\n%s", body)
			}
		})
	}
}

// A refused button says why inside its own card, with a 200 (htmx drops
// other answers).
func TestSetupButtonErrorStaysInItsCard(t *testing.T) {
	t.Parallel()
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{requireRow("ready")}}}
	srv, _, h, c := setupSite(t, f)
	h.prHost.mu.Lock()
	h.ruleset = "403"
	h.prHost.mu.Unlock()
	resp, body := pressHX(t, c, srv.URL, "require", "todo")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `class="ui-notice bad" role="alert"`) || strings.Contains(body, `id="setup-part"`) {
		t.Fatalf("%d\n%s", resp.StatusCode, body)
	}
}

// "Undo" on the done list answers its own line while it stays there, and
// the whole part once its row has moved to the list of steps waiting.
func TestSetupUndoAndShowAgainAnswers(t *testing.T) {
	t.Parallel()
	done := row(setupcheck.KeyRequired, setupcheck.Done, "Mergepace's check is required")
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{done}}}
	srv, _, _, c := setupSite(t, f)
	resp, body := pressHX(t, c, srv.URL, "unrequire", "done")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Retarget") != "" || !strings.Contains(body, `<li class="ui-row" id="setup-required" data-row=""`) || strings.Contains(body, `id="setup-part"`) {
		t.Fatalf("stays in done: %d\n%s", resp.StatusCode, body)
	}
	f.mu.Lock()
	f.rows = []setupcheck.Row{requireRow("ready")}
	f.mu.Unlock()
	resp, body = pressHX(t, c, srv.URL, "unrequire", "done")
	if resp.Header.Get("HX-Retarget") != "#setup-part" || resp.Header.Get("HX-Reswap") != "outerHTML" || !strings.Contains(body, `id="setup-part"`) || !strings.Contains(body, `id="feature-setup" hx-swap-oob="true"`) {
		t.Fatalf("moved: %v\n%s", resp.Header, body)
	}
	resp, body = pressHX(t, c, srv.URL, "show-again", "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Retarget") != "#setup-part" || !strings.Contains(body, `id="setup-part"`) {
		t.Fatalf("show again: %d %v\n%s", resp.StatusCode, resp.Header, body)
	}
}

// Who may merge is done when the host requires the check or the repository
// saved who may merge on Rules (#3660).
func TestFlowMergeStepDoneWhenSaved(t *testing.T) {
	t.Parallel()

	rows := requiredDone()
	for i := range rows {
		if rows[i].Key == setupcheck.KeyRequired {
			rows[i].State = setupcheck.Problem
		}
	}
	rows = append(rows, setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Done, Title: "Agents take tasks"})
	if flowStepsDoneSaved("acme/app", "https://github.com", rows, nil, firstRunSeenDone, false) {
		t.Error("done with the check not required and no saved merge rules")
	}
	if !flowStepsDoneSaved("acme/app", "https://github.com", rows, nil, firstRunSeenDone, true) {
		t.Error("not done with saved merge rules and the check not required")
	}
}

// When every step is done, Setup shows the done card with Open Today; while
// one is to do, it doesn't.
func TestSetupShowsDoneCard(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		rows []setupcheck.Row
		want bool
	}{
		{"all done", requiredDone(), true},
		{"a step to do", requiredDone()[:3], false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			browser, site, _ := doneApp(t, "admin", c.rows, true, true)
			code, body := get(t, browser, site+"/settings?repo=acme/app&open=setup")
			if code != http.StatusOK {
				t.Fatalf("%d\n%s", code, body)
			}
			has := strings.Contains(body, "✓ Setup is done") && strings.Contains(body, `href="/r/acme/app">Open Today</a>`)
			if has != c.want {
				t.Errorf("done card shown = %v, want %v\n%s", has, c.want, body)
			}
		})
	}
}

// #3920: the tests row gains the next action only when pull requests wait
// with no tests run.
func TestSetupTestsRowPointsAtNeedsNoTests(t *testing.T) {
	t.Parallel()

	row := setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests", Title: "Run your tests", Detail: "None seen."}
	for n, want := range map[int]bool{0: false, 2: true} {
		d := setupRows("https://github.com", "acme/app", "https://docs.example/ci.md", []setupcheck.Row{setupcheck.WithNoTestsWaiting(row, n)}, setupCan{Edit: true}, nil)
		if len(d.Todo) != 1 {
			t.Fatalf("rows: %+v", d.Todo)
		}
		var docs, rules bool
		for _, l := range d.Todo[0].Links {
			docs = docs || l.Href == "https://docs.example/ci.md"
			rules = rules || l.Href == "/r/acme/app/rules?open=no-tests#more-no-tests"
		}
		if !docs || rules != want || strings.Contains(d.Todo[0].Detail, "Needs no tests") != want {
			t.Errorf("%d waiting: docs %v rules link %v detail %q", n, docs, rules, d.Todo[0].Detail)
		}
	}
}
