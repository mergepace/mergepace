package github

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// A push that changes no workflow file keeps the saved answer for the new
// head with no read; one that does, or that starts from a commit nobody
// read, leaves the new head NotRead.
func TestWorkflowEventsCarry(t *testing.T) {
	t.Parallel()
	const ci = ".github/workflows/ci.yml"
	for _, c := range []struct {
		name, before string
		files        []string
		want         setupcheck.Check
	}{
		{"no workflow file", "c1", []string{"main.go", ".github/CODEOWNERS"}, setupcheck.Yes},
		{"a workflow file", "c1", []string{"main.go", ci}, setupcheck.NotRead},
		{"from a commit not read", "c0", []string{"main.go"}, setupcheck.NotRead},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := &workflowHost{files: map[string]string{"c1:" + ci: "on: [merge_group]\n"}}
			head := treeAt("c1", ci)
			db := &memEvents{}
			w := h.events(t, db, &head)
			if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.Yes {
				t.Fatalf("first check: %v %v", got, err)
			}
			head = treeAt("c2", ci)
			w.Carry(ctx, "acme/app", queueEvent, c.before, "c2", c.files)
			if got := w.Known(ctx, "acme/app", queueEvent); got != c.want {
				t.Errorf("known after the push: %v, want %v", got, c.want)
			}
			// Another copy finds the same in the database.
			if got := h.events(t, db, &head).Known(ctx, "acme/app", queueEvent); got != c.want {
				t.Errorf("known on another copy: %v, want %v", got, c.want)
			}
			if h.count() != 1 {
				t.Errorf("%d reads, want only the first check's", h.count())
			}
		})
	}
}

// Ensure starts one check in the background, and another only a minute
// later, so a read that keeps failing isn't tried on every ask.
func TestWorkflowEventsEnsure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		tries := 0
		w := &WorkflowEvents{Tree: func(ctx context.Context, _ string) (*codehost.Tree, bool) {
			if ctx.Err() != nil {
				t.Error("the read stopped with its caller")
			}
			tries++
			return nil, false
		}}
		cancel() // the caller is gone before the read starts
		for range 3 {
			w.Ensure(ctx, "acme/app", queueEvent)
			synctest.Wait()
		}
		if tries != 1 {
			t.Fatalf("%d reads at once, want 1", tries)
		}
		time.Sleep(workflowEventRetry)
		w.Ensure(ctx, "Acme/App", queueEvent)
		synctest.Wait()
		if tries != 2 {
			t.Fatalf("%d reads after a minute, want 2", tries)
		}
	})
}

// A repository with more files than Mergepace keeps still has its workflow
// files listed (the shallower files are kept first), so whether CI runs is
// known; when the cut may have dropped one, it isn't.
func TestWorkflowEventsLargeRepository(t *testing.T) {
	t.Parallel()
	const ci = ".github/workflows/ci.yml"
	many := func(pattern string) []string {
		files := []string{ci}
		for i := range codehost.MaxTreeEntries + 10 {
			files = append(files, fmt.Sprintf(pattern, i))
		}
		return files
	}
	for _, c := range []struct {
		name, pattern string
		want          setupcheck.Check
		reads         int
	}{
		{"deeper files cut", "a/b/c/f%05d.go", setupcheck.Yes, 1},
		{"files as shallow as workflows cut", "a/b/f%05d.go", setupcheck.NotRead, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := &workflowHost{files: map[string]string{"c1:" + ci: "on: [merge_group]\n"}}
			head := treeAt("c1", many(c.pattern)...)
			w := h.events(t, nil, &head)
			if got, err := w.Check(context.Background(), "acme/app", queueEvent); err != nil || got != c.want || h.count() != c.reads {
				t.Errorf("got %v %v, %d reads; want %v, %d", got, err, h.count(), c.want, c.reads)
			}
		})
	}
}
