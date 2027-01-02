package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/route"
)

// start_info gives a builder or planner only the steps for the reason it
// was started, leaves "How to take new work" out when the start takes none,
// and gives the whole text for a rule it has no steps for (#1968).
func TestStartInfoRoleTextFollowsTheRule(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	now := app.Now()
	start := func(id string, role launcher.Role, rule string) launcher.Start {
		return launcher.Start{ID: id, Repo: "acme/app", Role: role, Rule: rule, Task: "#7", At: now.Add(-time.Minute), Result: launcher.ResultPending}
	}
	db.starts = append(db.starts,
		start("s-00001968a1", launcher.RoleBuilder, "conflict"),
		start("s-00001968a2", launcher.RoleBuilder, "test"),
		start("s-00001968a3", launcher.RoleBuilder, "question"),
		start("s-00001968a4", launcher.RolePlanner, "plan"),
		start("s-00001968a5", launcher.RolePlanner, "test"))
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	text := func(id string) (string, string) {
		t.Helper()
		got, err := ask(octo, `{"start_id":"`+id+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		return got.RoleText, got.RoleTextVersion
	}
	whole, wholeVersion := text("s-00001968a3")
	if !strings.HasPrefix(whole, strings.TrimRight(prompts.Builder("acme/app", "")[:300], "\n")) || !strings.Contains(whole, "- merge (") || !strings.Contains(whole, "- fix_main (") {
		t.Fatalf("an unknown rule didn't get the whole builder text:\n%s", whole)
	}

	conflict, version := text("s-00001968a1")
	if !strings.Contains(conflict, "- conflict (") || strings.Contains(conflict, "- merge (") || strings.Contains(conflict, "- fix_main (") {
		t.Fatalf("a conflict start didn't get only its own step:\n%s", conflict)
	}
	if !strings.Contains(conflict, "How to take new work") || !strings.Contains(conflict, "When to stop:") {
		t.Fatalf("a conflict start lacks how to take new work or when to stop:\n%s", conflict)
	}
	if version == wholeVersion || len(conflict) >= len(whole) {
		t.Fatalf("a conflict start's text isn't shorter and new: version %s vs %s", version, wholeVersion)
	}

	test, _ := text("s-00001968a2")
	if !strings.Contains(test, "- test (") || strings.Contains(test, "How to take new work") || strings.Contains(test, "When to stop:") {
		t.Fatalf("a test start got more than its own steps:\n%s", test)
	}

	plan, _ := text("s-00001968a4")
	if !strings.Contains(plan, "To plan the issue") || !strings.Contains(plan, "Task format:") {
		t.Fatalf("a plan start lacks its steps:\n%s", plan)
	}
	for _, no := range []string{"To answer a question", "To write build tasks", "To file follow-ups", "To answer waiting follow-up issues", "To split the tasks set aside"} {
		if strings.Contains(plan, no) {
			t.Errorf("a plan start with no data blocks holds %q", no)
		}
	}
	ptest, _ := text("s-00001968a5")
	if !strings.Contains(ptest, "why.rule is test") || strings.Contains(ptest, "To plan the issue") {
		t.Fatalf("a planner test start got more than its own steps:\n%s", ptest)
	}
}

// A start that takes no new work gets a text without the steps for it.
func TestTextScope(t *testing.T) {
	t.Parallel()
	no, yes := false, true
	if sc := textScope("merge", &no, nil, launcher.RoleBuilder); !sc.NoNewWork || sc.Rule != "merge" || sc.Blocks != nil {
		t.Errorf("builder scope %+v", sc)
	}
	if sc := textScope("merge", &yes, nil, launcher.RoleBuilder); sc.NoNewWork {
		t.Errorf("a start that takes work got %+v", sc)
	}
	if sc := textScope("plan", nil, nil, launcher.RolePlanner); sc.Blocks == nil || *sc.Blocks != (prompts.Blocks{}) {
		t.Errorf("a planner start with no data has blocks %+v", sc.Blocks)
	}
	d := &startData{WaitingFollowUps: make([]route.WaitingFollowUp, 1), RepeatedFindings: &repeatedFindingsData{}, ApplySplit: make([]applySplitRow, 1)}
	want := prompts.Blocks{Waiting: true, Findings: true, SetAside: true}
	if sc := textScope("plan", nil, d, launcher.RolePlanner); sc.Blocks == nil || *sc.Blocks != want {
		t.Errorf("planner scope blocks %+v, want %+v", sc.Blocks, want)
	}
}
