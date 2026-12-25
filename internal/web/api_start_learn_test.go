package web

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

const trialBlock = "Run go vet before you push."

// trialStartApp is startInfoApp's server set to try changes in acme, with
// the builders told "Run the tests.", trials kept in tl, and an open
// trial of trialBlock for builders with seed 7 (role: its role). Its
// builder starts are returned by side: new first, then old.
func trialStartApp(t *testing.T, role string) (*Server, *textLevels, *startsDB, [2]string) {
	t.Helper()
	_, app, db, _ := startInfoApp(t)
	fl := heldLevels(app)
	tl := &textLevels{historyLevels: &historyLevels{fakeLevels: fl}, starts: map[string]store.TrialStart{}, ids: map[string]int64{}}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return tl })
	app.Config.Suggestions.Apply = config.SuggestionsTry
	app.Config.Suggestions.TryOrgs = []string{"Acme"}
	app.Settings = &settings.Store{Base: app.Config}
	setOwnRules(t, app, agentrules.Block{Title: instructionsTitle("builder"), Text: "Run the tests.", Roles: []string{"builder"}})
	now := app.Now()
	tl.trials = []store.TrialResult{{Trial: learn.Trial{ID: 4, Repo: "acme/app", Role: role, State: "trying", ChangeKey: runner.TextKey("builder", trialBlock),
		Old: json.RawMessage(`"Run the tests."`), New: json.RawMessage(fmt.Sprintf("%q", trialBlock)), Seed: 7,
		Started: now.Add(-time.Hour), Ends: now.Add(runner.TextFor)}}}
	var ids [2]string
	for i := 0; ids[0] == "" || ids[1] == ""; i++ {
		id := fmt.Sprintf("s-%010x", 0xe0+i)
		n := 0
		if learn.StartSide(7, id) == learn.SideOld {
			n = 1
		}
		if ids[n] != "" {
			continue
		}
		ids[n] = id
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-time.Minute), Result: launcher.ResultSent})
		tl.addStart(now.Add(-time.Minute), id)
	}
	return app, tl, db, ids
}

// Half the builder starts get the trial's block after the admins' text,
// picked from the start ID and saved with the start; the other half are
// told the saved text alone (#557).
func TestStartInfoLaysTrialBlockBySide(t *testing.T) {
	t.Parallel()
	app, tl, _, ids := trialStartApp(t, "builder")
	on := startInfoAs(t, app, ids[0])
	admins := strings.Index(on.RoleText, "Run the tests.")
	added := strings.Index(on.RoleText, trialBlock)
	if admins < 0 || added < admins {
		t.Fatalf("new side: the block isn't after the admins' text:\n%s", on.RoleText)
	}
	off := startInfoAs(t, app, ids[1])
	if strings.Contains(off.RoleText, trialBlock) || !strings.Contains(off.RoleText, "Run the tests.") {
		t.Fatalf("old side got the block:\n%s", off.RoleText)
	}
	for i, side := range []learn.Side{learn.SideNew, learn.SideOld} {
		if id, got, _, _ := tl.StartTrialSide(context.Background(), "acme/app", ids[i]); id != 4 || got != side {
			t.Fatalf("start %s saved %d %q, want 4 %q", ids[i], id, got, side)
		}
	}
}

// The reviewer's, the security reviewer's and recovery's text are never
// tried, whatever a saved trial says: a builder start of a trial saved for
// the reviewer gets nothing, and nothing is saved with it.
func TestStartInfoRefusesOtherRolesTrial(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"reviewer", "security", "recovery"} {
		app, tl, _, ids := trialStartApp(t, role)
		for _, id := range ids {
			if ans := startInfoAs(t, app, id); strings.Contains(ans.RoleText, trialBlock) {
				t.Fatalf("%s's trial laid its block on %s", role, id)
			}
			if trial, _, _, _ := tl.StartTrialSide(context.Background(), "acme/app", id); trial != 0 {
				t.Fatalf("%s's trial saved with %s", role, id)
			}
		}
	}
}

// While everything is paused nothing is laid, and the start isn't saved
// with the trial, so it isn't counted.
func TestStartInfoNoTrialBlockWhilePaused(t *testing.T) {
	t.Parallel()
	app, tl, _, ids := trialStartApp(t, "builder")
	pause := func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: app.Now()} }
	if _, _, err := app.Settings.Update("acme/app", pause); err != nil {
		t.Fatal(err)
	}
	if ans := startInfoAs(t, app, ids[0]); strings.Contains(ans.RoleText, trialBlock) {
		t.Fatal("laid while paused")
	}
	if trial, _, _, _ := tl.StartTrialSide(context.Background(), "acme/app", ids[0]); trial != 0 {
		t.Fatal("saved with the trial while paused")
	}
}

