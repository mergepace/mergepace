package todayline

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Each reason is one short group, what starts next first; a reason with no
// task isn't shown.
func TestGroups(t *testing.T) {
	t.Parallel()
	got := Groups(route.WaitCounts{Ready: 3, AfterTask: 17, Folder: 11, Files: 2, Person: 1, Other: 4}, "web")
	want := []ui.WaitGroup{{N: 3, Text: "start next"}, {N: 17, Text: "wait for another task to finish"}, {N: 11, Text: "wait for a busy folder, web"},
		{N: 2, Text: "wait for a file"}, {N: 1, Text: "waits for a person"}, {N: 4, Text: "wait for something else"}}
	if !slices.Equal(got, want) {
		t.Errorf("groups = %+v", got)
	}
	one := Groups(route.WaitCounts{Ready: 1, AfterTask: 1, Folder: 1, Files: 1}, "")
	wantOne := []ui.WaitGroup{{N: 1, Text: "starts next"}, {N: 1, Text: "waits for another task to finish"}, {N: 1, Text: "waits for a busy folder"}, {N: 1, Text: "waits for a file"}}
	if !slices.Equal(one, wantOne) {
		t.Errorf("one of each = %+v", one)
	}
	if got := Groups(route.WaitCounts{}, "web"); len(got) != 0 {
		t.Errorf("no tasks = %+v", got)
	}
}
