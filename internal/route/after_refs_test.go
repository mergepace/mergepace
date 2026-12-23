package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// refTracker is a task source of "ENG-n" refs for a test: states says what
// RefState answers (open, closed, "missing" or "down"), reads counts asks.
type refTracker struct {
	name   string
	key    string // the ref's key it holds: ENG
	tasks  []Task
	states map[string]string
	mu     sync.Mutex
	reads  int
}

func (s *refTracker) Name() string { return s.name }
func (s *refTracker) Owns(ref string) bool {
	return strings.Contains(ref, "-") && !strings.HasPrefix(ref, "#")
}
func (s *refTracker) Done(context.Context, string, string) error { return nil }
func (s *refTracker) Tasks(context.Context, string) ([]Task, error) {
	out := slices.Clone(s.tasks)
	for i := range out {
		out[i].SourceName = s.name
	}
	return out, nil
}
func (s *refTracker) RefState(_ context.Context, _, ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if !strings.HasPrefix(ref, s.key+"-") {
		return "", ErrRefNotHere
	}
	switch st := s.states[ref]; st {
	case "missing":
		return "", ErrRefMissing
	case "down":
		return "", errors.New("the tracker is down")
	case "":
		return "", ErrRefMissing
	default:
		return st, nil
	}
}

func taskAfter(ref string, after ...string) Task {
	return Task{Ref: ref, after: after, SourceName: "tracker"}
}

func waitsAfterMarking(t *testing.T, r *Router, tasks ...Task) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range r.markAfterRefs(context.Background(), "acme/app", &snapshot{}, tasks) {
		out[m.Ref] = m.afterWait
	}
	return out
}

func TestParseAfterRefs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"github only, as ParseAfter", "After: #12, #13", []string{"#12", "#13"}},
		{"tracker ref", "Text\nAfter: ENG-12", []string{"ENG-12"}},
		{"mixed", "After: #12, ENG-4, grp/app#9", []string{"#12", "ENG-4", "grp/app#9"}},
		{"first word is a tracker ref", "Depends on: CU-86abc12 (see ENG-1)", []string{"CU-86abc12"}},
		{"ordinary words", "After: the review", nil},
		{"none", "After: none", nil},
		{"no colon, tracker ref", "After ENG-12 lands", nil},
		{"no colon, sentence", "After UTF-8 decoding is fixed", nil},
		{"no colon, GitHub ref as before", "After #12", []string{"#12"}},
		{"no colon, tracker ref after a GitHub one", "After #12 and ENG-4", []string{"#12"}},
		{"bold with colon", "**After:** ENG-7", []string{"ENG-7"}},
		{"repeats", "After: ENG-1, ENG-1\nAfter: ENG-1", []string{"ENG-1"}},
		{"not a ref", "After: eng-12", nil},
	} {
		if got := ParseAfterRefs(c.body); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q gives %v, want %v", c.name, c.body, got, c.want)
		}
	}
	var many []string
	for i := 1; i <= MaxAfter+1; i++ {
		many = append(many, "ENG-"+string(rune('0'+i%10))+string(rune('a'+i)))
	}
	body := "After: " + strings.Join(many, ", ")
	if !tooManyAfterRefs(body) || len(ParseAfterRefs(body)) != MaxAfter {
		t.Errorf("more than %d refs: cut to %d, tooMany %v", MaxAfter, len(ParseAfterRefs(body)), tooManyAfterRefs(body))
	}
}

// A task of a tracker waits while the task it names is open, and is free
// once that one is done.
func TestTrackerTaskWaitsForTracker(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state, want string
	}{
		{"open", "ENG-2"},
		{"closed", ""},
		{"missing", "ENG-2" + missingNote},
		{"down", "ENG-2" + extCantRead},
	} {
		r := newRouter(t, baseFake())
		src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": c.state}}
		r.TaskSources = []TaskSource{src}
		got := waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-2"))
		if got["ENG-1"] != c.want {
			t.Errorf("%s: waits for %q, want %q", c.state, got["ENG-1"], c.want)
		}
	}
}

// A ref no source holds, one nobody owns, and a task that waits for a ready
// task all wait; the text says which.
func TestUnknownRefWaits(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{}}
	r.TaskSources = []TaskSource{src}
	got := waitsAfterMarking(t, r, taskAfter("ENG-1", "OPS-3"), taskAfter("ENG-5"), taskAfter("ENG-6", "ENG-5"))
	if got["ENG-1"] != "OPS-3"+extNoSource {
		t.Errorf("a ref of a key no source holds: %q", got["ENG-1"])
	}
	if got["ENG-6"] != "ENG-5" {
		t.Errorf("a ready task: %q, want it named", got["ENG-6"])
	}
	if src.reads != 1 { // OPS-3 only: ENG-5 is a ready task, nothing to read
		t.Errorf("the tracker was asked %d times, want 1", src.reads)
	}
}

