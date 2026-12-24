package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// connectorTasks is connectorApp with Mergepace's own list over a fake
// store, and a call of one of its tools as octo, answering the tool's
// answer as JSON or its refusal's text.
func connectorTasks(t *testing.T, perm string) (*httptest.Server, *Server, *fakeOwnTasks, func(tool string, args map[string]any) (map[string]any, string)) {
	t.Helper()
	site, app := connectorApp(t, perm)
	f := newFakeOwnTasks()
	gh := route.GitHubIssues{}
	app.Router.TaskSources = []route.TaskSource{gh, &route.Builtin{Store: f, Invalidate: app.Router.Invalidate, Events: app.Events, Others: []route.TaskSource{gh, jiraSource{}}}}
	octo := asPerson("octo", 1)
	call := func(tool string, args map[string]any) (map[string]any, string) {
		t.Helper()
		b, _ := json.Marshal(args)
		out, err := mcpTool(t, app, tool)(octo, string(b))
		if err != nil {
			var ue *mcp.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("%s: %v, want a refusal in plain words", tool, err)
			}
			return nil, ue.Msg
		}
		j, _ := json.Marshal(out)
		var m map[string]any
		json.Unmarshal(j, &m)
		return m, ""
	}
	return site, app, f, call
}

// #251: add_task, edit_task and remove_task change Mergepace's list for
// a person with write access, with the API's fields and answers, and
// record each change under their GitHub login.
func TestConnectorTaskTools(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"write", "admin"} {
		t.Run(perm, func(t *testing.T) {
			t.Parallel()
			_, app, f, call := connectorTasks(t, perm)
			got, why := call("add_task", map[string]any{"repo": "acme/app", "agent": "planner-1", "ref": "LIN-482", "title": " Fix the login page ",
				"url": "https://linear.app/x/LIN-482", "paths": []string{"web/**", "web/**"}, "done_when": "Login works", "priority": 2})
			if why != "" || got["status"] != "added" || got["repo"] != "acme/app" || got["ref"] != "LIN-482" || got["title"] != "Fix the login page" ||
				fmt.Sprint(got["paths"]) != "[web/**]" || got["done_when"] != "Login works" || got["priority"] != 2.0 || got["source"] != "builtin" {
				t.Fatalf("add_task: %v %s", got, why)
			}
			// The list is off for the repository by default: the answer says so.
			if note, _ := got["note"].(string); !strings.Contains(note, "Turn it on in Rules") {
				t.Errorf("no note that the list is off: %v", got)
			}
			// No ref: Mergepace makes one; no agent: the login alone.
			got, why = call("add_task", map[string]any{"repo": "acme/app", "title": "Write the docs"})
			made, _ := got["ref"].(string)
			if why != "" || got["status"] != "added" || !strings.HasPrefix(made, "mp-") {
				t.Fatalf("add_task without a ref: %v %s", got, why)
			}
			// Sent again: updated.
			if got, why = call("add_task", map[string]any{"repo": "acme/app", "ref": "LIN-482", "title": "Fix the login page now"}); why != "" || got["status"] != "updated" || got["title"] != "Fix the login page now" {
				t.Fatalf("add_task again: %v %s", got, why)
			}
			// edit_task changes only the fields sent.
			got, why = call("edit_task", map[string]any{"repo": "acme/app", "ref": "LIN-482", "priority": 3, "done_when": "Login works again"})
			if why != "" || got["status"] != "updated" || got["priority"] != 3.0 || got["title"] != "Fix the login page now" || got["done_when"] != "Login works again" {
				t.Fatalf("edit_task: %v %s", got, why)
			}
			if got, why = call("remove_task", map[string]any{"repo": "acme/app", "ref": "LIN-482"}); why != "" || got["status"] != "removed" || got["ref"] != "LIN-482" || got["repo"] != "acme/app" {
				t.Fatalf("remove_task: %v %s", got, why)
			}
			if _, why = call("remove_task", map[string]any{"repo": "acme/app", "ref": "LIN-482"}); !strings.Contains(why, "no task with that ref") {
				t.Fatalf("remove_task again: %q", why)
			}
			if _, ok := f.tasks[ownKey("acme/app", made)]; len(f.tasks) != 1 || !ok {
				t.Fatalf("want only the made task left: %+v", f.tasks)
			}
			// Each change is recorded with the person's GitHub login.
			want := []struct{ kind, agent, task string }{
				{"task_added", "octo/planner-1", "LIN-482"}, {"task_added", "octo", made},
				{"task_changed", "octo", "LIN-482"}, {"task_changed", "octo", "LIN-482"}, {"task_removed", "octo", "LIN-482"},
			}
			ev := taskEvents(app)
			if len(ev) != len(want) {
				t.Fatalf("events: %+v", ev)
			}
			for i, w := range want {
				if ev[i].Kind != w.kind || ev[i].Agent != w.agent || ev[i].Task != w.task || ev[i].Repo != "acme/app" {
					t.Errorf("event %d: %+v, want %+v", i, ev[i], w)
				}
			}
		})
	}
}

