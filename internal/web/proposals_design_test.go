package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/designdraft"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/route"
)

// designText is a design that passes the checks against designFiles.
const designText = "# Export\\n\\n## Problem\\n\\nNo export.\\n\\n## What a person sees\\n\\nA button.\\n\\n## What changes\\n\\n`internal/web/report.go` calls `internal/export/csv.go` (new).\\n\\n## Not in this design\\n\\nOther formats.\\n\\n## Build order\\n\\n1. The writer.\\n"

// designBodyJSON is a design proposal for issue 12 with text and head.
func designBodyJSON(text, head string) string {
	h := ""
	if head != "" {
		h = `,"branch_head":"` + head + `"`
	}
	return `{"title":"Export to CSV","why":"People asked.","change":{"kind":"design","issue":12,"path":"docs/design/export/README.md","text":"` + text + `"` +
		`,"questions":[{"text":"Which separator?","choices":[{"text":"Comma","recommended":true},{"text":"Semicolon"}]}]` + h + `}}`
}

// designApp is proposalsApp with a code host in memory, the planner on, and
// these planner starts octo took: s-00000000d9, made to write a design for
// issue 12, and s-00000000e1, an ordinary planner start. It answers the
// address to send proposals to and the two start keys.
func designApp(t *testing.T) (addr string, app *Server, f *fakeChanges, design, ordinary string) {
	t.Helper()
	site, app, _ := proposalsApp(t)
	db := app.Launch.Store.(*startsDB)
	at := time.Now().Add(-time.Minute)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000d9", Repo: "acme/app", Role: launcher.RolePlanner, Rule: designdraft.StartRule, Task: "#12", At: at, Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: at, Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)},
	)
	cfg := config.Default()
	cfg.Planner = config.PlannerQuestions
	app.Router = &route.Router{Config: cfg, Now: time.Now}
	f = newFakeChanges(map[string]string{"internal/web/report.go": "package web"})
	app.ChangeHost = f
	app.Setup = &fakeSetup{ok: true}
	return site + "/api/v1/repos/acme/app/proposals", app, f,
		startKeyFor(t, app, agenttoken.RolePlanner, "s-00000000d9"), startKeyFor(t, app, agenttoken.RolePlanner, "s-00000000e1")
}

// #1974: a planner start made to write a design for the issue sends it;
// Mergepace opens the pull request from mergepace/design-12 with the file
// and the questions, and writes nothing to the default branch. Sent again
// with the commit the planner read, it updates that pull request.
func TestDesignProposalOpensAPullRequest(t *testing.T) {
	t.Parallel()
	addr, _, f, key, _ := designApp(t)
	code, out := sendJSON(t, http.MethodPost, addr, key, designBodyJSON(designText, ""))
	if code != http.StatusCreated || out["status"] != "opened" || out["pull_request"] != float64(41) {
		t.Fatalf("first: %d %v", code, out)
	}
	const branch = "mergepace/design-12"
	if got := f.file(branch, "docs/design/export/README.md"); !strings.HasPrefix(got, "# Export\n") {
		t.Fatalf("the file on the branch: %q", got)
	}
	if f.file("main", "docs/design/export/README.md") != "" {
		t.Fatal("wrote to the default branch")
	}
	want := []string{"create " + branch, "put " + branch + " docs/design/export/README.md", "pull " + branch + " into main"}
	if w := f.written(); strings.Join(w, "|") != strings.Join(want, "|") {
		t.Fatalf("writes %q, want %q", w, want)
	}

	// A second version that doesn't say which commit it read: the branch may
	// have a person's edits, so nothing is written and the planner reads again.
	before := len(f.written())
	code, out = sendJSON(t, http.MethodPost, addr, key, designBodyJSON(strings.Replace(designText, "No export.", "No export at all.", 1), ""))
	if code != http.StatusConflict || out["error"] != msgDesignMoved || len(f.written()) != before {
		t.Fatalf("moved: %d %v, writes %q", code, out, f.written())
	}
	// The branch moved after the planner read it.
	code, out = sendJSON(t, http.MethodPost, addr, key, designBodyJSON(designText, "c0ffee"))
	if code != http.StatusConflict || len(f.written()) != before {
		t.Fatalf("stale head: %d %v", code, out)
	}
	// With its commit, the next version updates the same pull request.
	code, out = sendJSON(t, http.MethodPost, addr, key, designBodyJSON(strings.Replace(designText, "No export.", "No export at all.", 1), f.heads[branch]))
	if code != http.StatusCreated || out["status"] != "updated" || out["pull_request"] != float64(41) ||
		!strings.Contains(f.file(branch, "docs/design/export/README.md"), "No export at all.") {
		t.Fatalf("update: %d %v", code, out)
	}
}

// Every other start is refused, nothing is written: another issue's design
// start, an ordinary planner start, an improver, and a run that isn't a
// start key at all.
func TestDesignProposalOnlyFromADesignStart(t *testing.T) {
	t.Parallel()
	addr, app, f, design, ordinary := designApp(t)
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	other := strings.Replace(designBodyJSON(designText, ""), `"issue":12`, `"issue":13`, 1)
	sendRefusals(t, addr, map[string]refusal{
		"an ordinary planner": {ordinary, designBodyJSON(designText, ""), http.StatusForbidden, msgDesignNotStarted},
		"another issue":       {design, other, http.StatusForbidden, msgDesignNotStarted},
		"an improver":         {improver, designBodyJSON(designText, ""), http.StatusForbidden, msgDesignWho},
		"no key":              {"", designBodyJSON(designText, ""), http.StatusUnauthorized, "token"},
	})
	if w := f.written(); len(w) != 0 {
		t.Fatalf("refused designs wrote %q", w)
	}
	// The connector: the same refusal for a start that wasn't made for it.
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	propose := mcpTool(t, app, "propose_change")
	args := `{"start_id":"s-00000000e1",` + strings.TrimPrefix(designBodyJSON(designText, ""), "{")
	if _, err := propose(octo, args); !strings.Contains(userErr(err), msgDesignNotStarted) {
		t.Errorf("connector, ordinary planner: %v", err)
	}
	args = strings.Replace(args, "s-00000000e1", "s-00000000d9", 1)
	if out, err := propose(octo, args); err != nil || !strings.Contains(fmt.Sprint(out), "opened") {
		t.Errorf("connector, design start: %v %v", out, err)
	}
}

