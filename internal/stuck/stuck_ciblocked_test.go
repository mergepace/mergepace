package stuck

import (
	"strings"
	"testing"
	"time"
)

func TestCIBlockedItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	since := now.Add(-50 * time.Minute)
	f := Facts{Now: now, Repo: "acme/app", Blocked: []RunnerBlock{
		{Labels: []string{"self-hosted", "gpu"}, Jobs: 4, Since: since},
		{Labels: nil, Jobs: 5, Since: since},                                  // no labels: can't be named
		{Labels: []string{"arm"}, Jobs: 3, Since: now.Add(-10 * time.Minute)}, // not long enough
	}}
	var got []Item
	for _, it := range Find(f) {
		if it.Kind == CIBlocked {
			got = append(got, it)
		}
	}
	if len(got) != 1 {
		t.Fatalf("want one ci_blocked item, got %v", got)
	}
	it := got[0]
	for _, want := range []string{"4 jobs", `"self-hosted, gpu"`, "50 min"} {
		if !strings.Contains(it.Why, want) {
			t.Errorf("Why %q lacks %q", it.Why, want)
		}
	}
	if !strings.Contains(it.Fix, "Start a machine") || !strings.Contains(it.Fix, "change the job's label") || !it.Since.Equal(since) {
		t.Errorf("item = %+v", it)
	}
	// It goes away when nothing is blocked any more.
	f.Blocked = nil
	for _, it := range Find(f) {
		if it.Kind == CIBlocked {
			t.Fatalf("still listed: %+v", it)
		}
	}
}
