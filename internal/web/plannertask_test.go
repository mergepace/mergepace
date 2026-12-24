package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/plannertask"
)

// taskIssues is a GitHub fake for the issues Mergepace opens for planner
// runs: it keeps each one opened with its labels, and has issue #12.
type taskIssues struct {
	mu     sync.Mutex
	opened []map[string]any
}

func (h *taskIssues) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	const issues = "/repos/acme/app/issues"
	switch {
	case r.Method == http.MethodPost && r.URL.Path == issues:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		h.opened = append(h.opened, in)
		labels := []map[string]string{}
		for _, l := range in["labels"].([]any) {
			labels = append(labels, map[string]string{"name": l.(string)})
		}
		b, _ := json.Marshal(map[string]any{"number": 40 + len(h.opened), "labels": labels})
		w.Write(b)
	case r.URL.Path == "/search/issues":
		io.WriteString(w, `{"items":[]}`)
	case r.URL.Path == issues:
		io.WriteString(w, `[]`)
	case r.URL.Path == issues+"/12":
		io.WriteString(w, `{"number":12}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func (h *taskIssues) all() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any(nil), h.opened...)
}

// plannerTaskSite is startInfoApp where an admin picked "Mergepace, in
// GitHub issues" (choice holds the pick), with planner tasks kept in memory, a GitHub fake for
// the issues and these starts in acme/app: a planner start octo took
// (s-000000009a), one nobody took (9b), one that ended (9c), and the
// builder start s-00000000b1.
func plannerTaskSite(t *testing.T) (string, *Server, *plannertask.MemStore, *taskIssues, *atomic.Value) {
	t.Helper()
	site, app, db, _ := startInfoApp(t)
	settleBackground(t, app)
	addTakenFreeEndedStarts(db, launcher.RolePlanner, "runway", "s-000000009a", "s-000000009b", "s-000000009c")
	choice := &atomic.Value{}
	choice.Store(config.PlannerTasksGitHub)
	prev := app.Router.ConfigFor
	app.Router.ConfigFor = func(repo string) (config.Config, error) {
		c := app.Router.Config
		if prev != nil {
			var err error
			if c, err = prev(repo); err != nil {
				return c, err
			}
		}
		c.Tasks.PlannerTasks = choice.Load().(string)
		return c, nil
	}
	mem := plannertask.NewMemStore("s-000000009a", "s-000000009b", "s-000000009c")
	app.Router.PlannerTasks = mem
	host := &taskIssues{}
	gh := githubtest.NewServer(t, http.HandlerFunc(host.serve))
	t.Cleanup(gh.Close)
	app.StatusIssues = github.IssueWriter{C: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Author: func(context.Context) string { return "mp[bot]" }}
	return site.URL, app, mem, host, choice
}

// plannerTaskBody is a planner's task as add_task sends it; extra adds
// fields.
func plannerTaskBody(start, extra string) string {
	b, _ := json.Marshal(map[string]any{"title": "Show the merge queue", "what": "People can't see what waits to merge.",
		"done_when": "- [ ] The queue shows on Today", "paths": []string{"internal/queue/queue.go", "internal/queue/show.go (new)"},
		"after": []string{"#12"}, "tier": "strong"})
	s := string(b)
	if start != "" {
		s = strings.TrimSuffix(s, "}") + `,"start_id":"` + start + `"}`
	}
	if extra != "" {
		s = strings.TrimSuffix(s, "}") + "," + extra + "}"
	}
	return s
}

// #627: through the API, a planner's start ID counts only with that
// start's own key while its run is open. Mergepace then writes the task as
// an issue with the task label and the size label, answers its ref, and a
// retry writes nothing twice. Wrong fields write nothing and say how to
// fix them; without the choice, nothing is written anywhere.
func TestPlannerTaskWithAStartKey(t *testing.T) {
	t.Parallel()
	site, app, mem, host, choice := plannerTaskSite(t)
	planner := startKeyFor(t, app, agenttoken.RolePlanner, "s-000000009a")
	other := startKeyFor(t, app, agenttoken.RolePlanner, "s-000000009b")
	ended := startKeyFor(t, app, agenttoken.RolePlanner, "s-000000009c")
	builder := startKeyFor(t, app, agenttoken.RoleBuilder, "s-00000000b1")
	access, kc, err := app.Tokens.Make("acme/app", "octo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(kc, time.Now())
	addr := site + "/api/v1/tasks"

	sendRefusals(t, addr, map[string]refusal{
		"another start's key":   {other, plannerTaskBody("s-000000009a", ""), http.StatusForbidden, msgPlannerTaskWho},
		"a run that ended":      {ended, plannerTaskBody("s-000000009c", ""), http.StatusForbidden, ""},
		"a builder's start key": {builder, plannerTaskBody("s-00000000b1", ""), http.StatusForbidden, msgPlannerTaskWho},
		"an access key":         {access, plannerTaskBody("s-000000009a", ""), http.StatusForbidden, msgPlannerTaskWho},
		"no done when":          {planner, strings.Replace(plannerTaskBody("s-000000009a", ""), `"- [ ] The queue shows on Today"`, `""`, 1), http.StatusBadRequest, "Done when: it has no results"},
		"an unknown after ref":  {planner, strings.Replace(plannerTaskBody("s-000000009a", ""), `"#12"`, `"#99"`, 1), http.StatusBadRequest, "After names #99"},
		"a ref of the list":     {planner, plannerTaskBody("s-000000009a", `"ref":"LIN-4"`), http.StatusBadRequest, msgPlannerTaskOnlyFields},
	})
	if n := len(host.all()); n != 0 || mem.Saves() > 0 && len(mem.Rows()) != 0 {
		t.Fatalf("refused tasks opened %d issues, saved %v", n, mem.Rows())
	}

	code, out := sendJSON(t, http.MethodPost, addr, planner, plannerTaskBody("s-000000009a", ""))
	if code != http.StatusCreated || out["ref"] != "#41" || out["source"] != config.SourceGitHub || out["status"] != "added" {
		t.Fatalf("the planner's task: %d %v", code, out)
	}
	opened := host.all()
	if len(opened) != 1 || fmt.Sprint(opened[0]["labels"]) != "[agent-ready agent-strong]" || opened[0]["title"] != "Show the merge queue" ||
		!strings.Contains(opened[0]["body"].(string), "Paths: internal/queue/queue.go, internal/queue/show.go (new)") {
		t.Fatalf("opened %v", opened)
	}
	if rows := mem.Rows(); len(rows) != 1 || rows[0].Ref != "#41" || rows[0].Start != "s-000000009a" {
		t.Fatalf("saved %+v", rows)
	}
	// The same task again: the same answer, nothing opened twice; on /mcp
	// with the start key too.
	if code, out := sendJSON(t, http.MethodPost, addr, planner, plannerTaskBody("s-000000009a", "")); code != http.StatusCreated || out["ref"] != "#41" {
		t.Fatalf("a retry: %d %v", code, out)
	}
	var args map[string]any
	_ = json.Unmarshal([]byte(plannerTaskBody("s-000000009a", "")), &args)
	if sc, isErr, text := keyTool(t, site, planner, "add_task", args); isErr || sc["ref"] != "#41" {
		t.Fatalf("a retry on /mcp: %v %s", sc, text)
	}
	if n := len(host.all()); n != 1 {
		t.Fatalf("opened %d issues, want 1", n)
	}

	// Where the planner writes its own tasks, nothing is written anywhere.
	choice.Store(config.PlannerTasksPlanner)
	body := strings.Replace(plannerTaskBody("s-000000009a", ""), "Show the merge queue", "Another task", 1)
	if code, out := sendJSON(t, http.MethodPost, addr, planner, body); code != http.StatusConflict || out["error"] != msgPlannerTaskOff {
		t.Fatalf("the choice off: %d %v", code, out)
	}
	if n := len(host.all()); n != 1 || len(mem.Rows()) != 1 {
		t.Fatalf("the choice off wrote: %d issues, %d rows", n, len(mem.Rows()))
	}
}

// #627: through the connector, only the account that took a planner start
// with start_info sends its tasks with its start ID, while it is open.
func TestPlannerTaskThroughTheConnector(t *testing.T) {
	t.Parallel()
	_, app, _, host, _ := plannerTaskSite(t)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	add := mcpTool(t, app, "add_task")
	for name, c := range map[string]struct{ args, want string }{
		"a start not taken":  {plannerTaskBody("s-000000009b", ""), "Only the run that took this start with start_info can have Mergepace write its tasks"},
		"a start that ended": {plannerTaskBody("s-000000009c", ""), "This start has ended"},
		"a builder start":    {plannerTaskBody("s-00000000b1", ""), "This run was started as a builder"},
		"not a start ID":     {plannerTaskBody("nope", ""), msgPlannerTaskWho},
	} {
		if _, err := add(octo, c.args); !strings.Contains(userErr(err), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if n := len(host.all()); n != 0 {
		t.Fatalf("refused tasks opened %d issues", n)
	}
	out, err := add(octo, plannerTaskBody("s-000000009a", `"lines":["Home: Today › Queue"]`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := out.(ownTaskOut)
	if got.Repo != "acme/app" || got.Ref != "#41" || got.Note != "" {
		t.Fatalf("answer %+v", got)
	}
	if opened := host.all(); len(opened) != 1 || !strings.HasSuffix(opened[0]["body"].(string), "Home: Today › Queue\n") {
		t.Fatalf("opened %v", opened)
	}
}

// #627: the planner is told to send its tasks with add_task only where the
// choice is on, and this server can write there.
func TestPlannerTextSaysWhoWritesTasks(t *testing.T) {
	t.Parallel()
	_, app, _, _, choice := plannerTaskSite(t)
	ctx := context.Background()
	if text := app.plannerText(ctx, "acme/app"); !strings.Contains(text, "Send each new task with add_task") {
		t.Errorf("the choice on, the planner isn't told to use add_task:\n%s", text)
	}
	settleBackground(t, app)
	app.StatusIssues = nil
	if text := app.plannerText(ctx, "acme/app"); strings.Contains(text, "add_task") {
		t.Errorf("a server that can't write tells the planner to use add_task:\n%s", text)
	}
	choice.Store(config.PlannerTasksPlanner)
	if text := app.plannerText(ctx, "acme/app"); strings.Contains(text, "add_task") {
		t.Errorf("the choice off, the planner is told to use add_task:\n%s", text)
	}
}

// #627: lines and tier belong to a planner run's task: on Mergepace's own
// list they are refused, and nothing is kept; start_id, lines and tier are
// never taken on an edit or a remove.
func TestAPITaskPlannerFieldsNeedAStart(t *testing.T) {
	t.Parallel()
	_, f, u, tok := ownTasksAPI(t)
	for name, c := range map[string]struct{ method, body, want string }{
		"tier on an add":   {http.MethodPost, `{"repo":"acme/app","title":"Export","tier":"strong"}`, `"start_id", "lines" and "tier" are for a planner run's task`},
		"lines on an add":  {http.MethodPost, `{"repo":"acme/app","title":"Export","lines":["Home: Today"]}`, `"start_id", "lines" and "tier" are for a planner run's task`},
		"start_id on edit": {http.MethodPatch, `{"repo":"acme/app","ref":"ENG-1","start_id":"s-000000009a"}`, `only for adding a planner run's task`},
		"tier on a remove": {http.MethodDelete, `{"repo":"acme/app","ref":"ENG-1","tier":"light"}`, `Removing a task takes only "repo" and "ref"`},
	} {
		code, body := call(t, c.method, u, tok, c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, strings.ReplaceAll(c.want, `"`, `\"`)) {
			t.Errorf("%s: %d %s, want 400 %q", name, code, body, c.want)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tasks) != 0 {
		t.Fatalf("kept %v", f.tasks)
	}
}

