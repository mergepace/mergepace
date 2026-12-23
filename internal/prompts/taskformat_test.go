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
	got := taskform.Read(taskExample)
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
	if !strings.Contains(text, "```\n"+taskExample+"\n```") {
		t.Error("the planner text doesn't show the example task")
	}
	for _, want := range []string{`"(new)"`, `beside "Design:"`} {
		if !strings.Contains(text, want) {
			t.Errorf("planner text lacks %q", want)
		}
	}
}

// The fixed text in prompts.go is exactly what taskform.Write gives for the
// task it describes.
func TestPlannerTaskExampleMatchesTaskform(t *testing.T) {
	t.Parallel()
	want, err := taskform.Write(taskform.Task{
		Title:      "Say why a pull request cannot merge yet",
		What:       "Say in plain words why a pull request can't merge yet. The page shows only a code today.",
		DoneWhen:   []string{"The page names the missing approval in a sentence", "The user docs that describe this are updated"},
		HowToCheck: "go test ./internal/mergehelp",
		NotInTask:  "the merge rules themselves.",
		After:      []string{"#12"},
		Paths:      []taskform.Path{{Name: "internal/mergehelp/why.go"}, {Name: "internal/mergehelp/why_test.go", New: true}},
		Design:     "docs/design/messages/README.md (Checks)",
		Extra:      []string{"Home: Overview › Pull requests", "Parts: status card"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(want) != taskExample {
		t.Errorf("taskExample drifted from taskform.Write:\n%s\nwant:\n%s", taskExample, want)
	}
}
