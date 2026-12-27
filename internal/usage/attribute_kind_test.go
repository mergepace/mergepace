package usage_test

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/usage"
)

// A run that approved for one kind (#1535) reads as one that approved: it
// did something, it is done, and it is linked to its pull request. A visit
// that only approved is a reviewer's.
func TestAttributeKindApproval(t *testing.T) {
	t.Parallel()
	for _, a := range []struct{ name, kind, detail string }{
		{"general", events.Approved, "abcdef123456"},
		{"one kind", events.KindApproved, "abcdef123456 Database"},
	} {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			runs := usage.Attribute(
				[]usage.Start{start("s-bbbb02", "reviewer", "sent")},
				[]events.Event{
					ev(3, a.kind, "octo/db-s-bbbb02", "", 7, a.detail),
					ev(30, a.kind, "octo/visitor", "", 8, a.detail),
				}, nil, at(24*60))
			if len(runs) != 2 {
				t.Fatalf("got %d runs, want the start and the visit: %+v", len(runs), runs)
			}
			for i, want := range []struct {
				agent string
				pr    int
			}{{"octo/db", 7}, {"octo/visitor", 8}} {
				r := runs[i]
				if r.Agent != want.agent || r.Role != usage.RoleReviewer || !r.DidSomething || r.Silent || r.End != "done" || !slices.Equal(r.PRs, []int{want.pr}) {
					t.Errorf("run %d = %+v, want %s's reviewer run of #%d, done", i, r, want.agent, want.pr)
				}
			}
		})
	}
}
