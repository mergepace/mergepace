package prompts

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/taskform"
)

// The planner's example is written by taskform, so it reads back as the task
// it was made from and can't drift from the task check.
func TestPlannerTaskExampleReadsBack(t *testing.T) {
	t.Parallel()
	example := taskExample()
	if example == "" {
		t.Fatal("the example task is refused by taskform.Write")
	}
	got := taskform.Read(example)
	if len(got.Paths) != 2 || !got.Paths[1].New || got.Paths[0].New {
		t.Errorf("paths read back as %+v, want the second one marked (new)", got.Paths)
	}
	if len(got.DoneWhen) != 2 || len(got.After) != 1 || got.Design == "" || got.Unplaced != "" || got.PathsUnread != "" {
		t.Errorf("example reads back as %+v", got)
	}
	if len(got.Extra) != 2 {
		t.Errorf("extra lines read back as %v, want Home and Parts", got.Extra)
	}
}

func TestPlannerTextHasTheLayout(t *testing.T) {
	t.Parallel()
	text := Planner("acme/app", "", "", "")
	if !strings.Contains(text, "```\n"+taskExample()+"\n```") {
		t.Error("the planner text doesn't show the example task")
	}
	for _, want := range []string{`"(new)"`, `beside "Design:"`} {
		if !strings.Contains(text, want) {
			t.Errorf("planner text lacks %q", want)
		}
	}
}
