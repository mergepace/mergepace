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
