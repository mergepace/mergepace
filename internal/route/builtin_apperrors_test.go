package route

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/store"
)

// A task made from an error under "ask" waits for a person; one made under
// "fix" is free like any other task.
func TestBuiltinAskTaskWaitsForAPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		by   string
		held bool
	}{
		{apperrors.AskBy, true},
		{apperrors.FixBy, false},
		{ErrorAgainBy, true},
		{"api", false},
	} {
		m := &memTasks{}
		b, _, _ := newBuiltin(m)
		if _, err := b.Put(context.Background(), "acme/app", tc.by, TaskInput{Ref: "err-abc", Title: "Fix the error"}); err != nil {
			t.Fatal(err)
		}
		tasks, err := b.Tasks(context.Background(), "acme/app")
		if err != nil || len(tasks) != 1 {
			t.Fatalf("tasks %v, err %v", tasks, err)
		}
		c := &holdCtx{r: &Router{}, snap: &snapshot{}}
		h := c.holdOf(tasks[0])
		if got := h.class != 0; got != tc.held {
			t.Errorf("by %q: held %v (%q), want %v", tc.by, got, h.waits, tc.held)
		}
		want := "a person to start it"
		if tc.by == ErrorAgainBy {
			want = ErrorAgainWaits
		}
		if tc.held && h.waits != want {
			t.Errorf("by %q: waits for %q", tc.by, h.waits)
		}
	}
}

// Where the own list is off for people's tasks, the tasks Mergepace makes
// from errors are still read, and a person's task that only has such a ref
// is not.
func TestBuiltinOffStillReadsErrorTasks(t *testing.T) {
	t.Parallel()
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	ctx := context.Background()
	for _, p := range []struct{ by, ref string }{
		{apperrors.FixBy, "err-aaa"},
		{apperrors.AskBy, "err-bbb"},
		{ErrorAgainBy, "err-ddd"},
		{"api", "err-ccc"},        // a person's, with the ref's form
		{apperrors.FixBy, "mp-1"}, // not the form
		{"api", "mp-2"},
	} {
		if _, err := b.Put(ctx, "acme/app", p.by, TaskInput{Ref: p.ref, Title: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repoFilesOnly{b}.Tasks(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, tk := range got {
		refs = append(refs, tk.Ref)
	}
	if len(refs) != 3 || !slices.Contains(refs, "err-aaa") || !slices.Contains(refs, "err-bbb") || !slices.Contains(refs, "err-ddd") {
		t.Errorf("read %v with the list off, want err-aaa, err-bbb and err-ddd", refs)
	}
}

// passTasks is memTasks that can pass a task, as the database does.
type passTasks struct{ *memTasks }

func (p passTasks) PassOwnTask(_ context.Context, repo, ref, from, by string, now time.Time) (store.OwnTask, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.tasks[p.key(repo, ref)]
	if !ok || t.State != store.OwnTaskOpen || t.By != from {
		return t, false, nil
	}
	t.By, t.Changed = by, now
	p.tasks[p.key(repo, ref)] = t
	return t, true, nil
}

// After its second fix an error's task opens again for a person: it waits,
// and only Start (a person's press) hands it out, once. A task that isn't
// one (made under ask, or a person's) isn't started by it.
func TestBuiltinErrorAgainWaitsForStart(t *testing.T) {
	t.Parallel()
	m := &memTasks{}
	b, inv, _ := newBuiltin(m)
	b.Store = passTasks{m}
	ctx := context.Background()
	for _, p := range []struct{ by, ref string }{{apperrors.FixBy, "err-aaa"}, {apperrors.AskBy, "err-bbb"}} {
		if _, err := b.Put(ctx, "acme/app", p.by, TaskInput{Ref: p.ref, Title: "Fix the error"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Done(ctx, "acme/app", "err-aaa"); err != nil {
		t.Fatal(err)
	}
	if err := b.ReopenForPerson(ctx, "acme/app", "err-aaa", "Opened again"); err != nil {
		t.Fatal(err)
	}
	held := func(ref string) string {
		t.Helper()
		tasks, err := b.Tasks(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		for _, tk := range tasks {
			if tk.Ref == ref {
				return (&holdCtx{r: &Router{}, snap: &snapshot{}}).holdOf(tk).waits
			}
		}
		return "gone"
	}
	if w := held("err-aaa"); w != ErrorAgainWaits {
		t.Fatalf("reopened for a person: waits for %q", w)
	}
	if ok, err := b.Start(ctx, "acme/app", "err-bbb", "octo"); err != nil || ok {
		t.Fatalf("started a task made under ask: %v %v", ok, err)
	}
	if ok, err := b.Start(ctx, "acme/app", "err-aaa", ""); err != nil || ok {
		t.Fatalf("started with no one: %v %v", ok, err)
	}
	before := len(*inv)
	if ok, err := b.Start(ctx, "acme/app", "err-aaa", "octo"); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	if w := held("err-aaa"); w != "" {
		t.Fatalf("after start: waits for %q", w)
	}
	if ok, _ := b.Start(ctx, "acme/app", "err-aaa", "hubot"); ok {
		t.Fatal("started twice")
	}
	if got, _, _ := b.Task(ctx, "acme/app", "err-aaa"); got.By != apperrors.FixBy {
		t.Fatalf("by %q after start", got.By)
	}
	if n := len(*inv) - before; n != 1 {
		t.Fatalf("the list was dropped %d times for one start", n)
	}
	// A store that can't pass a task starts nothing.
	plain, _, _ := newBuiltin(m)
	if ok, err := plain.Start(ctx, "acme/app", "err-aaa", "octo"); err != nil || ok {
		t.Fatalf("store without pass: %v %v", ok, err)
	}
}
