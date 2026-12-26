package settings

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// An edit that changes the merge rules in place (no new pointer) is saved:
// before keeps the old rules, so the change is seen.
func TestUpdateSavesMergeEditedInPlace(t *testing.T) {
	t.Parallel()
	s := &Store{Base: config.Default()}
	pol := config.Default().Merge
	pol.Reviewers = []string{"a[bot]"}
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.Merge = &pol; st.MergeFollows = boolPtr(false) }); err != nil {
		t.Fatal(err)
	}
	n := 0
	s.Changed = func() { n++ }
	if _, _, err := s.Update("acme/app", func(st *Settings) {
		st.Merge.Reviewers[0] = "b[bot]"
		st.Merge.MaxPerHour = 3
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("in-place edit saved %d times, want once", n)
	}
	got := s.For("acme/app").Merge
	if got == nil || got.MaxPerHour != 3 || got.Reviewers[0] != "b[bot]" {
		t.Fatalf("in-place edit not saved: %+v", got)
	}
	// An edit that changes nothing saves nothing.
	n = 0
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.Merge.MaxPerHour = 3 }); err != nil || n != 0 {
		t.Fatalf("no-op edit saved: %v, %d", err, n)
	}
}