// Someone who can only read the repository, or can't see it, changes
// nothing, with claim_task's refusal; so does a change while GitHub can't
// say who may write.
func TestConnectorTaskToolsNeedWriteAccess(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"read", "none"} {
		t.Run(perm, func(t *testing.T) {
			t.Parallel()
			_, app, f, call := connectorTasks(t, perm)
			f.tasks[ownKey("acme/app", "ENG-1")] = store.OwnTask{Repo: "acme/app", Ref: "ENG-1", Title: "kept", State: store.OwnTaskOpen}
			want := "can only read acme/app"
			if perm == "none" {
				want = "can't see acme/app"
			}
			for tool, args := range map[string]map[string]any{
				"add_task":    {"repo": "acme/app", "title": "t"},
				"edit_task":   {"repo": "acme/app", "ref": "ENG-1", "title": "changed"},
				"remove_task": {"repo": "acme/app", "ref": "ENG-1"},
			} {
				if got, why := call(tool, args); got != nil || !strings.Contains(why, want) || !strings.Contains(why, "needs write access") {
					t.Errorf("%s: %v %q, want refused with %q", tool, got, why, want)
				}
			}
			if len(f.tasks) != 1 || f.tasks[ownKey("acme/app", "ENG-1")].Title != "kept" || f.changes != 0 {
				t.Fatalf("a refused call changed the list: %+v", f.tasks)
			}
			if ev := taskEvents(app); len(ev) != 0 {
				t.Fatalf("a refused call was recorded: %+v", ev)
			}
		})
	}
}

