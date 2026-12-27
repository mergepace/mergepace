package featurelist

import (
	"slices"
	"strings"
	"testing"
)

// Every row of "Who does what" says when its agent runs, on or off.
func TestEveryAgentSaysWhenItRuns(t *testing.T) {
	t.Parallel()
	parts := []string{BeforeMerge, AfterMerge, AfterDeploy, OnSchedule, Outsider, TaskFree, WhenStuck}
	for _, s := range Sections(Agents) {
		if s.Name != "Who does what" {
			continue
		}
		for _, f := range s.Features {
			off, on := f.When("", false), f.When("", true)
			if off == "" || on == "" {
				t.Errorf("%s says no when: off %q, on %q", f.ID, off, on)
			}
			if !slices.Contains(parts, whenOf[f.ID].Part) {
				t.Errorf("%s runs %q, which is no part", f.ID, whenOf[f.ID].Part)
			}
		}
	}
}

func TestWhenChoiceInForceAndWhileOff(t *testing.T) {
	t.Parallel()
	sec, _ := ByID("security")
	if got := sec.When("risky_merges", true); got != "After a risky merge" {
		t.Errorf("on: %q", got)
	}
	if got := sec.When("off", false); got != "Weekly, or after a risky merge" {
		t.Errorf("off: %q", got)
	}
	if got := sec.When("something new", true); got != OnSchedule {
		t.Errorf("a value it doesn't know: %q", got)
	}
}

func TestHoldingSaysWhereToGo(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{"security": "Reviewers panel", "docs": "Knowledge", "qa": "never holds a merge", "reviewers": "", "builders": ""} {
		f, _ := ByID(id)
		got := f.Holding()
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}
