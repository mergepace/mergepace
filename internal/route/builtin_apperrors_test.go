package route

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/apperrors"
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
		if tc.held && h.waits != "a person to start it" {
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
	if len(refs) != 2 || !(refs[0] == "err-aaa" && refs[1] == "err-bbb" || refs[0] == "err-bbb" && refs[1] == "err-aaa") {
		t.Errorf("read %v with the list off, want err-aaa and err-bbb", refs)
	}
}
