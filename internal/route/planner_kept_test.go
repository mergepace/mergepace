package route

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// keptAsked is a task source whose AskedSince counts its reads.
type keptAsked struct {
	TaskSource
	mu sync.Mutex
	n  int
}

func (k *keptAsked) Name() string { return "kept" }

func (k *keptAsked) AskedSince(context.Context, string, string) ([]Question, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.n++
	return []Question{{Ref: "#9", At: questionBase}}, nil
}

func (k *keptAsked) reads() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.n
}

// AskedSinceKept answers from the last read only: cold, it says it can't
// tell and reads nothing; after a read it gives that answer, also once it
// is stale, still reading nothing.
func TestAskedSinceKeptReadsNothing(t *testing.T) {
	t.Parallel()
	src := &keptAsked{}
	now := questionBase
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{src}, Now: func() time.Time { return now }}}
	if list, unread := q.AskedSinceKept("acme/app"); list != nil || !unread || src.reads() != 0 {
		t.Fatalf("cold: %+v, unread %v, %d reads; want nothing read, can't tell", list, unread, src.reads())
	}
	if list, _ := q.AskedSince(context.Background(), "acme/app"); len(list) != 1 || src.reads() != 1 {
		t.Fatalf("read: %+v, %d reads", list, src.reads())
	}
	now = now.Add(10 * questionsFor) // stale
	if list, unread := q.AskedSinceKept("ACME/app"); len(list) != 1 || list[0].Ref != "#9" || unread || src.reads() != 1 {
		t.Fatalf("stale: %+v, unread %v, %d reads; want the kept answer, nothing read", list, unread, src.reads())
	}
}

// A kept answer stays however old it is (#284): a question still open on
// a quiet repository is never dropped by the clock.
func TestAskedSinceKeptHasNoAgeCap(t *testing.T) {
	t.Parallel()
	src := &keptAsked{}
	now := questionBase
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{src}, Now: func() time.Time { return now }}}
	q.AskedSince(context.Background(), "acme/app")
	now = questionBase.Add(48 * time.Hour)
	if list, unread := q.AskedSinceKept("acme/app"); len(list) != 1 || unread || src.reads() != 1 {
		t.Fatalf("two days on: %+v, unread %v, %d reads; want the kept answer, nothing read", list, unread, src.reads())
	}
}

// failingAsked answers its first read, then fails.
type failingAsked struct{ keptAsked }

func (f *failingAsked) AskedSince(ctx context.Context, repo, label string) ([]Question, error) {
	list, _ := f.keptAsked.AskedSince(ctx, repo, label)
	if f.reads() > 1 {
		return nil, errors.New("unavailable")
	}
	return list, nil
}

// A failed read of the questions waiting for an answer keeps the last
// list (marked unread), so one failed refresh drops no question.
func TestAskedFailedReadKeepsTheList(t *testing.T) {
	t.Parallel()
	src := &failingAsked{}
	now := questionBase
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{src}, Now: func() time.Time { return now }}}
	q.AskedSince(context.Background(), "acme/app")
	if list, unread := q.RefreshAsked(context.Background(), "acme/app"); len(list) != 1 || !unread || src.reads() != 2 {
		t.Fatalf("failed refresh: %+v, unread %v, %d reads; want the last list, unread", list, unread, src.reads())
	}
	if list, unread := q.AskedSinceKept("acme/app"); len(list) != 1 || list[0].Ref != "#9" || !unread {
		t.Fatalf("kept after the failure: %+v, unread %v", list, unread)
	}
}

// AskedDue: cold, or a minute old, it is due; just read, it isn't.
func TestAskedDue(t *testing.T) {
	t.Parallel()
	src := &keptAsked{}
	now := questionBase
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{src}, Now: func() time.Time { return now }}}
	if !q.AskedDue("acme/app") {
		t.Fatal("cold: want due")
	}
	q.AskedSince(context.Background(), "acme/app")
	if q.AskedDue("acme/app") {
		t.Fatal("just read: want not due")
	}
	now = now.Add(questionsFor)
	if !q.AskedDue("acme/app") || src.reads() != 1 {
		t.Fatalf("a minute on: want due, nothing read (%d reads)", src.reads())
	}
}

// RefreshAsked reads again at once, even within questionsFor of the last
// read, and an ordinary AskedSince after it uses that new answer.
func TestRefreshAskedReadsWithinTheMinute(t *testing.T) {
	t.Parallel()
	src := &keptAsked{}
	now := questionBase
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{src}, Now: func() time.Time { return now }}}
	q.AskedSince(context.Background(), "acme/app")
	now = now.Add(questionsFor / 2)
	if list, unread := q.RefreshAsked(context.Background(), "acme/app"); len(list) != 1 || unread || src.reads() != 2 {
		t.Fatalf("refresh: %+v, unread %v, %d reads; want a second read", list, unread, src.reads())
	}
	if _, _ = q.AskedSince(context.Background(), "acme/app"); src.reads() != 2 {
		t.Fatalf("%d reads after the refresh; want the refreshed answer kept", src.reads())
	}
	now = now.Add(time.Hour) // the refresh's answer is kept
	if list, unread := q.AskedSinceKept("acme/app"); len(list) != 1 || unread {
		t.Fatalf("kept after the refresh: %+v, unread %v", list, unread)
	}
}

