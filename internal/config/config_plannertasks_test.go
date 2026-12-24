package config

import (
	"slices"
	"strings"
	"testing"
)

// tasks.planner_tasks: the planner by default and for anything Mergepace
// can't read; a place counts only while its source is on.
func TestPlannerTasksPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
		sources     []string
		want        string
	}{
		{"default", "", nil, ""},
		{"planner", "planner", nil, ""},
		{"github with the default sources", "github", nil, PlannerTasksGitHub},
		{"case and spaces", "  GitHub ", nil, PlannerTasksGitHub},
		{"github while its source is off", "github", []string{SourceBuiltin}, ""},
		{"github with no source on", "github", []string{}, ""},
		{"a place it can't write in", "builtin", []string{SourceBuiltin}, ""},
		{"unreadable", "mergepace", nil, ""},
	} {
		c := Default()
		c.Tasks.PlannerTasks, c.Tasks.Sources = tc.value, tc.sources
		if got := c.PlannerTasksPlace(); got != tc.want {
			t.Errorf("%s: place %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPlannerTasksError(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"", "planner", "github", " GitHub "} {
		if err := PlannerTasksError(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	err := PlannerTasksError("linear")
	if err == nil || !strings.Contains(err.Error(), "tasks.planner_tasks must be one of planner, github") {
		t.Fatalf("linear: %v", err)
	}
	c := Default()
	c.Tasks.PlannerTasks = "anyone"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "tasks.planner_tasks") {
		t.Fatalf("Validate: %v", err)
	}
	if !PlannerTasksWritable("github") || PlannerTasksWritable("planner") || PlannerTasksWritable("builtin") || PlannerTasksWritable("hook") {
		t.Fatal("only GitHub issues can be written in")
	}
}

// Picking a place is looser, in the design's words, with the strangers'
// line on a public repository; going back to the planner isn't.
func TestPlannerTasksLooser(t *testing.T) {
	t.Parallel()
	want := "Looser: Mergepace may create tasks in GitHub issues, and agents may build them without a person adding the label."
	if got := PlannerTasksLooser("", "github", false); !slices.Equal(got, []string{want}) {
		t.Fatalf("private: %q", got)
	}
	if got := PlannerTasksLooser("planner", "github", true); !slices.Equal(got, []string{want + " Text from strangers can influence what the planner writes."}) {
		t.Fatalf("public: %q", got)
	}
	// A value Mergepace can't read counts as the planner, so moving from it
	// is looser too.
	if got := PlannerTasksLooser("garbled", "github", false); len(got) != 1 {
		t.Fatalf("from unreadable: %q", got)
	}
	for _, tc := range [][2]string{{"github", "planner"}, {"github", ""}, {"github", "github"}, {"", "planner"}, {"", "garbled"}} {
		if got := PlannerTasksLooser(tc[0], tc[1], true); got != nil {
			t.Errorf("%q → %q: %q, want nothing looser", tc[0], tc[1], got)
		}
	}
}
