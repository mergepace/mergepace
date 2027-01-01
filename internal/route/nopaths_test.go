package route

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// NoPathsKnown is true only for a listed task that is known to name no files:
// never one with a Paths line, one a person kept paths for, one whose Paths
// line or kept paths can't be read, or one that isn't listed.
func TestNoPathsKnown(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := baseFake()
	f.issues = append(f.issues,
		github.Issue{Number: 13, Title: "Every file", Body: "Paths: **"},
		github.Issue{Number: 14, Title: "Unreadable", Body: "Paths: a/x.go, and their files in b/**"})
	kept := &memKept{}
	r := newRouter(t, f)
	r.KeptPaths = kept
	known := func(ref string) bool {
		t.Helper()
		r.Invalidate("acme/app") // as a webhook does before each decision
		none, err := r.NoPathsKnown(ctx, "acme/app", ref)
		if err != nil {
			t.Fatal(err)
		}
		return none
	}
	for ref, want := range map[string]bool{"#10": false, "#12": true, "#13": true, "#14": false, "#99": false} {
		if got := known(ref); got != want {
			t.Errorf("%s: %v, want %v", ref, got, want)
		}
	}
	if err := r.KeepPaths(ctx, "acme/app", "#12", []string{"docs/a.md"}, "octo"); err != nil {
		t.Fatal(err)
	}
	if known("#12") {
		t.Error("#12 has kept paths")
	}
	kept.mu.Lock()
	kept.fail = true
	kept.mu.Unlock()
	if known("#13") {
		t.Error("the kept paths can't be read, so #13 may have some")
	}
	f.issuesErr = errors.New("down")
	r.Invalidate("acme/app")
	if none, err := r.NoPathsKnown(ctx, "acme/app", "#13"); none || err == nil {
		t.Errorf("the list can't be read: %v, %v", none, err)
	}
}