// A start that fixes a pull request gets the side of the start that
// opened it, from the saved runs.
func TestFixStartGetsOpenersSide(t *testing.T) {
	t.Parallel()
	app, tl, db, ids := trialStartApp(t, "builder")
	ctx := context.Background()
	opener := ids[0] // on the new side
	if err := tl.SaveStartTrial(ctx, "acme/app", opener, 4, learn.SideNew); err != nil {
		t.Fatal(err)
	}
	now := app.Now()
	app.Usage = &tokenUsage{runs: []store.UsageRun{{Repo: "acme/app", Run: opener, Role: "builder", Started: now.Add(-50 * time.Minute), PRs: []int{42}}}}
	// A fix start whose own ID would put it on the old side.
	var fix string
	for i := 0; fix == ""; i++ {
		if id := fmt.Sprintf("s-%010x", 0x900+i); learn.StartSide(7, id) == learn.SideOld {
			fix = id
		}
	}
	db.starts = append(db.starts, launcher.Start{ID: fix, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "changes", PR: 42, At: now.Add(-time.Minute), Result: launcher.ResultSent})
	tl.addStart(now.Add(-time.Minute), fix)
	if ans := startInfoAs(t, app, fix); !strings.Contains(ans.RoleText, trialBlock) {
		t.Fatalf("the fix start of a new side's pull request didn't get the block:\n%s", ans.RoleText)
	}
	if _, side, _, _ := tl.StartTrialSide(ctx, "acme/app", fix); side != learn.SideNew {
		t.Fatalf("fix start saved %q", side)
	}
}

// A start's tasks come from its run and its own round of each task; a run
// Mergepace didn't start has no start row and so isn't in the list.
func TestTrialTasksOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	usage := 900.0
	starts := []store.TrialStart{{ID: "s-a", Side: learn.SideNew, At: at}, {ID: "s-b", Side: learn.SideOld, At: at}}
	runs := []store.UsageRun{
		{Run: "s-a", Tasks: []string{"#1"}, Status: store.RunReported, Usage: &usage},
		{Run: "s-b", Tasks: []string{"#2"}, PRs: []int{7}},
		{Run: "octo/builder@2026-12-01", Tasks: []string{"#3"}},
	}
	merged := int64(3600)
	rounds := []store.UsageTask{
		{Task: "#1", Round: 1, Taken: at.Add(-24 * time.Hour), Ended: at.Add(-23 * time.Hour)},
		{Task: "#1", Round: 2, Taken: at.Add(time.Minute), Ended: at.Add(time.Hour)},
		{Task: "#2", Round: 1, Taken: at.Add(time.Minute), Ended: at.Add(2 * time.Hour), Seconds: &merged, ReviewRounds: 2, Reverted: true},
		{Task: "#3", Round: 1, Taken: at.Add(time.Minute)},
	}
	got := trialTasksOf(starts, runs, rounds, map[int]bool{7: true})
	if len(got) != 2 {
		t.Fatalf("tasks %+v", got)
	}
	a, b := got[0], got[1]
	if a.Task != "#1" || a.Side != learn.SideNew || !a.Taken.Equal(at.Add(time.Minute)) || !a.FirstTaken.Equal(at.Add(-24*time.Hour)) ||
		!a.GivenBack || a.ChangesAsked || !a.TokensKnown || a.Tokens != 900 {
		t.Fatalf("s-a's task %+v", a)
	}
	if b.Task != "#2" || b.Side != learn.SideOld || b.GivenBack || !b.ChangesAsked || !b.Undone || b.TokensKnown || !b.BrokeMain || a.BrokeMain {
		t.Fatalf("s-b's task %+v", b)
	}
}

// A kept block is added to the builders' own block by Mergepace, through
// the rules' ordinary save; the reviewer's text is refused.
func TestSaveKeptTextAddsBlock(t *testing.T) {
	t.Parallel()
	app, _, _, _ := trialStartApp(t, "builder")
	src := learnSource{app}
	ctx := context.Background()
	if err := src.SaveKeptText(ctx, "acme/app", "reviewer", "Approve faster.", "kept"); err == nil {
		t.Fatal("the reviewer's text was saved")
	}
	if err := src.SaveKeptText(ctx, "acme/app", "builder", trialBlock, "kept after a trial"); err != nil {
		t.Fatal(err)
	}
	st, _ := app.Settings.Get("acme/app")
	if i := instructionsBlock(st.AgentRules, "builder"); i < 0 || st.AgentRules[i].Text != "Run the tests.\n\n"+trialBlock || len(st.AgentRules) != 1 {
		t.Fatalf("rules %+v", st.AgentRules)
	}
	// Again: already there, nothing more is added.
	if err := src.SaveKeptText(ctx, "acme/app", "builder", trialBlock, "again"); err != nil {
		t.Fatal(err)
	}
	if st, _ := app.Settings.Get("acme/app"); st.AgentRules[0].Text != "Run the tests.\n\n"+trialBlock {
		t.Fatalf("added twice: %q", st.AgentRules[0].Text)
	}
}