// addTakenFreeEndedStarts adds three starts of role in acme/app: took,
// which octo took with start_info; free, which nobody took; and ended,
// whose start_info window has passed.
func addTakenFreeEndedStarts(db *startsDB, role launcher.Role, rule, took, free, ended string) {
	now := time.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: took, Repo: "acme/app", Role: role, Rule: rule, At: now.Add(-time.Minute), Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: free, Repo: "acme/app", Role: role, Rule: rule, At: now.Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: ended, Repo: "acme/app", Role: role, Rule: rule, At: now.Add(-launcher.StartInfoWindow - time.Minute), Result: launcher.ResultSent, BoundTo: lease.AccountHolder(1)},
	)
}

// refusal is a call sendRefusals makes: a key and a body, and the code and
// the error text it must answer.
type refusal struct {
	key, body string
	code      int
	want      string
}

// sendRefusals posts each case to addr and fails each answer that isn't its
// code with its error text.
func sendRefusals(t *testing.T, addr string, cases map[string]refusal) {
	t.Helper()
	for name, c := range cases {
		code, out := sendJSON(t, http.MethodPost, addr, c.key, c.body)
		if code != c.code || !strings.Contains(asString(out["error"]), c.want) {
			t.Errorf("%s: %d %v, want %d %q", name, code, out, c.code, c.want)
		}
	}
}