// The planner off, its setting unread, no code host or an unreadable file
// list: nothing is written (fail closed). A draft that fails a check goes
// back with the reason.
func TestDesignProposalFailsClosed(t *testing.T) {
	t.Parallel()
	send := func(mut func(app *Server, f *fakeChanges), body string) (int, string, []string) {
		addr, app, f, key, _ := designApp(t)
		mut(app, f)
		code, out := sendJSON(t, http.MethodPost, addr, key, body)
		msg, _ := out["error"].(string)
		return code, msg, f.written()
	}
	none := func(*Server, *fakeChanges) {}
	for name, tc := range map[string]struct {
		mut  func(app *Server, f *fakeChanges)
		body string
		code int
		want string
	}{
		"planner off":              {func(a *Server, _ *fakeChanges) { a.Router.Config.Planner = config.PlannerOff }, designBodyJSON(designText, ""), http.StatusConflict, msgDesignPlannerOff},
		"no app":                   {func(a *Server, _ *fakeChanges) { a.ChangeHost, a.Setup = nil, nil }, designBodyJSON(designText, ""), http.StatusServiceUnavailable, changeNoApp},
		"tree unread":              {func(_ *Server, f *fakeChanges) { f.treeShort = true }, designBodyJSON(designText, ""), http.StatusServiceUnavailable, "couldn't read the files"},
		"host refuses":             {func(_ *Server, f *fakeChanges) { f.refuse = http.StatusForbidden }, designBodyJSON(designText, ""), http.StatusServiceUnavailable, changeNoWrite},
		"outside the design paths": {none, strings.Replace(designBodyJSON(designText, ""), "docs/design/export", "docs/guide/export", 1), http.StatusUnprocessableEntity, "outside this repository's design paths"},
		"agent rules":              {func(a *Server, _ *fakeChanges) { a.Router.Config.Design.Paths = []string{"**"} }, strings.Replace(designBodyJSON(designText, ""), "docs/design/export/README.md", "AGENTS.md", 1), http.StatusUnprocessableEntity, "never goes in agent rules"},
		"a file that isn't there":  {none, strings.Replace(designBodyJSON(designText, ""), "internal/export/csv.go` (new)", "internal/export/csv.go`", 1), http.StatusUnprocessableEntity, "internal/export/csv.go"},
		"no build order":           {none, strings.Replace(designBodyJSON(designText, ""), "## Build order", "## Plan", 1), http.StatusUnprocessableEntity, "the build order"},
	} {
		code, msg, writes := send(tc.mut, tc.body)
		if code != tc.code || !strings.Contains(msg, tc.want) {
			t.Errorf("%s: %d %q, want %d %q", name, code, msg, tc.code, tc.want)
		}
		if name != "host refuses" && len(writes) != 0 {
			t.Errorf("%s: wrote %q", name, writes)
		}
	}
}

// Under the loosest rules a 10-line pull request from the design's branch
// still needs a person: it is a mergepace/ branch, so neither an agent nor
// Mergepace merges it, and a person's approval lets it through.
func TestDesignPullRequestNeedsAPerson(t *testing.T) {
	t.Parallel()
	branch := mergerule.SetupBranchPrefix + designdraft.ChangeName(12)
	if !mergerule.SetupBranch(branch) {
		t.Fatalf("%s isn't a branch a person merges", branch)
	}
	f := mergerule.Facts{Files: []string{"docs/design/export/README.md"}, Lines: 10, Added: 10, CI: mergerule.Passing, ByAgent: true, Setup: mergerule.SetupBranch(branch)}
	loosest := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	if d := loosest.Decide(f); d.Allowed || d.Outcome.Kind != mergerule.People {
		t.Fatalf("the loosest rules: %+v", d)
	}
	f.Approvals = 1
	if d := loosest.Decide(f); !d.Allowed {
		t.Fatalf("a person approved: %+v", d)
	}
	// What makes Mergepace ask for it is the branch the change really uses.
	if got := designChange(designInputFor("docs/design/x/README.md")); mergerule.SetupBranchPrefix+got.Name != branch {
		t.Fatalf("the change opens %s, not %s", mergerule.SetupBranchPrefix+got.Name, branch)
	}
}

func designInputFor(path string) proposals.Input {
	return proposals.Input{Repo: "acme/app", Title: "t", Change: proposals.Change{Kind: proposals.KindDesign, Issue: 12, Path: path, Text: "x"}}
}

// Without a router the planner's setting can't be read: nothing is written.
func TestDesignProposalWithNoSettingsWritesNothing(t *testing.T) {
	t.Parallel()
	_, app, f, _, _ := designApp(t)
	app.Router = nil
	var req proposalReq
	if err := json.Unmarshal([]byte(designBodyJSON(designText, "")), &req); err != nil {
		t.Fatal(err)
	}
	code, _, msg := proposeDesign(app, context.Background(), "acme/app", launcher.RolePlanner, "s-00000000d9", req)
	if code != http.StatusConflict || msg != msgDesignPlannerOff || len(f.written()) != 0 {
		t.Fatalf("%d %q, writes %q", code, msg, f.written())
	}
}
