package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// plannerFollowUpsDB is a startsDB that keeps follow-ups too.
type plannerFollowUpsDB struct {
	*startsDB
	rows *followUpsFake
}

func (d *plannerFollowUpsDB) OpenFollowUps(ctx context.Context, repo string, limit int) ([]store.FollowUp, error) {
	return d.rows.OpenFollowUps(ctx, repo, limit)
}

func (d *plannerFollowUpsDB) FollowUpCounts(ctx context.Context, repo string) (store.FollowUpCount, error) {
	return d.rows.FollowUpCounts(ctx, repo)
}

func (d *plannerFollowUpsDB) HandleFollowUp(ctx context.Context, repo string, id int64, state string, now time.Time) (bool, error) {
	return d.rows.HandleFollowUp(ctx, repo, id, state, now)
}

// mcpTool is app's connector tool name.
func mcpTool(t *testing.T, app *Server, name string) func(ctx context.Context, args string) (any, error) {
	t.Helper()
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == name {
			return func(ctx context.Context, args string) (any, error) { return tl.Call(ctx, json.RawMessage(args)) }
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

// #2404: a planner start on Everything gets the open follow-ups in
// start_info's data block, marked as outside text, with their IDs; the
// run that took the start marks them filed or skipped with
// mark_follow_ups, only its own repository's, and nobody else can: not
// another role's start, not another account, not a start nobody took, not
// once the start is over, and not while the planner is off Everything.
func TestPlannerFollowUpsThroughTheConnector(t *testing.T) {
	t.Parallel()
	_, app, db, _ := startInfoApp(t)
	now := time.Now()
	rows := &followUpsFake{fakeLaunchers: db.fakeLaunchers}
	rows.add("acme/app", 3, 2)
	rows.add("acme/renamed", 4, 1) // ID 3: another repository's
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: "s-00000000e3", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-launcher.StartInfoWindow - time.Minute), Result: launcher.ResultSent, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: "s-00000000e4", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending, BoundTo: lease.AccountHolder(99)},
	)
	app.Launch.Store = &plannerFollowUpsDB{startsDB: db, rows: rows}
	var mu sync.Mutex
	level := config.PlannerAll
	app.Router.ConfigFor = func(string) (config.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		c := app.Router.Config
		c.Planner = level
		return c, nil
	}
	setLevel := func(l string) {
		mu.Lock()
		level = l
		mu.Unlock()
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	other := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "hubot", ID: 2})
	info, mark := mcpTool(t, app, "start_info"), mcpTool(t, app, "mark_follow_ups")

	// Marking before taking the start is refused: nobody took it.
	if _, err := mark(octo, `{"start_id":"s-00000000e1","ids":[1],"state":"filed"}`); !strings.Contains(userErr(err), "Only the run that took this start with start_info") {
		t.Fatalf("before start_info: %v", err)
	}
	out, err := info(octo, `{"start_id":"s-00000000e1"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	var got struct {
		Role     string
		RoleText string `json:"role_text"`
		Data     struct {
			Note      string
			FollowUps []followUpRow `json:"follow_ups"`
		}
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Role != "planner" || got.RoleText == "" || !strings.Contains(got.Data.Note, "outside text") || len(got.Data.FollowUps) != 2 ||
		got.Data.FollowUps[0].ID != 1 || got.Data.FollowUps[1].Text != "item 2 of #3" {
		t.Fatalf("start_info: %s", b)
	}

	// Refusals: each leaves every row open.
	for name, c := range map[string]struct {
		ctx       context.Context
		args, msg string
	}{
		"no start ID":        {octo, `{"start_id":"planner","ids":[1],"state":"filed"}`, "send its start ID"},
		"bad state":          {octo, `{"start_id":"s-00000000e1","ids":[1],"state":"open"}`, `"state" must be filed or skipped`},
		"no ids":             {octo, `{"start_id":"s-00000000e1","ids":[],"state":"filed"}`, "Send 1 to 50 follow-up ids"},
		"too many ids":       {octo, `{"start_id":"s-00000000e1","ids":[` + strings.Repeat("1,", followUpsMarkMax) + `1],"state":"filed"}`, "Send 1 to 50 follow-up ids"},
		"zero id":            {octo, `{"start_id":"s-00000000e1","ids":[0],"state":"filed"}`, "whole number from 1"},
		"a builder start":    {octo, `{"start_id":"s-00000000b1","ids":[1],"state":"filed"}`, "only planner runs mark follow-ups"},
		"a reviewer start":   {octo, `{"start_id":"s-00000000d3","ids":[1],"state":"filed"}`, "only planner runs mark follow-ups"},
		"no write access":    {other, `{"start_id":"s-00000000e1","ids":[1],"state":"filed"}`, "No start with that ID"},
		"taken by another":   {octo, `{"start_id":"s-00000000e4","ids":[1],"state":"filed"}`, "Only the run that took this start"},
		"a start not taken":  {octo, `{"start_id":"s-00000000e2","ids":[1],"state":"filed"}`, "Only the run that took this start"},
		"a start that ended": {octo, `{"start_id":"s-00000000e3","ids":[1],"state":"filed"}`, "This start has ended"},
		"unknown start":      {octo, `{"start_id":"s-00000000ff","ids":[1],"state":"filed"}`, "No start with that ID"},
	} {
		if _, err := mark(c.ctx, c.args); !strings.Contains(userErr(err), c.msg) {
			t.Errorf("%s: %v, want %q", name, err, c.msg)
		}
	}
	setLevel(config.PlannerQuestions)
	if _, err := mark(octo, `{"start_id":"s-00000000e1","ids":[1],"state":"filed"}`); userErr(err) != followUpsOff {
		t.Errorf("planner on questions: %v", err)
	}
	if out, err := info(octo, `{"start_id":"s-00000000e1"}`); err != nil {
		t.Fatal(err)
	} else if _, ok := out.(startInfoAnswer); !ok {
		t.Errorf("planner on questions got follow-ups: %T", out)
	}
	setLevel(config.PlannerAll)
	if c, _ := rows.FollowUpCounts(context.Background(), "acme/app"); c.Open != 2 {
		t.Fatalf("a refused call marked rows: %d open", c.Open)
	}

	// The run that took it marks its own repository's; another
	// repository's ID (3) and one already marked aren't.
	res, err := mark(octo, `{"start_id":"s-00000000e1","ids":[1,3,1],"state":"filed"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(followUpsMarked)
	if m.Repo != "acme/app" || !slices.Equal(m.Done, []int64{1}) || !slices.Equal(m.NotOpen, []int64{3}) || !strings.Contains(m.Text, "Marked 1 filed.") {
		t.Fatalf("marked: %+v", m)
	}
	if res, err = mark(octo, `{"start_id":"s-00000000e1","ids":[2,1],"state":"skipped"}`); err != nil {
		t.Fatal(err)
	}
	if m := res.(followUpsMarked); !slices.Equal(m.Done, []int64{2}) || !slices.Equal(m.NotOpen, []int64{1}) {
		t.Fatalf("second mark: %+v", m)
	}
	all, _ := rows.list()
	for _, r := range all {
		want := map[int64]string{1: store.FollowUpFiled, 2: store.FollowUpSkipped, 3: ""}[r.ID]
		if r.State != want {
			t.Errorf("row %d (%s): state %q, want %q", r.ID, r.Repo, r.State, want)
		}
	}
	// A store that fails refuses, with what to do next.
	rows.setReadFail(true)
	if _, err := mark(octo, `{"start_id":"s-00000000e1","ids":[1],"state":"filed"}`); !strings.Contains(userErr(err), "Try again in a minute") {
		t.Errorf("store down: %v", err)
	}
	// Without the follow-ups store, nothing can be marked.
	app.Launch.Store = db
	if _, err := mark(octo, `{"start_id":"s-00000000e1","ids":[1],"state":"filed"}`); !strings.Contains(userErr(err), "need Mergepace's database") {
		t.Errorf("no store: %v", err)
	}
}

// GET /api/v1/starts/{start_id} gives a planner start the same follow-ups
// as the connector, only on Everything and only for a planner start; no
// other role, no other planner level gets them (#2498). task_label is the
// repository's own “Task label”, only when planner_follow_up_tasks is on.
func TestPlannerFollowUpsThroughTheAPI(t *testing.T) {
	t.Parallel()
	site, app, db, _ := startInfoApp(t)
	now := time.Now()
	rows := &followUpsFake{fakeLaunchers: db.fakeLaunchers}
	rows.add("acme/app", 3, 2)
	planner := func(id string) launcher.Start {
		return launcher.Start{ID: id, Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending}
	}
	db.starts = append(db.starts, planner("s-00000000f1"), planner("s-00000000f2"), planner("s-00000000f4"))
	app.Launch.Store = &plannerFollowUpsDB{startsDB: db, rows: rows}
	var mu sync.Mutex
	level, tasks := config.PlannerAll, false
	app.Router.ConfigFor = func(string) (config.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		c := app.Router.Config
		c.Planner, c.PlannerFollowUpTasks = level, tasks
		c.Tasks.Label = "ready-to-build"
		return c, nil
	}
	_, w, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RolePlanner, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(w, now)
	keys := map[string]string{}
	for _, id := range []string{"s-00000000f1", "s-00000000f2", "s-00000000f4", "s-00000000b1", "s-00000000a1"} {
		tok, sc, err := app.Tokens.MakeStart(w, "acme/app", id, now)
		if err != nil {
			t.Fatal(err)
		}
		app.Issued.Add(sc, now)
		keys[id] = tok
	}
	type answer struct {
		Data *struct {
			Note      string
			FollowUps []followUpRow `json:"follow_ups"`
			TaskLabel string        `json:"task_label"`
		}
	}
	get := func(id, key string) (int, answer, string) {
		code, body := call(t, "GET", site.URL+"/api/v1/starts/"+id, key, "")
		var a answer
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatalf("%s: %d %s", id, code, body)
		}
		return code, a, body
	}
	// A planner start key, Everything, the task setting off: follow-ups, no label.
	code, got, body := get("s-00000000f1", keys["s-00000000f1"])
	if code != http.StatusOK || got.Data == nil || !strings.Contains(got.Data.Note, "outside text") || len(got.Data.FollowUps) != 2 || got.Data.FollowUps[1].Text != "item 2 of #3" {
		t.Fatalf("planner on Everything: %d %s", code, body)
	}
	if got.Data.TaskLabel != "" {
		t.Fatalf("task label given while planner_follow_up_tasks is off: %s", body)
	}
	// With planner_follow_up_tasks on: the repository's own “Task label”.
	mu.Lock()
	tasks = true
	mu.Unlock()
	if code, got, body = get("s-00000000f4", keys["s-00000000f4"]); code != http.StatusOK || got.Data == nil || got.Data.TaskLabel != "ready-to-build" {
		t.Fatalf("task label with planner_follow_up_tasks on: %d %s", code, body)
	}
	// A builder or reviewer start gets no follow-ups, on Everything with
	// some open (the planner's own key may not even see it).
	for _, id := range []string{"s-00000000b1", "s-00000000a1"} {
		if _, body := call(t, "GET", site.URL+"/api/v1/starts/"+id, keys[id], ""); strings.Contains(body, "follow_ups") || strings.Contains(body, "item 1 of #3") {
			t.Fatalf("start %s got follow-ups: %s", id, body)
		}
	}
	// Not on Everything: no data block at all (fail closed).
	mu.Lock()
	level = config.PlannerQuestions
	mu.Unlock()
	if code, got, body = get("s-00000000f2", keys["s-00000000f2"]); code != http.StatusOK || got.Data != nil {
		t.Fatalf("planner off Everything: %d %s", code, body)
	}
}
