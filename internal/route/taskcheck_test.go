package route

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

// Each queued task carries what taskcheck needs, from the list the router
// already read: no extra read of the git host (#5177).
func TestQueuedTasksCarryWhatTaskcheckNeeds(t *testing.T) {
	t.Parallel()
	body := "Paths: b/**, c/new.go (new)\nAfter: #31\n\n## Done when\n- [ ] it works\n"
	sf := &stateFake{fake: &fake{
		issues: []github.Issue{{Number: 20, Title: "Task", Body: body}},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}, states: map[int]string{31: "closed"}}
	r := newRouter(t, sf.fake)
	r.Src = sf
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	reads := sf.reads
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if sf.reads != reads {
		t.Fatalf("a second queue read %d more issue states", sf.reads-reads)
	}
	if len(q.Tasks) != 1 {
		t.Fatalf("queue = %+v", q.Tasks)
	}
	c := q.Tasks[0].Check
	if c.Body != body || !reflect.DeepEqual(c.After, []int{31}) || !reflect.DeepEqual(c.Paths, []string{"b/**", "c/new.go"}) {
		t.Fatalf("Check = %+v", c)
	}
	// Check finds the "(new)" mark in the body: no problem for c/new.go.
	for _, p := range taskcheck.Check(c, func(int) bool { return true }, []string{"b/x.go"}) {
		t.Errorf("unexpected problem: %+v", p)
	}
}

func TestCutCheckText(t *testing.T) {
	t.Parallel()
	if got := CutCheckText("short"); got != "short" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("é", MaxCheckText) // two bytes each
	got := CutCheckText(long)
	if len(got) > MaxCheckText || len(got) < MaxCheckText-1 || !strings.HasPrefix(long, got) {
		t.Fatalf("cut to %d bytes", len(got))
	}
	if len(CutCheckText(strings.Repeat("a", MaxCheckText+5))) != MaxCheckText {
		t.Fatal("not cut")
	}
	if MaxCheckText <= taskcheck.LongBody {
		t.Fatal("a long text must still read as long")
	}
}

// A task from a source that fills CheckText, or from Mergepace's own list
// with only a DoneWhen, passes the Done when check; one with neither does not (#594).
func TestCheckTaskText(t *testing.T) {
	t.Parallel()
	noDone := func(tk Task) bool {
		for _, p := range taskcheck.Check(CheckTask(tk), func(int) bool { return true }, nil) {
			if p.Kind == taskcheck.NoDoneWhen {
				return true
			}
		}
		return false
	}
	paths := []string{"a/new.go"}
	if noDone(Task{Paths: paths, CheckText: "Paths: a/new.go (new)\n\nDone when:\n- [ ] it works\n"}) {
		t.Error("a task with CheckText and a Done when list is told it has none")
	}
	if !noDone(Task{Paths: paths, CheckText: "Paths: a/new.go (new)\n\nJust words."}) {
		t.Error("a task with text and no Done when is not told so")
	}
	if noDone(Task{Paths: paths, DoneWhen: "it works\nand is fast"}) {
		t.Error("a task on Mergepace's own list with a done-when is told it has none")
	}
	if !noDone(Task{Paths: paths}) {
		t.Error("a task with no text and no done-when is not told so")
	}
	if got := CheckTask(Task{CheckText: "x", DoneWhen: "y"}).Body; got != "x" {
		t.Errorf("CheckText should win over DoneWhen, got %q", got)
	}
	b, _ := json.Marshal(Task{Ref: "a", CheckText: "secret text"})
	if strings.Contains(string(b), "secret text") {
		t.Error("CheckText is in the JSON")
	}
}

// A task's check result for task_seen: passed, failed, or unknown when a
// part of the check couldn't run. It reads no code host after the list and
// the tree are cached.
func TestCachedTaskChecks(t *testing.T) {
	t.Parallel()
	done := "\n\n## Done when\n- [ ] it works\n"
	f := baseFake()
	f.issues = []github.Issue{
		{Number: 10, Title: "Good", Body: "Paths: api/x.go" + done},
		{Number: 11, Title: "No checklist", Body: "Paths: api/x.go"},
		{Number: 12, Title: "After a task not listed", Body: "Paths: api/x.go\nAfter: #99" + done},
		{Number: 13, Title: "After a listed task", Body: "Paths: api/x.go\nAfter: #10" + done},
		{Number: 14, Title: "Warning only", Body: "Paths: api/missing.go" + done},
	}
	r, l := listedRouter(t, f, "api/x.go")
	if _, ok := r.CachedTaskChecks("acme/app"); ok {
		t.Fatal("answered with no list cached")
	}
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	reads := l.trees + l.heads
	got, ok := r.CachedTaskChecks("acme/app")
	if !ok {
		t.Fatal("no answer with a list cached")
	}
	want := map[string]string{"#10": CheckPassed, "#11": CheckFailed, "#12": CheckUnknown, "#13": CheckPassed, "#14": CheckPassed}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("checks = %v, want %v", got, want)
	}
	if l.trees+l.heads != reads {
		t.Fatal("the check read the code host")
	}
}

// With no saved file list the Paths part can't run: not known, never passed;
// a problem that doesn't need the list still fails.
func TestCachedTaskChecksNoFileList(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{
		{Number: 10, Title: "Good", Body: "Paths: api/x.go\n\n## Done when\n- [ ] it works\n"},
		{Number: 11, Title: "No paths", Body: "Done\n\n## Done when\n- [ ] it works\n"},
	}
	r := newRouter(t, f) // its source lists no files
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	got, _ := r.CachedTaskChecks("acme/app")
	if got["#10"] != CheckUnknown || got["#11"] != CheckFailed {
		t.Fatalf("checks = %v, want #10 unknown and #11 failed", got)
	}
}
