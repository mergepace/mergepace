package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/team"
)

// #154: the server's minimum can turn merge.agent_checks on for every
// repository: a repository whose own rules don't ask for them still needs
// them.
func TestAgentChecksFromTheServersMinimum(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	app.AgentChecks = &agentChecksMem{}
	floor := config.DefaultFloor()
	floor.AgentChecks = true
	app.Config.Lock = config.Lock{Merge: config.MergeLock{Mode: config.LockStricter, Floor: floor}}
	useRules(t, app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}})
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] == true || !strings.Contains(str(out["needs"]), "report the checks it ran") {
		t.Fatalf("minimum asks for agent checks: %v", out)
	}
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"tests","result":"passed"}]`); code != http.StatusOK {
		t.Fatalf("report: %d %v", code, out)
	}
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != true {
		t.Fatalf("checks passed: %v", out)
	}
}

// #154: report_checks through the connector needs write access to the
// repository, and answers in plain words when nothing can be saved.
func TestReportChecksThroughTheConnector(t *testing.T) {
	t.Parallel()
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	args := `{"repo":"acme/app","agent":"builder-a","pr":42,"head":"abc123","checks":[{"name":"tests","result":"passed"}]}`

	_, reader := connectorApp(t, "read")
	reader.AgentChecks = &agentChecksMem{}
	if _, err := mcpTool(t, reader, "report_checks")(octo, args); err == nil {
		t.Fatal("read access reported checks")
	}
	_, writer := connectorApp(t, "write")
	if _, err := mcpTool(t, writer, "report_checks")(octo, args); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Fatalf("no database: %v", err)
	}
	writer.AgentChecks = &agentChecksMem{}
	if _, err := mcpTool(t, writer, "report_checks")(octo, `{"repo":"acme/app","agent":"builder-a","pr":42,"head":"abc123","checks":[{"name":"tests","result":"green"}]}`); err == nil || !strings.Contains(err.Error(), "skipped (you couldn't run it here)") {
		t.Fatalf("bad result: %v", err)
	}
}

// #154: only builder and reviewer runs report checks, through the
// connector as through the API: a planner or improver start (by the start
// ID in the agent name) is refused and saves nothing, a start whose role
// can't be read is refused (fail closed), and a connector that runs a
// launcher with several roles must send its start's ID.
func TestReportChecksHeldToTheRunsRole(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	made := time.Now().Add(-time.Minute)
	db := roleStarts(made)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RolePlanner, Rule: "question", At: made, Result: launcher.ResultSent},
		launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleImprover, Rule: "improver", At: made, Result: launcher.ResultSent})
	app.Launch.Store = db
	mem := &agentChecksMem{}
	app.AgentChecks = mem
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	report := func(agent string) error {
		_, err := mcpTool(t, app, "report_checks")(octo, `{"repo":"acme/app","agent":"`+agent+`","pr":42,"head":"abc123","checks":[{"name":"tests","result":"passed"}]}`)
		return err
	}
	refused := func(agent, want string) {
		t.Helper()
		err := report(agent)
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, want) {
			t.Errorf("%s: %v, want %q", agent, err, want)
		}
		if got, _ := mem.AgentChecks(context.Background(), "acme/app", 42, "abc123"); len(got) != 0 {
			t.Fatalf("%s: a refused report saved checks: %v", agent, got)
		}
	}
	refused("plan-s-00000000c1", "started as a planner (start s-00000000c1), so it can't report checks")
	refused("imp-s-00000000d1", "started as an improver (start s-00000000d1), so it can't report checks")
	ctx := context.Background()
	for _, agent := range []string{"b-s-00000000b1", "rev-s-00000000a1", "builder-a"} {
		if msg, err := app.reportRoleRefusal(ctx, "acme/app", agent, "", "octo"); msg != "" || err != nil {
			t.Errorf("%s: %q %v, want allowed", agent, msg, err)
		}
	}
	// The API's start key counts as the start, whatever the agent name.
	if msg, err := app.reportRoleRefusal(ctx, "acme/app", "plan", "s-00000000c1", ""); err != nil || !strings.Contains(msg, "started as a planner") {
		t.Errorf("planner start key: %q %v, want refused", msg, err)
	}

	// A launcher with several roles running as octo: a start ID is needed.
	db.mu.Lock()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner}, RunsAs: "octo"}
	db.mu.Unlock()
	app.per.roleMemo.clear()
	refused("builder-a", "several roles")
	if msg, err := app.reportRoleRefusal(ctx, "acme/app", "b-s-00000000b1", "", "octo"); msg != "" || err != nil {
		t.Errorf("builder start of the launcher: %q %v, want allowed", msg, err)
	}

	// The start can't be read: refused.
	db.setDown()
	app.per.roleMemo.clear()
	refused("b-s-00000000b1", "couldn't read which role")
}

// Picking an answer on Rules and Team setup rebuild the rules: both keep
// merge.agent_checks, so neither turns it off silently (#154).
func TestAgentChecksKeptByAnswersAndTeam(t *testing.T) {
	t.Parallel()
	cur := mergerule.Default()
	cur.AgentChecks = true
	for _, name := range []string{"only_docs", "small_changes", "people_approve"} {
		if p, _ := answerPolicy(name, cur, nil, false); !p.AgentChecks {
			t.Errorf("answer %s dropped agent checks", name)
		}
	}
	cfg := config.Default()
	cfg.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 2}, AgentChecks: true}
	for _, a := range team.Answers {
		plan, err := team.Apply(cfg, nil, a)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.Config.Merge.AgentChecks {
			t.Errorf("team %s dropped agent checks", a)
		}
	}
}

// #154: only builder and reviewer starts report checks. An improver's or
// planner's start key is refused and saves nothing, so it can't meet
// merge.agent_checks; a builder's and a reviewer's are taken.
func TestReportChecksStartKeyRoles(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	mem := &agentChecksMem{}
	app.AgentChecks = mem
	report := func(role string) *httptest.ResponseRecorder {
		body := `{"repo":"acme/app","agent":"builder-a-s-00000000c4","pr":42,"head":"abc123","checks":[{"name":"tests","result":"passed"}]}`
		r := httptest.NewRequest(http.MethodPost, "/api/v1/checks", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000c4", Repo: "acme/app", Role: role}))
		w := httptest.NewRecorder()
		app.apiChecks(w, r)
		return w
	}
	for role, want := range map[string]string{
		agenttoken.RoleImprover: "This is an improver's start key",
		agenttoken.RolePlanner:  "This is a planner's start key",
		"":                      "isn't a builder's or a reviewer's",
	} {
		if w := report(role); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
			t.Errorf("role %q: %d %s, want 403 %q", role, w.Code, w.Body, want)
		}
	}
	if got, _ := mem.AgentChecks(context.Background(), "acme/app", 42, "abc123"); len(got) != 0 {
		t.Fatalf("a refused start key saved checks: %v", got)
	}
	for _, role := range []string{agenttoken.RoleBuilder, agenttoken.RoleReviewer} {
		if w := report(role); w.Code != http.StatusOK {
			t.Errorf("role %s: %d %s, want 200", role, w.Code, w.Body)
		}
	}
}

// #154: agent names shown in the merge check's words are plain; a name
// that could become markup (a link, emphasis) shows as "an agent". Check
// and agent names the reports accept, URL-like ones included, are code
// spans, so the code host never makes them links.
func TestAgentChecksTextPlainAgents(t *testing.T) {
	t.Parallel()
	list := []store.AgentCheck{
		{Name: "tests", Passed: true, Agent: "octo/builder-a"},
		{Name: "vet", Passed: true, Agent: "[merge now](http://x)"},
		{Name: "gofmt", Passed: true, Agent: "**bold**"},
	}
	got := agentChecksText("abc1234567890", list)
	want := "Agent checks on abc123456789: `tests`, `vet`, `gofmt` passed, reported by `octo/builder-a`, an agent."
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}

	// Names a report accepts that GitHub would autolink or format.
	names := []string{"https://evil.example/login", "www.evil.example", "a _x_ b"}
	var reports []checkReport
	for _, n := range names {
		reports = append(reports, checkReport{Name: n, Result: checkPassed})
	}
	parsed, err := parseChecks(reports, "octo/www.evil.example", time.Now())
	if err != nil {
		t.Fatalf("parseChecks: %v", err)
	}
	got = agentChecksText("abc1234567890", parsed)
	want = "Agent checks on abc123456789: `https://evil.example/login`, `www.evil.example`, `a _x_ b` passed, reported by `octo/www.evil.example`."
	if got != want {
		t.Fatalf("URL-like names: got %q\nwant %q", got, want)
	}
	outside := regexp.MustCompile("`[^`]*`").ReplaceAllString(got, "")
	for _, n := range append(names, "evil") {
		if strings.Contains(outside, n) {
			t.Errorf("%q appears outside a code span in %q", n, got)
		}
	}
}

