package setupcheck

import (
	"slices"
	"testing"
)

func TestOrderPutsTestsFirstAndRequireLast(t *testing.T) {
	t.Parallel()
	got := Order([]string{StepConnect, StepTasks, StepMerge, StepTests, StepAgent, StepMode})
	want := []string{StepTests, StepConnect, StepTasks, StepAgent, StepMode, StepMerge}
	if !slices.Equal(got, want) {
		t.Fatalf("Order = %v, want %v", got, want)
	}
}

func TestStepFactsPathWithoutTasks(t *testing.T) {
	t.Parallel()
	for _, id := range []string{StepTasks, StepWho, StepAgent, StepFirstTask, StepMode} {
		if !(StepFacts{Landing: true}).Optional(id) {
			t.Errorf("%s should be optional with no tasks", id)
		}
		if (StepFacts{Landing: true, TasksOn: true}).Optional(id) {
			t.Errorf("%s should be needed once tasks are on", id)
		}
		if (StepFacts{}).Optional(id) {
			t.Errorf("%s should be needed by default", id)
		}
	}
	if (StepFacts{Landing: true}).Optional(StepConnect) {
		t.Error("connecting is always needed")
	}
}

func TestRequireOfferedAfterFirstMerge(t *testing.T) {
	t.Parallel()
	if (StepFacts{}).RequireOffered() || !(StepFacts{Merged: true}).RequireOffered() {
		t.Fatal("offered only after a merge")
	}
	if (StepFacts{NoTests: true}).RequireWarning() == "" || (StepFacts{}).RequireWarning() != "" {
		t.Fatal("warning only with no tests")
	}
}
