package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Who writes the planner's tasks passes down the levels: nearest wins, a
// lock stops changes below, "stricter" lets lower levels move only back to
// the planner, and a value Mergepace can't read counts as the planner.
func TestPlannerTasksLevels(t *testing.T) {
	t.Parallel()
	gh, pl := config.PlannerTasksGitHub, config.PlannerTasksPlanner
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"server's", Chain{}, pl},
		{"repository's own", Chain{Repo: level(repoRef, one(PlannerTasks, set(gh)))}, gh},
		{"organization's inherited", Chain{Org: level(orgRef, one(PlannerTasks, set(gh))), Repo: level(repoRef, nil)}, gh},
		{"locked to the planner", Chain{Org: level(orgRef, one(PlannerTasks, setLock(pl, Locked))), Repo: level(repoRef, one(PlannerTasks, set(gh)))}, pl},
		{"locked to GitHub issues", Chain{Org: level(orgRef, one(PlannerTasks, setLock(gh, Locked))), Repo: level(repoRef, one(PlannerTasks, set(pl)))}, gh},
		{"stricter holds a place", Chain{Org: level(orgRef, one(PlannerTasks, setLock(pl, Stricter))), Repo: level(repoRef, one(PlannerTasks, set(gh)))}, pl},
		{"stricter lets the planner be", Chain{Org: level(orgRef, one(PlannerTasks, setLock(gh, Stricter))), Repo: level(repoRef, one(PlannerTasks, set(pl)))}, pl},
		{"unreadable is the planner", Chain{Org: level(orgRef, one(PlannerTasks, set(gh))), Repo: level(repoRef, one(PlannerTasks, set("jira")))}, pl},
		{"unreadable lock is the planner", Chain{Org: level(orgRef, one(PlannerTasks, setLock("jira", Locked))), Repo: level(repoRef, one(PlannerTasks, set(gh)))}, pl},
	} {
		if got := resolveOK(t, tc.c, server()).Get(PlannerTasks).Value; got != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
	// A server that leaves it out sets nothing: the planner then writes.
	if got := resolveOK(t, Chain{Repo: level(repoRef, nil)}, Level{Ref: serverRef}).Get(PlannerTasks); got.Set {
		t.Errorf("unset server: %+v", got)
	}
	if err := level(orgRef, one(PlannerTasks, set("linear"))).Validate(); err == nil || !strings.Contains(err.Error(), "planner or github") {
		t.Errorf("Validate: %v", err)
	}
}

// Picking GitHub issues asks first with the design's line; not set counts
// as the planner, and going back to it isn't looser.
func TestPlannerTasksPreview(t *testing.T) {
	t.Parallel()
	want := []string{"Looser: Mergepace may create tasks in GitHub issues, and agents may build them without a person adding the label."}
	none := Chain{Repo: level(repoRef, nil)}
	onGH := Chain{Repo: level(repoRef, one(PlannerTasks, set(config.PlannerTasksGitHub)))}
	srv := Level{Ref: serverRef}
	if got, err := SettingLooser(PlannerTasks, none, onGH, srv); err != nil || !slices.Equal(got, want) {
		t.Fatalf("pick GitHub issues: %q, %v", got, err)
	}
	if got, err := SettingLooser(PlannerTasks, onGH, none, srv); err != nil || len(got) != 0 {
		t.Fatalf("back to the planner: %q, %v", got, err)
	}
	p, err := MovePreview(Move{Repo: "acme/app", Before: onGH, After: none}, srv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Lines, "\n"), `Who writes the planner's tasks: was "Mergepace, in GitHub issues", now "The planner".`) {
		t.Fatalf("back to the planner, in words:\n%s", strings.Join(p.Lines, "\n"))
	}
	if PlannerTasksTitle("garbled") != "The planner" || PlannerTasksTitle(nil) != "The planner" {
		t.Fatal("an unreadable value is the planner's")
	}
}

// The place in force: the level's value while its source is on, the
// server file's when no level sets it, and the planner otherwise.
func TestPlannerTasksPlaceInForce(t *testing.T) {
	t.Parallel()
	onGH := Chain{Repo: level(repoRef, one(PlannerTasks, set(config.PlannerTasksGitHub)))}
	toPlanner := Chain{Repo: level(repoRef, one(PlannerTasks, set(config.PlannerTasksPlanner)))}
	garbled := Chain{Repo: level(repoRef, one(PlannerTasks, set("anywhere")))}
	srv := Level{Ref: serverRef}
	fileGH := config.Default()
	fileGH.Tasks.PlannerTasks = config.PlannerTasksGitHub
	ghOff := config.Default()
	ghOff.Tasks.Sources = []string{config.SourceBuiltin}
	for _, tc := range []struct {
		name string
		c    Chain
		cfg  config.Config
		want string
	}{
		{"default", Chain{}, config.Default(), ""},
		{"picked", onGH, config.Default(), config.PlannerTasksGitHub},
		{"picked, source off", onGH, ghOff, ""},
		{"server file", Chain{}, fileGH, config.PlannerTasksGitHub},
		{"level wins over the file", toPlanner, fileGH, ""},
		{"unreadable wins over the file", garbled, fileGH, ""},
	} {
		eff := resolveOK(t, tc.c, srv)
		if got := PlannerTasksPlace(eff, tc.cfg); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
