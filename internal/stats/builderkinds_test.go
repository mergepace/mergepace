package stats

import (
	"reflect"
	"strings"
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

// A side under 30 tasks says "Too few to tell yet" with no percentage; a kind
// with no "before" says only what happened since; one not on says nothing.
func TestBuilderKindLine(t *testing.T) {
	t.Parallel()
	side := func(tasks, back int) BuilderSide { return BuilderSide{Tasks: tasks, SentBack: back} }
	for _, c := range []struct {
		name string
		r    BuilderKindResult
		want string
	}{
		{"both", BuilderKindResult{Known: true, Before: side(40, 6), Since: side(35, 3)}, "before it was on: 6 of 40 tasks sent back; since: 3 of 35 tasks sent back"},
		{"few since", BuilderKindResult{Known: true, Before: side(40, 6), Since: side(29, 3)}, "before it was on: 6 of 40 tasks sent back; since: Too few to tell yet"},
		{"no before", BuilderKindResult{Known: true, Since: side(30, 0)}, "0 of 30 tasks sent back since it was on"},
		{"no before, few", BuilderKindResult{Known: true, Since: side(3, 1)}, TooFew},
		{"both few", BuilderKindResult{Known: true, Before: side(4, 1), Since: side(5, 0)}, TooFew},
		{"not on", BuilderKindResult{Before: side(40, 6)}, ""},
	} {
		if got := c.r.Line(); got != c.want || strings.Contains(got, "%") {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
