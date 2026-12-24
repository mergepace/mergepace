package plannertask

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskform"
)

// fakeHost is a platform with issues numbered from 1.
type fakeHost struct {
	mu      sync.Mutex
	issues  []fakeIssue
	opens   int
	openErr error
	// exists are the refs HasTask finds, beside the issues.
	exists []string
}

type fakeIssue struct {
	title, body string
	labels      []string
}

func (h *fakeHost) FindTask(_ context.Context, _, title, body string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, is := range h.issues {
		if is.title == title && is.body == body {
			return "#" + strconv.Itoa(i+1), nil
		}
	}
	return "", nil
}

func (h *fakeHost) OpenTask(_ context.Context, _, title, body string, labels []string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.opens++
	if h.openErr != nil {
		return "", h.openErr
	}
	h.issues = append(h.issues, fakeIssue{title, body, labels})
	return "#" + strconv.Itoa(len(h.issues)), nil
}

func (h *fakeHost) HasTask(_ context.Context, _, ref string) (bool, bool, error) {
	if !strings.HasPrefix(ref, "#") {
		return false, false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, _ := strconv.Atoi(ref[1:])
	return (n >= 1 && n <= len(h.issues)) || slices.Contains(h.exists, ref), true, nil
}

var at = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func newWriter() (Writer, *MemStore, *fakeHost) {
	st := NewMemStore("s-plan1")
	h := &fakeHost{exists: []string{"#12"}}
	w := Writer{Store: st, Host: h, Place: "the issue list", Labels: Labels{Task: "agent-ready", Strong: "agent-strong", Light: "agent-light"},
		Known: func(_ context.Context, _ string, refs []string) ([]string, error) {
			var out []string
			for _, r := range refs {
				if r == "ENG-4" {
					out = append(out, r)
				}
			}
			return out, nil
		},
		Now: func() time.Time { return at }}
	return w, st, h
}

func goodTask() Fields {
	return Fields{Title: "Show the merge queue", What: "People can't see what waits to merge.",
		DoneWhen: "- [ ] The queue shows on Today\n- [ ] The user docs are updated", HowToCheck: "go test ./internal/queue",
		Paths: []string{"internal/queue/queue.go", "internal/queue/show.go (new)"}, After: []string{"#12", "ENG-4"},
		Design: "docs/design/app/README.md (Today)", Lines: []string{"Home: Today › Queue"}, Tier: "strong"}
}

func refusalOf(t *testing.T, err error) *Refusal {
	t.Helper()
	var rf *Refusal
	if !errors.As(err, &rf) {
		t.Fatalf("err = %v, want a *Refusal", err)
	}
	return rf
}

// A planner's task is written once, in the one format, with the task label
// and its size label, and answers its ref.
func TestWriteOpensTheTask(t *testing.T) {
	t.Parallel()
	w, st, h := newWriter()
	ref, err := w.Write(context.Background(), "acme/app", "s-plan1", goodTask())
	if err != nil || ref != "#1" {
		t.Fatalf("Write = %q, %v", ref, err)
	}
	is := h.issues[0]
	if is.title != "Show the merge queue" || !slices.Equal(is.labels, []string{"agent-ready", "agent-strong"}) {
		t.Fatalf("issue = %+v", is)
	}
	want := "People can't see what waits to merge.\n\nDone when:\n- [ ] The queue shows on Today\n- [ ] The user docs are updated\n\n" +
		"How to check: go test ./internal/queue\n\nAfter: #12, ENG-4\nPaths: internal/queue/queue.go, internal/queue/show.go (new)\n" +
		"Design: docs/design/app/README.md (Today)\nHome: Today › Queue\n"
	if is.body != want {
		t.Fatalf("body:\n%s\nwant:\n%s", is.body, want)
	}
	// What the writer wrote, the reader reads back the same.
	got := taskform.Read(is.body)
	if !slices.Equal(got.PathNames(), []string{"internal/queue/queue.go", "internal/queue/show.go"}) || !got.IsNew("internal/queue/show.go") || len(got.DoneWhen) != 2 {
		t.Fatalf("read back = %+v", got)
	}
	if r := st.Rows()[0]; r.Ref != "#1" || r.Key != route.TextKey(is.body) || r.Start != "s-plan1" {
		t.Fatalf("row = %+v", r)
	}
	for tier, labels := range map[string][]string{"": {"agent-ready"}, "standard": {"agent-ready"}, "light": {"agent-ready", "agent-light"}} {
		f := goodTask()
		f.Title, f.Tier = "Size "+tier, tier
		if _, err := w.Write(context.Background(), "acme/app", "s-plan1", f); err != nil {
			t.Fatal(err)
		}
		if got := h.issues[len(h.issues)-1].labels; !slices.Equal(got, labels) {
			t.Errorf("tier %q: labels %v, want %v", tier, got, labels)
		}
	}
}

// A retry writes nothing twice: the same task answers the ref written
// first, also after a crash between saving the row and saving the ref.
func TestWriteRetryWritesOnce(t *testing.T) {
	t.Parallel()
	w, st, h := newWriter()
	ctx := context.Background()
	first, err := w.Write(ctx, "acme/app", "s-plan1", goodTask())
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.Write(ctx, "acme/app", "s-plan1", goodTask())
	if err != nil || again != first || h.opens != 1 {
		t.Fatalf("retry = %q, %v; opens %d", again, err, h.opens)
	}
	// The crash: the task was opened, its ref never saved.
	f := goodTask()
	f.Title = "Another task"
	_, body, _ := f.Form()
	st.Add(route.PlannerTask{Start: "s-plan1", Role: "planner", Title: f.Title, Key: route.TextKey(body)})
	h.issues = append(h.issues, fakeIssue{f.Title, body, []string{"agent-ready", "agent-strong"}})
	ref, err := w.Write(ctx, "acme/app", "s-plan1", f)
	if err != nil || ref != "#2" || h.opens != 1 {
		t.Fatalf("after the crash = %q, %v; opens %d", ref, err, h.opens)
	}
	if st.Rows()[len(st.Rows())-1].Ref != "#2" {
		t.Fatalf("the ref wasn't saved: %+v", st.Rows())
	}
}

// The same title with other fields is refused and names the task that
// exists; a sixth task for one start is refused; a start that isn't a
// planner's is refused. None of them opens anything.
func TestWriteRefusesTakenLimitAndStart(t *testing.T) {
	t.Parallel()
	w, _, h := newWriter()
	ctx := context.Background()
	if _, err := w.Write(ctx, "acme/app", "s-plan1", goodTask()); err != nil {
		t.Fatal(err)
	}
	other := goodTask()
	other.What = "Something else."
	_, err := w.Write(ctx, "acme/app", "s-plan1", other)
	if rf := refusalOf(t, err); rf.Code != CodeTaken || !strings.Contains(rf.Msg, "#1") {
		t.Fatalf("taken = %+v", rf)
	}
	for i := 2; i <= 5; i++ {
		f := goodTask()
		f.Title = "Task " + strconv.Itoa(i)
		if _, err := w.Write(ctx, "acme/app", "s-plan1", f); err != nil {
			t.Fatal(err)
		}
	}
	sixth := goodTask()
	sixth.Title = "Task 6"
	_, err = w.Write(ctx, "acme/app", "s-plan1", sixth)
	if rf := refusalOf(t, err); rf.Code != CodeLimit || !strings.Contains(rf.Msg, "(5)") {
		t.Fatalf("limit = %+v", rf)
	}
	_, err = w.Write(ctx, "acme/app", "s-build1", sixth)
	if rf := refusalOf(t, err); rf.Code != CodeNotPlanner {
		t.Fatalf("not a planner = %+v", rf)
	}
	if h.opens != 5 {
		t.Fatalf("opens = %d, want 5", h.opens)
	}
}

// No Done when, an unreadable Paths entry, a Done when that holds another
// part, an unknown After ref and an unknown tier: nothing is saved or
// written, and the answer says how to fix each.
func TestWriteRefusesBadFields(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*Fields)
		want   []string
	}{
		"no done when":        {func(f *Fields) { f.DoneWhen = " " }, []string{"Done when: it has no results", "List at least one result"}},
		"unreadable path":     {func(f *Fields) { f.Paths = []string{"internal/a b.go"} }, []string{`Paths: "internal/a b.go" would not read back the same`}},
		"paths in done when":  {func(f *Fields) { f.DoneWhen = "- [ ] It works\n\nPaths: x.go" }, []string{"Done when: a line starts another part of the task"}},
		"two problems":        {func(f *Fields) { f.DoneWhen, f.What = "", "" }, []string{"What: it is empty", "Done when: it has no results"}},
		"unknown issue ref":   {func(f *Fields) { f.After = []string{"#99", "LIN-3"} }, []string{"After names #99, LIN-3", "leave it out"}},
		"unknown tier":        {func(f *Fields) { f.Tier = "huge" }, []string{`tier is "huge"`, "light, standard or strong"}},
		"label line in what":  {func(f *Fields) { f.What = "After: #12 is merged." }, []string{"What, line 1"}},
		"label in extra line": {func(f *Fields) { f.Lines = []string{"Paths: x.go"} }, []string{"Extra line"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, st, h := newWriter()
			f := goodTask()
			c.change(&f)
			_, err := w.Write(context.Background(), "acme/app", "s-plan1", f)
			rf := refusalOf(t, err)
			if rf.Code != CodeInvalid {
				t.Fatalf("code = %q (%s)", rf.Code, rf.Msg)
			}
			for _, want := range c.want {
				if !strings.Contains(rf.Msg, want) {
					t.Errorf("message doesn't say %q:\n%s", want, rf.Msg)
				}
			}
			if st.Saves() != 0 || h.opens != 0 {
				t.Fatalf("saved %d, opened %d", st.Saves(), h.opens)
			}
		})
	}
}

