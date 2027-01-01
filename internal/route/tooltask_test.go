package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// toolSource is refTracker as a connected task tool with a name for people.
type toolSource struct{ *refTracker }

func (toolSource) Connected(context.Context, string) (bool, error) { return true, nil }
func (s toolSource) Title() string                                 { return strings.ToUpper(s.name[:1]) + s.name[1:] }

// toolRouter is a router whose only tasks are a connected tool's: ENG-1 and
// ENG-2, in the states given (Mergepace's own list of them never changes).
func toolRouter(t *testing.T, states map[string]string) (*Router, *refTracker) {
	t.Helper()
	r := newRouter(t, baseFake())
	src := &refTracker{name: "tracker", key: "ENG", states: states,
		tasks: []Task{{Ref: "ENG-1", Title: "One", Paths: []string{"a/x.go"}}, {Ref: "ENG-2", Title: "Two", Paths: []string{"b/x.go"}}}}
	r.TaskSources = []TaskSource{toolSource{src}}
	r.Config.Tasks.Sources = []string{}
	return r, src
}

func (s *refTracker) set(ref, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[ref] = state
}

// What a tool says of a task, and whether the work on it stops: only
// canceled, closed without a reason and deleted do. One that can't be read
// is neither fine nor canceled.
func TestToolTaskStates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state string
		want  ToolState
		ended bool
		why   string
	}{
		{RefOpen, ToolOpen, false, ""},
		{RefClosed, ToolDone, false, ""},
		{RefCanceled, ToolCanceled, true, "ENG-1 was canceled in Tracker."},
		{RefClosedUnsaid, ToolClosed, true, "ENG-1 was closed in Tracker."},
		{"missing", ToolGone, true, "ENG-1 isn't in Tracker any more."},
		{"down", ToolUnread, false, "can't tell whether it was canceled"},
		{"a word it doesn't know", ToolUnread, false, "can't tell whether it was canceled"},
	} {
		r, _ := toolRouter(t, map[string]string{"ENG-1": c.state})
		got := r.ToolTask(context.Background(), "acme/app", "ENG-1")
		if got.State != c.want || got.Ended() != c.ended || (c.why == "") != (got.Why() == "") || !strings.Contains(got.Why(), c.why) {
			t.Errorf("%q: %+v, ended %v, %q; want %q, %v, %q", c.state, got, got.Ended(), got.Why(), c.want, c.ended, c.why)
		}
	}
	r, src := toolRouter(t, map[string]string{})
	for _, ref := range []string{"#12", "OPS-4", "feat/1"} {
		if got := r.ToolTask(context.Background(), "acme/app", ref); got.State != ToolNone || got.Ended() {
			t.Errorf("%s, no task of the tool: %+v", ref, got)
		}
	}
	if src.reads != 1 { // OPS-4 only: the others aren't in its form
		t.Errorf("%d reads, want 1", src.reads)
	}
}

// With two tools that own the same form of ref, the one that still has the
// task decides, and "deleted" needs every one of them to answer.
func TestToolTaskOfTwoTools(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want ToolState
	}{{"missing", RefOpen, ToolOpen}, {"missing", "down", ToolUnread}, {"down", RefCanceled, ToolCanceled}, {"missing", "missing", ToolGone}, {"missing", RefClosed, ToolDone}} {
		r := newRouter(t, baseFake())
		r.TaskSources = []TaskSource{toolSource{&refTracker{name: "one", key: "ENG", states: map[string]string{"ENG-1": c.a}}},
			toolSource{&refTracker{name: "two", key: "ENG", states: map[string]string{"ENG-1": c.b}}}}
		if got := r.ToolTask(context.Background(), "acme/app", "ENG-1"); got.State != c.want {
			t.Errorf("%s and %s: %q, want %q", c.a, c.b, got.State, c.want)
		}
	}
}

