package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stuck"
)

// Several approved pull requests behind one holder show as one row with
// the list folded under it; a single one stays as it was (#5808).
func TestStuckRowGroupedWaiting(t *testing.T) {
	t.Parallel()

	d := liveData{Repo: "acme/app"}
	group := stuck.Item{Kind: stuck.ApprovedNotMerged, Ref: "PR #12", Since: time.Now().Add(-time.Hour),
		Why:  "3 approved pull requests wait behind #11 (oldest 1 h).",
		Refs: []string{"PR #12", "PR #13", "PR #14"}}
	one := stuck.Item{Kind: stuck.ApprovedNotMerged, Ref: "PR #20", Since: time.Now(), Why: "PR #20 is held back."}
	other := group
	other.Ref, other.Refs, other.Why = "PR #30", []string{"PR #30", "PR #31"}, "2 approved pull requests wait behind #29 (oldest 1 h)."

	lines := stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", []stuck.Item{group, one, other})
	rows := make([]uiRow, len(lines))
	for i, l := range lines {
		rows[i] = d.stuckRow(i, l)
	}
	if rows[1].Fold != nil {
		t.Errorf("a single pull request got a fold: %+v", rows[1].Fold)
	}
	for i, refs := range [][]string{{"PR #12", "PR #13", "PR #14"}, nil, {"PR #30", "PR #31"}} {
		f := rows[i].Fold
		if refs == nil {
			continue
		}
		if f == nil {
			t.Fatalf("row %d has no fold", i)
		}
		for _, ref := range refs {
			n := strings.TrimPrefix(ref, "PR #")
			if !strings.Contains(string(f.Extra), `href="https://github.com/acme/app/pull/`+n+`"`) {
				t.Errorf("row %d: no link to %s in %s", i, ref, f.Extra)
			}
		}
		if got := strings.Count(string(f.Extra), "<li>"); got != len(refs) {
			t.Errorf("row %d lists %d, want %d", i, got, len(refs))
		}
	}
	if rows[0].Details[0] == rows[2].Details[0] {
		t.Errorf("two holders should be two different rows: %v", rows[0].Details)
	}
}

// A pull request held behind the "next to merge" holder says which one, so
// Stuck can group those behind the same holder (#5808).
func TestFreshHeldSeenNamesHolder(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	clock := &testClock{at: t0}
	app.Now = clock.Now
	wants := []catchUpPull{{pr: 43, head: "h43", since: t0.Add(-time.Minute)}, {pr: 41, head: "h41", since: t0.Add(-time.Hour)}}
	if ok, _ := app.mayCatchUp("acme/app", 41, wants); !ok {
		t.Fatal("the older should hold the slot")
	}
	app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 43, Head: "h43"}, "Next to merge after #41", "why", "needs", true)
	r, ok := app.freshHeldSeen("acme/app", 43, "h43")
	if !ok || r.behind != 41 {
		t.Fatalf("seen %v, behind %d, want 41", ok, r.behind)
	}
}