// When Mergepace can't write (no task label, no size label, the place
// refuses, nothing set up), the planner gets the reason and nothing goes
// to another place.
func TestWriteCantWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		change func(*Writer, *fakeHost)
		code   string
		want   string
	}{
		"no task label":   {func(w *Writer, _ *fakeHost) { w.Labels.Task = "" }, CodeCantWrite, "no task label"},
		"no strong label": {func(w *Writer, _ *fakeHost) { w.Labels.Strong = "" }, CodeCantWrite, "no strong label"},
		"not allowed":     {func(_ *Writer, h *fakeHost) { h.openErr = route.ErrNotAllowed }, CodeCantWrite, "isn't allowed to open tasks in the issue list"},
		"issues off":      {func(_ *Writer, h *fakeHost) { h.openErr = route.ErrIssuesOff }, CodeCantWrite, "the issue list is turned off"},
		"label dropped":   {func(_ *Writer, h *fakeHost) { h.openErr = droppedErr{} }, CodeCantWrite, `without the label "agent-strong"`},
		"host down":       {func(_ *Writer, h *fakeHost) { h.openErr = errors.New("connection reset") }, CodeUnavailable, "Send the same task again"},
		"no host":         {func(w *Writer, _ *fakeHost) { w.Host = nil }, CodeCantWrite, "Don't open the task another way"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _, h := newWriter()
			c.change(&w, h)
			_, err := w.Write(ctx, "acme/app", "s-plan1", goodTask())
			rf := refusalOf(t, err)
			if rf.Code != c.code || !strings.Contains(rf.Msg, c.want) {
				t.Fatalf("refusal = %+v, want %s saying %q", rf, c.code, c.want)
			}
			if strings.Contains(rf.Msg, "connection reset") {
				t.Fatal("the place's own error reached the planner")
			}
			if len(h.issues) != 0 {
				t.Fatalf("written: %+v", h.issues)
			}
		})
	}
}

type droppedErr struct{}

func (droppedErr) Error() string        { return "opened #1 without agent-strong" }
func (droppedErr) DroppedLabel() string { return "agent-strong" }
