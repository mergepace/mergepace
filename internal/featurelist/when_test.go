package featurelist

import (
	"os"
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
	if got := sec.When("off", false); got != "Once a week, or after a risky merge" {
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

// The docs table says exactly what WhenAll gives, row by row.
func TestConceptsTableMatchesWhenAll(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../docs/guide/concepts.md")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, l := range strings.Split(string(src), "\n") {
		cells := strings.Split(strings.Trim(l, "| "), " | ")
		if len(cells) == 2 && cells[0] != "Agent" && !strings.HasPrefix(cells[0], "---") {
			rows = append(rows, cells[0]+": "+cells[1])
		}
	}
	for _, want := range WhenAll() {
		if !slices.Contains(rows, want) {
			t.Errorf("docs/guide/concepts.md has no row %q", want)
		}
	}
}

// A choice's words are the question's own labels, never retyped.
func TestWhenReadsTheQuestionsLabels(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"security", "qa", "improver"} {
		f, _ := ByID(id)
		for _, c := range f.Asks[0].Choices {
			if got := f.When(c.Value, true); got != c.Name {
				t.Errorf("%s %s: %q, want %q", id, c.Value, got, c.Name)
			}
		}
	}
}