// The list's rules and limits refuse through the connector as through the
// API, in the same words, and change nothing.
func TestConnectorTaskToolsRefusals(t *testing.T) {
	t.Parallel()

	_, app, f, call := connectorTasks(t, "write")
	for name, tc := range map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"github ref":      {"add_task", map[string]any{"repo": "acme/app", "ref": "#12", "title": "t"}, "GitHub issues"},
		"owned elsewhere": {"add_task", map[string]any{"repo": "acme/app", "ref": "JIRA-12", "title": "t"}, "jira task source"},
		"edit github ref": {"edit_task", map[string]any{"repo": "acme/app", "ref": "#12", "title": "t"}, "no open task"},
		"no title":        {"add_task", map[string]any{"repo": "acme/app", "ref": "ENG-4"}, "Add a title"},
		"long title":      {"add_task", map[string]any{"repo": "acme/app", "title": strings.Repeat("a", 201)}, "longer than 200"},
		"long ref":        {"add_task", map[string]any{"repo": "acme/app", "ref": strings.Repeat("a", 51), "title": "t"}, "longer than 50"},
		"bad url":         {"add_task", map[string]any{"repo": "acme/app", "title": "t", "url": "ftp://x"}, "http:// or https://"},
		"bad path":        {"add_task", map[string]any{"repo": "acme/app", "title": "t", "paths": []string{"../x"}}, "Path 1"},
		"priority":        {"add_task", map[string]any{"repo": "acme/app", "title": "t", "priority": 4}, "Priority must be 0 to 3"},
		"unknown field":   {"add_task", map[string]any{"repo": "acme/app", "title": "t", "doneWhen": "x"}, `doneWhen`},
		"big":             {"add_task", map[string]any{"repo": "acme/app", "title": "t", "done_when": strings.Repeat("a", 17<<10)}, "16 KB"},
		"bad agent":       {"add_task", map[string]any{"repo": "acme/app", "title": "t", "agent": "rival/b1"}, `"agent" is optional here`},
		"bad repo":        {"add_task", map[string]any{"repo": "acme", "title": "t"}, "owner/name"},
		"edit no ref":     {"edit_task", map[string]any{"repo": "acme/app", "title": "t"}, `Send "ref"`},
		"edit order":      {"edit_task", map[string]any{"repo": "acme/app", "ref": "ENG-9", "created_at": "2026-01-01T00:00:00Z"}, "keeps its place"},
		"edit unknown":    {"edit_task", map[string]any{"repo": "acme/app", "ref": "ENG-9", "title": "t"}, "no open task"},
		"remove fields":   {"remove_task", map[string]any{"repo": "acme/app", "ref": "ENG-9", "title": "t"}, `only "repo" and "ref"`},
		"remove no ref":   {"remove_task", map[string]any{"repo": "acme/app"}, `Send "ref"`},
	} {
		if got, why := call(tc.tool, tc.args); got != nil || !strings.Contains(why, tc.want) {
			t.Errorf("%s: %v %q, want refused with %q", name, got, why, tc.want)
		}
	}
	if len(f.tasks) != 0 || f.changes != 0 {
		t.Fatalf("a refused call changed the list: %+v", f.tasks)
	}

	// The list's limits: its most open tasks, then its most changes a minute.
	app.ownList().MaxOpen = func(string) int { return 1 }
	if _, why := call("add_task", map[string]any{"repo": "acme/app", "ref": "ENG-5", "title": "t"}); why != "" {
		t.Fatal(why)
	}
	if _, why := call("add_task", map[string]any{"repo": "acme/app", "ref": "ENG-6", "title": "t"}); !strings.Contains(why, "1 open tasks, its most") {
		t.Fatalf("full: %q", why)
	}
	f.changes = store.OwnTaskChangesPerMinute
	if _, why := call("add_task", map[string]any{"repo": "acme/app", "ref": "ENG-5", "title": "u"}); !strings.Contains(why, "in the last minute") {
		t.Fatalf("too many changes: %q", why)
	}

	// The database not answering: nothing about it but to try again.
	f.err = errors.New("database not available: secret detail")
	for tool, args := range map[string]map[string]any{
		"add_task":    {"repo": "acme/app", "title": "t"},
		"edit_task":   {"repo": "acme/app", "ref": "ENG-5", "title": "t"},
		"remove_task": {"repo": "acme/app", "ref": "ENG-5"},
	} {
		if _, why := call(tool, args); why != msgTasksDBDown {
			t.Errorf("%s, database not answering: %q", tool, why)
		}
	}
	// No database at all: the list isn't there.
	app.Router.TaskSources = nil
	if _, why := call("add_task", map[string]any{"repo": "acme/app", "title": "t"}); why != msgTasksNoDB {
		t.Fatalf("no database: %q", why)
	}
}