// #154: reports on a pull request's other commits are kept, as the
// database keeps them, and never read for the head.
func TestAgentChecksMemKeepsOtherHeads(t *testing.T) {
	t.Parallel()
	mem := &agentChecksMem{}
	ctx := context.Background()
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	if err := mem.ReportAgentChecks(ctx, "acme/app", 42, "new", "b", []store.AgentCheck{{Name: "tests", Passed: true}}, at); err != nil {
		t.Fatal(err)
	}
	if err := mem.ReportAgentChecks(ctx, "acme/app", 42, "old", "a", []store.AgentCheck{{Name: "tests", Passed: false}}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.AgentChecks(ctx, "acme/app", 42, "new"); len(got) != 1 || !got[0].Passed {
		t.Fatalf("new head's checks: %v", got)
	}
}

// #6096: a check reported as skipped ("not run here") is shown as that in
// can_merge, never as failed, and with merge.agent_checks it counts only
// while CI passes on the head commit: red CI holds it with a reason no push
// is asked to fix, and a failed check still blocks with CI green.
func TestAgentChecksSkippedNeedCI(t *testing.T) {
	t.Parallel()
	srv, app, h := mergeSite(t)
	app.AgentChecks = &agentChecksMem{}
	useRules(t, app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}, AgentChecks: true})
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"vet","result":"passed"},{"name":"tests","result":"skipped","summary":"no Docker here"}]`); code != http.StatusOK ||
		!strings.Contains(str(out["message"]), "`vet` passed; `tests` not run here") {
		t.Fatalf("report: %d %v", code, out)
	}
	app.forgetMerge("acme/app")
	_, out := canMerge(t, srv.URL, 42)
	if out["allowed"] != true || !strings.Contains(str(out["why"]), "`tests` not run here") || strings.Contains(str(out["why"]), "failed") {
		t.Fatalf("skipped with CI green: %v", out)
	}
	checks, _ := out["agent_checks"].([]any)
	if len(checks) != 2 {
		t.Fatalf("agent_checks: %v", out["agent_checks"])
	}
	for _, c := range checks {
		if m, _ := c.(map[string]any); m["name"] == "tests" && m["result"] != "skipped" {
			t.Fatalf("tests shown as %v, want skipped", m["result"])
		}
	}

	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	// The server's minimum already stops red CI on its own line; the
	// reason a skipped check alone holds is in mergerule's tests.
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false ||
		!strings.Contains(str(out["why"]), "`tests` not run here") || strings.Contains(str(out["why"])+str(out["needs"]), "Agent checks failed") {
		t.Fatalf("skipped with CI red: %v", out)
	}

	h.mu.Lock()
	h.ci = "success"
	h.mu.Unlock()
	if code, out := reportChecksAPI(t, srv.URL, "abc123", `[{"name":"vet","result":"failed"}]`); code != http.StatusOK {
		t.Fatalf("report again: %d %v", code, out)
	}
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false || !strings.Contains(str(out["needs"]), "Agent checks failed on this commit: `vet`") {
		t.Fatalf("failed with CI green: %v", out)
	}
}
