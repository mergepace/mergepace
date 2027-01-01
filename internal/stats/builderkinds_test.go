package stats

import (
	"reflect"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// A merge counts for a kind when one of its patterns matches a changed
// file; since when its work started at or after the kind was on; before
// otherwise, and every one while that time is unknown. No patterns: nothing.
func TestCountBuilderKinds(t *testing.T) {
	t.Parallel()
	on := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	merges := []BuilderMerge{
		{PR: 1, Files: []string{"db/1.sql"}, Started: on.Add(-time.Hour), SentBack: true},
		{PR: 2, Files: []string{"main.go", "/db/2.sql"}, Started: on},
		{PR: 3, Files: []string{"db/3.sql"}, Started: on.Add(time.Hour), SentBack: true},
		{PR: 4, Files: []string{"main.go"}, Started: on.Add(time.Hour), SentBack: true},
		{PR: 5},
	}
	got := CountBuilderKinds([]BuilderKind{
		{Name: " Database ", Files: []string{"**/*.sql"}, OnSince: on},
		{Name: "Not yet known", Files: []string{"**/*.sql"}},
		{Name: "Labels only"},
	}, merges)
	want := map[string]BuilderKindResult{
		"database":      {Before: BuilderSide{1, 1}, Since: BuilderSide{2, 1}, Known: true},
		"not yet known": {Before: BuilderSide{3, 2}},
		"labels only":   {},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %+v, want %+v", k, got[k], w)
		}
	}
	if (BuilderSide{Tasks: BuilderKindEnough - 1}).Enough() || !(BuilderSide{Tasks: BuilderKindEnough}).Enough() {
		t.Errorf("enough is %d tasks on a side", BuilderKindEnough)
	}
}

// The kinds in force as counted: their time on, only while on for builders.
func TestBuilderKindsOf(t *testing.T) {
	t.Parallel()
	on := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	got := BuilderKindsOf([]reviewkinds.Kind{
		{Name: "Database", Files: []string{"**/*.sql"}, Builders: &reviewkinds.Builders{On: true, OnSince: on}},
		{Name: "Off", Files: []string{"a"}, Builders: &reviewkinds.Builders{OnSince: on}},
		{Name: "Reviewers only", Labels: []string{"db"}},
	})
	want := []BuilderKind{{Name: "Database", Files: []string{"**/*.sql"}, OnSince: on}, {Name: "Off", Files: []string{"a"}}, {Name: "Reviewers only"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