// Linear and Jira can both write ENG-12: the one that holds the key answers.
func TestSharedFormGoesToTheSourceThatHoldsIt(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	other := &refTracker{name: "other", key: "OPS", states: map[string]string{"OPS-1": "closed"}}
	mine := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": "open"}}
	r.TaskSources = []TaskSource{other, mine}
	got := waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-2"), taskAfter("ENG-9", "OPS-1"))
	if got["ENG-1"] != "ENG-2" || got["ENG-9"] != "" {
		t.Errorf("waits %v, want ENG-1 for ENG-2 and ENG-9 free", got)
	}
}

// A GitHub issue can wait for a tracker's task, and a tracker's task for a
// GitHub issue, in one line.
func TestWaitAcrossSources(t *testing.T) {
	t.Parallel()
	sf := &stateFake{states: map[int]string{12: "open", 13: "closed"}}
	r := newRouter(t, baseFake())
	r.Src = sf
	src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-4": "open", "ENG-5": "closed"}}
	r.TaskSources = []TaskSource{src}
	got := waitsAfterMarking(t, r,
		Task{Ref: "#30", Number: 30, after: []string{"#13", "ENG-5", "ENG-4"}},
		Task{Ref: "#31", Number: 31, after: []string{"#13", "ENG-5"}},
		taskAfter("ENG-1", "#12", "#13", "ENG-5"),
	)
	if got["#30"] != "ENG-4" {
		t.Errorf("a GitHub task for a tracker's open task: %q", got["#30"])
	}
	if got["#31"] != "" {
		t.Errorf("both done: %q", got["#31"])
	}
	if got["ENG-1"] != "#12" {
		t.Errorf("a tracker's task for a GitHub issue: %q, want #12", got["ENG-1"])
	}
}

func TestTasksThatWaitForEachOther(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{&refTracker{name: "tracker", key: "ENG", states: map[string]string{}}}
	got := waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-2"), taskAfter("ENG-2", "ENG-1"))
	for _, ref := range []string{"ENG-1", "ENG-2"} {
		if got[ref] != "each other: ENG-1, ENG-2" {
			t.Errorf("%s: %q, want both named", ref, got[ref])
		}
	}
}

// A task that waits for nothing costs no read; a state read as done is kept,
// an open one is read again once the list's age has passed.
func TestAfterReadsAreFewAndKept(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": "closed", "ENG-3": "open"}}
	r.TaskSources = []TaskSource{src}
	clock := now
	r.Now = func() time.Time { return clock }
	waitsAfterMarking(t, r, taskAfter("ENG-1"), Task{Ref: "#5", Number: 5})
	if src.reads != 0 {
		t.Fatalf("tasks that wait for nothing made %d reads", src.reads)
	}
	waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-2", "ENG-3"))
	waitsAfterMarking(t, r, taskAfter("ENG-7", "ENG-2", "ENG-3"))
	if src.reads != 2 {
		t.Fatalf("two decisions made %d reads, want 2 (each ref once)", src.reads)
	}
	src.states["ENG-3"] = "closed"
	clock = clock.Add(2 * r.taskTTL())
	if got := waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-2", "ENG-3")); got["ENG-1"] != "" || src.reads != 3 {
		t.Fatalf("after the open state aged: waits %q, %d reads; want free and one more read", got["ENG-1"], src.reads)
	}
}

// The tasks given aren't changed (they may be the router's cached list).
func TestMarkAfterRefsLeavesTheListAlone(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{&refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": "open"}}}
	tasks := []Task{taskAfter("ENG-1", "ENG-2")}
	if got := r.markAfterRefs(context.Background(), "acme/app", &snapshot{}, tasks); got[0].afterWait == "" || tasks[0].afterWait != "" {
		t.Fatalf("marked %q, original %q", got[0].afterWait, tasks[0].afterWait)
	}
}

// Through Next: a tracker's task that names an open task is not handed out
// and says why; once that task is done, it is.
func TestNextHoldsATrackerTaskForItsPrerequisite(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": "open"},
		tasks: []Task{{Ref: "ENG-1", Title: "Second", Paths: []string{"web/x.go"}, after: []string{"ENG-2"}}}}
	r.TaskSources = []TaskSource{src}
	cfg := r.Config
	cfg.Tasks.Sources = []string{"tracker"}
	r.Config = cfg
	res := next(t, r, "builder-1")
	if res.Status == Assigned {
		t.Fatalf("handed out %v while ENG-2 is open", res.Task)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Kind != SkipAfter || res.Skipped[0].With != "waits for ENG-2" || !slices.Equal(res.Skipped[0].Blockers, []string{"ENG-2"}) {
		t.Fatalf("skipped %+v, want ENG-1 waiting for ENG-2", res.Skipped)
	}
	src.states["ENG-2"] = "closed"
	r2 := newRouter(t, baseFake())
	r2.TaskSources, r2.Config = r.TaskSources, cfg
	if res := next(t, r2, "builder-1"); res.Status != Assigned || res.Task.Ref != "ENG-1" {
		t.Fatalf("with ENG-2 done: %+v, want ENG-1 handed out", res)
	}
}