// A task canceled in its tool while an agent holds it: the agent's next call
// ends the claim, says why and hands it the next task. Its tool not
// answering, or the task finished there, changes nothing.
func TestNextStopsACanceledTask(t *testing.T) {
	t.Parallel()
	r, src := toolRouter(t, map[string]string{"ENG-1": RefOpen, "ENG-2": RefOpen})
	first := next(t, r, "builder-1")
	if first.Status != Assigned || first.Task.Ref != "ENG-1" {
		t.Fatalf("got %+v, want ENG-1", first)
	}
	for _, st := range []string{"down", RefClosed, RefOpen} {
		src.set("ENG-1", st)
		if res := next(t, r, "builder-1"); res.Status != Assigned || res.Task.Ref != "ENG-1" || res.Lease.ID != first.Lease.ID {
			t.Fatalf("%s: %+v, want the same claim renewed", st, res)
		}
	}
	src.set("ENG-1", RefCanceled)
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task.Ref != "ENG-2" || !strings.HasPrefix(res.Reason, "ENG-1 was canceled in Tracker. Stop working on it.") {
		t.Fatalf("got %+v, want ENG-2 and why ENG-1 stopped", res)
	}
	if e, ok, err := r.Leases.Ended(first.Lease.ID, r.now()); err != nil || !ok || e.Reason != lease.EndTaskClosed {
		t.Fatalf("end record %+v, %v, %v; want task_closed", e, ok, err)
	}
}

// The list a task comes from may be a minute old: a task deleted or finished
// since isn't handed out, and while the tool can't be read its tasks wait.
func TestNextChecksATaskInItsTool(t *testing.T) {
	t.Parallel()
	r, src := toolRouter(t, map[string]string{"ENG-1": "missing", "ENG-2": RefOpen})
	if res := next(t, r, "builder-1"); res.Status != Assigned || res.Task.Ref != "ENG-2" {
		t.Fatalf("ENG-1 deleted: %+v, want ENG-2", res)
	}
	src.set("ENG-1", "down")
	if res := next(t, r, "builder-2"); res.Status != Wait || res.Why != NoFreeTask || !strings.Contains(res.Reason, "Couldn't read ENG-1 in Tracker") {
		t.Fatalf("the tool down: %+v, want to wait and why", res)
	}
	src.set("ENG-1", RefClosed)
	if res := next(t, r, "builder-2"); res.Status == Assigned {
		t.Fatalf("ENG-1 finished: handed out %+v", res.Task)
	}
	src.set("ENG-1", RefOpen)
	if res := next(t, r, "builder-2"); res.Status != Assigned || res.Task.Ref != "ENG-1" {
		t.Fatalf("open again: %+v, want ENG-1", res)
	}
}

// A tool that is down holds only its own tasks: the code host's go on.
func TestAToolThatIsDownHoldsOnlyItsTasks(t *testing.T) {
	t.Parallel()
	r, src := toolRouter(t, map[string]string{"ENG-1": "down", "ENG-2": "down"})
	r.TaskSources = append(r.TaskSources, listSource{name: "other", tasks: []Task{{Ref: "OPS-9", SourceName: "other", Paths: []string{"z.go"}, Order: now.Add(time.Hour)}}})
	r.Config.Tasks.Sources = []string{"other"}
	if res := next(t, r, "builder-1"); res.Status != Assigned || res.Task.Ref != "OPS-9" {
		t.Fatalf("got %+v, want OPS-9", res)
	}
	if src.reads != 1 {
		t.Fatalf("%d reads of a tool that is down, want 1", src.reads)
	}
}

// One call never reads its way through a long list of canceled tasks.
func TestNextStopsReadingCanceledTasks(t *testing.T) {
	t.Parallel()
	r, src := toolRouter(t, map[string]string{})
	src.tasks = nil
	for _, n := range []string{"1", "2", "3", "4", "5", "6"} {
		src.tasks = append(src.tasks, Task{Ref: "ENG-" + n, Paths: []string{n + ".go"}})
		src.states["ENG-"+n] = RefCanceled
	}
	if res := next(t, r, "builder-1"); res.Status != Wait || src.reads != maxTaskChecks {
		t.Fatalf("%+v after %d reads, want to wait after %d", res, src.reads, maxTaskChecks)
	}
}

