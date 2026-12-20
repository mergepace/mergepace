package route

import (
	"context"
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