// namedAsked is a task source of its own name whose AskedSince answers
// refs, or fails while fail is set.
type namedAsked struct {
	TaskSource
	name string
	mu   sync.Mutex
	refs []string
	fail bool
}

func (n *namedAsked) Name() string { return n.name }

func (n *namedAsked) set(fail bool, refs ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fail, n.refs = fail, refs
}

func (n *namedAsked) AskedSince(context.Context, string, string) ([]Question, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail {
		return nil, errors.New("unavailable")
	}
	var out []Question
	for _, ref := range n.refs {
		out = append(out, Question{Ref: ref, At: questionBase})
	}
	return out, nil
}

// With several task sources, one that fails keeps its own last answer,
// and the others' fresh answers count (#297): never the whole last list.
// A source never read adds nothing, and the answer is unread either way.
func TestAskedFailedSourceKeepsOnlyItsOwnList(t *testing.T) {
	t.Parallel()
	gh := &namedAsked{name: "github", refs: []string{"#9"}}
	lin := &namedAsked{name: "linear", refs: []string{"LIN-1"}}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	r := &Router{Config: cfg, TaskSources: []TaskSource{gh, lin}, Now: func() time.Time { return questionBase }}
	q := &Questions{Router: r}
	refsOf := func(list []Question) map[string]bool {
		m := map[string]bool{}
		for _, x := range list {
			m[x.Ref] = true
		}
		return m
	}
	if list, unread := q.AskedSince(context.Background(), "acme/app"); unread || len(list) != 2 {
		t.Fatalf("first read: %+v, unread %v", list, unread)
	}
	gh.set(true)
	lin.set(false, "LIN-2") // LIN-1 answered, LIN-2 asked
	list, unread := q.RefreshAsked(context.Background(), "acme/app")
	if got := refsOf(list); !unread || len(got) != 2 || !got["#9"] || !got["LIN-2"] {
		t.Fatalf("github failing: %+v, unread %v; want #9 kept from github and LIN-2 fresh from linear", list, unread)
	}
	// Still failing: github's kept answer carries on, linear's follows it.
	lin.set(false)
	list, unread = q.RefreshAsked(context.Background(), "acme/app")
	if got := refsOf(list); !unread || len(got) != 1 || !got["#9"] {
		t.Fatalf("github still failing: %+v, unread %v; want only #9", list, unread)
	}
	// A new source that never answered keeps nothing of another's.
	jira := &namedAsked{name: "jira", fail: true}
	r.TaskSources = append(r.TaskSources, jira)
	gh.set(false, "#10")
	list, unread = q.RefreshAsked(context.Background(), "acme/app")
	if got := refsOf(list); !unread || len(got) != 1 || !got["#10"] {
		t.Fatalf("jira never read: %+v, unread %v; want #10 only, unread", list, unread)
	}
}

// A source is known by its kind and name, never its place (#297): with
// two sources of one kind, the first turned off and the second failing,
// the second keeps its own last questions and never the first's.
func TestAskedFailedSourceKeepsNoOtherSourcesList(t *testing.T) {
	t.Parallel()
	gh := &namedAsked{name: "github", refs: []string{"#9"}}
	lin := &namedAsked{name: "linear", refs: []string{"LIN-1"}}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	r := &Router{Config: cfg, TaskSources: []TaskSource{gh, lin}, Now: func() time.Time { return questionBase }}
	q := &Questions{Router: r}
	q.AskedSince(context.Background(), "acme/app")
	r.TaskSources = []TaskSource{lin} // github removed
	lin.set(true)
	list, unread := q.RefreshAsked(context.Background(), "acme/app")
	if !unread || len(list) != 1 || list[0].Ref != "LIN-1" {
		t.Fatalf("github removed, linear failing: %+v, unread %v; want only linear's own LIN-1", list, unread)
	}
}

// Two sources that can't be told apart (one kind, one name) never fall
// back on a kept answer: a failing one adds nothing (fail closed).
func TestAskedSourcesOfOneKeyKeepNothing(t *testing.T) {
	t.Parallel()
	a := &namedAsked{name: "tracker", refs: []string{"T-1"}}
	b := &namedAsked{name: "tracker", refs: []string{"T-2"}}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{a, b}, Now: func() time.Time { return questionBase }}}
	if list, _ := q.AskedSince(context.Background(), "acme/app"); len(list) != 2 {
		t.Fatalf("first read: %+v", list)
	}
	a.set(true)
	list, unread := q.RefreshAsked(context.Background(), "acme/app")
	if !unread || len(list) != 1 || list[0].Ref != "T-2" {
		t.Fatalf("one of two alike failing: %+v, unread %v; want T-2 only, unread", list, unread)
	}
}