// With an access key, the task tools are the API's, recorded under the
// key's maker.
func TestConnectorTaskToolsWithAccessKey(t *testing.T) {
	t.Parallel()

	site, app, f, _ := connectorTasks(t, "write")
	now := time.Now()
	key, kc, err := app.Tokens.Make("acme/app", "octo", now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(kc, now)
	sc, isErr, text := keyTool(t, site.URL, key, "add_task", map[string]any{"ref": "ENG-8", "title": "From a key"})
	if isErr || sc["status"] != "added" || sc["ref"] != "ENG-8" {
		t.Fatalf("add_task: %v %s", sc, text)
	}
	if sc, isErr, text := keyTool(t, site.URL, key, "edit_task", map[string]any{"ref": "ENG-8", "priority": 1}); isErr || sc["status"] != "updated" || sc["priority"] != 1.0 {
		t.Fatalf("edit_task: %v %s", sc, text)
	}
	if sc, isErr, text := keyTool(t, site.URL, key, "remove_task", map[string]any{"ref": "ENG-8"}); isErr || sc["status"] != "removed" {
		t.Fatalf("remove_task: %v %s", sc, text)
	}
	if _, isErr, text := keyTool(t, site.URL, key, "remove_task", map[string]any{"ref": "ENG-8"}); !isErr || !strings.Contains(text, "no task with that ref") {
		t.Fatalf("remove_task again: %s", text)
	}
	if len(f.tasks) != 0 {
		t.Fatalf("tasks left: %+v", f.tasks)
	}
	for _, e := range taskEvents(app) {
		if e.Agent != "octo" {
			t.Errorf("%s recorded under %q, want the key's maker", e.Kind, e.Agent)
		}
	}
}

// A wrong kind of value names the field and the shape it needs, and a usage
// report from the future is refused with what to send instead.
func TestConnectorAnswersNameTheWrongField(t *testing.T) {
	t.Parallel()

	var a struct{ Checks []checkReport }
	err := decode(json.RawMessage(`{"checks":"bad"}`), &a)
	if err == nil || !strings.Contains(err.Error(), `"checks" must be a list of checks`) || !strings.Contains(err.Error(), "it is text") {
		t.Fatalf("checks as text: %v", err)
	}
	var b struct{ PR int }
	if err := decode(json.RawMessage(`{"pr":"x"}`), &b); err == nil || !strings.Contains(err.Error(), `"pr" must be a whole number`) {
		t.Fatalf("pr as text: %v", err)
	}
	if err := decode(json.RawMessage(`{"pr":1.5}`), &b); err == nil || !strings.Contains(err.Error(), `"pr" must be a whole number; it is 1.5.`) {
		t.Fatalf("pr as a fraction: %v", err)
	}
	if err := decode(json.RawMessage(`{`), &b); err == nil || !strings.HasPrefix(err.Error(), "Invalid arguments") {
		t.Fatalf("broken JSON: %v", err)
	}

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		rep  usage.Report
		want string
	}{
		{usage.Report{StartedAt: "2030-01-01T00:00:00Z"}, `"started_at" is in the future`},
		{usage.Report{EndedAt: "2030-01-01T00:00:00Z"}, `"ended_at" is in the future`},
		{usage.Report{StartedAt: "2026-11-22T11:00:00Z", EndedAt: "2026-11-22T12:01:00Z"}, ""},
	} {
		if got := usageFutureMsg(c.rep, now); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("usageFutureMsg(%+v) = %q, want %q", c.rep, got, c.want)
		}
	}
}

// claim_task through the connector: a task on the list needs no paths (its
// own are claimed); one on no list still needs them, and the refusal says
// why.
func TestConnectorClaimWithoutPaths(t *testing.T) {
	t.Parallel()

	_, _, _, call := connectorTasks(t, "write")
	if got, why := call("next_task", map[string]any{"repo": "acme/app", "agent": "builder-1"}); why != "" || got["status"] != "assigned" {
		t.Fatalf("next_task: %v %s", got, why)
	}
	got, why := call("claim_task", map[string]any{"repo": "acme/app", "agent": "builder-2", "task": "#6"})
	if why != "" || got["status"] != "conflict" || fmt.Sprint(got["task"].(map[string]any)["paths"]) != "[web/**]" {
		t.Fatalf("listed task without paths: %v %s, want its own web/** claimed", got, why)
	}
	if _, why = call("claim_task", map[string]any{"repo": "acme/app", "agent": "builder-2", "task": "hotfix"}); why != noPathsRule {
		t.Fatalf("unlisted task without paths: %q, want %q", why, noPathsRule)
	}
	if got, why = call("claim_task", map[string]any{"repo": "acme/app", "agent": "builder-2", "task": "hotfix", "paths": []string{"docs/a.md"}}); why != "" || got["status"] != "assigned" {
		t.Fatalf("with paths: %v %s", got, why)
	}
}
