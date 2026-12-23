package route

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// trackerSource is a connected tracker (ConnectedSource) for a test.
type trackerSource struct {
	*countingSource
	on  bool
	err error
}

func (s trackerSource) Connected(context.Context, string) (bool, error) { return s.on, s.err }

func trackerOf(name string, tasks ...string) *countingSource {
	return &countingSource{name: name, owns: func(string) bool { return true }, tasks: tasks}
}

func tasksOf(refs ...string) []Task {
	var out []Task
	for _, r := range refs {
		out = append(out, Task{Ref: r})
	}
	return out
}

// A connected tracker is read whatever the switches say, one that fails
// doesn't stop the others, and a ref two sources have is handed out once.
func TestConnectedSourcesAreRead(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	good, bad := trackerOf("tracker", "ENG-1", "ENG-2"), trackerOf("broken")
	bad.err = errors.New("boom")
	r.TaskSources = []TaskSource{listSource{name: "github", tasks: tasksOf("#1")}, trackerSource{bad, true, nil}, listSource{name: "other", tasks: tasksOf("ENG-2", "OPS-1")}, trackerSource{good, true, nil}}
	cfg := r.Config
	cfg.Tasks.Sources = []string{"github", "other"}
	tasks, err := readSources(context.Background(), r.taskSources(cfg), "acme/app", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := refsOf(tasks)
	slices.Sort(got)
	if want := []string{"#1", "ENG-1", "ENG-2", "OPS-1"}; !slices.Equal(got, want) {
		t.Fatalf("tasks %v, want %v", got, want)
	}
	cfg.Tasks.Sources = []string{} // every switch off
	if tasks, err := readSources(context.Background(), r.taskSources(cfg), "acme/app", nil, nil); err != nil || len(tasks) != 2 {
		t.Fatalf("switches off: %v %v, want the tracker's 2", refsOf(tasks), err)
	}
	// Any other source that fails still fails the read.
	if _, err := readSources(context.Background(), []TaskSource{listSource{name: "x", err: errors.New("boom")}, trackerSource{good, true, nil}}, "acme/app", nil, nil); err == nil {
		t.Fatal("a failing source that isn't a tracker was passed over")
	}
}

// A merge ends the task in the tracker and in the other source that has it,
// so it isn't handed out again from there.
func TestEndMergedInTrackerAndList(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	tracker, list := trackerOf("tracker", "ENG-1"), trackerOf("list", "ENG-1", "ENG-9")
	r.TaskSources = []TaskSource{list, trackerSource{tracker, true, nil}}
	if _, err := r.EndMerged(context.Background(), "acme/app", []string{"ENG-1"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tracker.done, []string{"ENG-1"}) || !slices.Equal(list.done, []string{"ENG-1"}) {
		t.Fatalf("done: tracker %v, list %v", tracker.done, list.done)
	}
}

// A tracker that is down never keeps the list's task open. A ref only the
// tracker may have is an error, so the merge is tried again.
func TestEndMergedWhileTheTrackerIsDown(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	tracker, list := trackerOf("tracker"), trackerOf("list", "ENG-1")
	tracker.err = errors.New("boom")
	r.TaskSources = []TaskSource{trackerSource{tracker, true, nil}, list}
	if _, err := r.EndMerged(context.Background(), "acme/app", []string{"ENG-1"}); err != nil {
		t.Errorf("the list has the task: %v", err)
	}
	if !slices.Equal(list.done, []string{"ENG-1"}) {
		t.Errorf("list done %v, want ENG-1", list.done)
	}
	if _, err := r.EndMerged(context.Background(), "acme/app", []string{"ENG-7"}); err == nil {
		t.Error("a ref only the tracker may have ended without an error")
	}
}

// stuckDone reads, but can't end a task.
type stuckDone struct{ trackerSource }

func (stuckDone) Done(context.Context, string, string) error { return errors.New("boom") }

// A tracker that can't end the task is the error, after the list ended it.
func TestEndMergedEndsWhereItCan(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	list := trackerOf("list", "ENG-1")
	r.TaskSources = []TaskSource{stuckDone{trackerSource{trackerOf("tracker", "ENG-1"), true, nil}}, list}
	if _, err := r.EndMerged(context.Background(), "acme/app", []string{"ENG-1"}); err == nil {
		t.Error("no error for the tracker that couldn't end it")
	}
	if !slices.Equal(list.done, []string{"ENG-1"}) {
		t.Errorf("list done %v, want ENG-1", list.done)
	}
}
