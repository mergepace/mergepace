package stuck

import (
	"strings"
	"testing"
	"time"
)

func TestNoCIItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-15 * time.Hour)
	pr := func(n int, mod func(*PR)) PR {
		p := PR{Number: n, HeadPushed: old, Tests: TestsNone}
		if mod != nil {
			mod(&p)
		}
		return p
	}
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{
		pr(1, nil),
		pr(2, func(p *PR) { p.HeadPushed = now.Add(-10 * time.Minute) }),
		pr(3, func(p *PR) { p.Draft = true }),
		pr(4, func(p *PR) { p.Tests = TestsPassing }),
		pr(5, func(p *PR) { p.Conflict = old }),
		pr(6, func(p *PR) { p.MergeAllowed = true }),
		pr(7, func(p *PR) { p.NeedsNoTests = true }),
	}}
	var got []Item
	for _, it := range Find(f) {
		if it.Kind == NoCI {
			got = append(got, it)
		}
	}
	if len(got) != 1 || got[0].Ref != "PR #1" {
		t.Fatalf("want one no_ci item for PR #1, got %v", got)
	}
	if !strings.Contains(got[0].Why, "no CI on its latest commit") || !strings.Contains(got[0].Fix, "Update the branch") {
		t.Errorf("item = %+v", got[0])
	}
	if !got[0].Since.Equal(old) {
		t.Errorf("since = %v", got[0].Since)
	}
}