// claim_task: a canceled, deleted or finished task isn't claimed, and one
// that can't be read waits. A claim held on a task canceled since ends. The
// agent's own open pull request for a finished task can still be fixed.
func TestClaimOfATaskThatEndedInItsTool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for st, words := range map[string]string{RefCanceled: "was canceled in Tracker", "missing": "isn't in Tracker any more", RefClosed: "is finished in Tracker", "down": "Try again in a minute"} {
		r, _ := toolRouter(t, map[string]string{"ENG-1": st})
		res, err := r.Claim(ctx, "acme/app", "builder-1", "ENG-1", []string{"a/x.go"})
		if err != nil || res.Status != Wait || !strings.Contains(res.Reason, words) {
			t.Errorf("%s: %+v, %v; want to wait with %q", st, res, err, words)
		}
	}
	r, src := toolRouter(t, map[string]string{"ENG-1": RefOpen})
	got, err := r.Claim(ctx, "acme/app", "builder-1", "ENG-1", []string{"a/x.go"})
	if err != nil || got.Status != Assigned {
		t.Fatalf("open: %+v, %v", got, err)
	}
	src.set("ENG-1", "down")
	if res, err := r.Claim(ctx, "acme/app", "builder-1", "ENG-1", []string{"a/x.go"}); err != nil || res.Status != Assigned {
		t.Fatalf("held, the tool down: %+v, %v; want it renewed", res, err)
	}
	src.set("ENG-1", RefCanceled)
	if res, err := r.Claim(ctx, "acme/app", "builder-1", "ENG-1", []string{"a/x.go"}); err != nil || res.Status != Wait {
		t.Fatalf("held, then canceled: %+v, %v; want it refused", res, err)
	}
	if active, _ := r.Leases.ReadActive("acme/app", r.now()); len(active) != 0 {
		t.Fatalf("the claim stayed: %+v", active)
	}
	for _, st := range []string{RefClosed, "down"} {
		src.set("ENG-1", st)
		if res, held := r.claimEndedInTool(ctx, "acme/app", "ENG-1", nil, true); held {
			t.Errorf("a fix of an open pull request, %s: %+v, want it to go on", st, res)
		}
	}
}

// A number the tool doesn't have is said, so a person can correct the line;
// a tool that can't be read isn't taken for one.
func TestAfterARefItsToolDoesntHave(t *testing.T) {
	t.Parallel()
	r, src := toolRouter(t, map[string]string{"ENG-999": "missing", "ENG-3": "down", "ENG-4": RefCanceled, "ENG-5": RefClosedUnsaid})
	waits := waitsAfterMarking(t, r, taskAfter("ENG-1", "ENG-999", "ENG-3"), taskAfter("ENG-2", "ENG-4", "ENG-5"))
	if waits["ENG-1"] != "ENG-999 (isn't in Tracker: check the number), ENG-3 (can't read it)" {
		t.Errorf("waits for %q", waits["ENG-1"])
	}
	if got := NotInTool(waits["ENG-1"]); len(got) != 1 || got[0] != "ENG-999 isn't in Tracker" {
		t.Errorf("not in its tool: %q", got)
	}
	if waits["ENG-2"] != "" {
		t.Errorf("canceled and closed tasks are waited for: %q", waits["ENG-2"])
	}
	src.tasks = []Task{{Ref: "ENG-1", Paths: []string{"a.go"}, after: []string{"ENG-999"}}}
	res := next(t, r, "builder-1")
	if res.Status != Wait || !strings.Contains(res.Reason, "ENG-1 (After: ENG-999 isn't in Tracker). Fix its After: line.") {
		t.Errorf("next: %+v", res)
	}
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil || !strings.Contains(q.NothingStartable, "ENG-999 isn't in Tracker") {
		t.Errorf("queue says %q, %v", q.NothingStartable, err)
	}
}

// With no connected tool, nothing is read for a hand-out.
func TestNoToolNoCheck(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	if c := r.newToolChecks(); c != nil {
		t.Fatalf("checks %+v with no connected tool", c)
	}
	var none *toolChecks
	if ok, due := none.look(Task{Ref: "ENG-1"}); !ok || due != nil {
		t.Fatalf("no checks: %v, %v", ok, due)
	}
}
