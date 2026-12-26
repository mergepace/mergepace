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

// A head whose CI waits only for required checks that never reported shows
// as no_ci, naming them and saying what skips CI; one still queued or
// running, a draft and one with a conflict don't (#1358).
func TestNoCIItemsMissingChecks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-13 * time.Hour)
	pr := func(n int, mod func(*PR)) PR {
		p := PR{Number: n, TestsSince: old, Tests: TestsRunning, MissingChecks: []string{"lint", "test"}}
		if mod != nil {
			mod(&p)
		}
		return p
	}
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{
		pr(1, nil),
		pr(2, func(p *PR) { p.MissingChecks = nil }),                // a check still runs
		pr(3, func(p *PR) { p.CIQueued = old }),                     // a check is queued
		pr(4, func(p *PR) { p.Draft = true }),                       // a draft
		pr(5, func(p *PR) { p.Conflict = old }),                     // a conflict
		pr(6, func(p *PR) { p.TestsSince = now.Add(-time.Minute) }), // not long enough
		pr(7, func(p *PR) { p.OtherApp = "Pages" }),                 // another item says it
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
	if !strings.Contains(got[0].Why, "required checks that never started") || !strings.Contains(got[0].Why, "`lint` and `test`") {
		t.Errorf("why = %q", got[0].Why)
	}
	if !strings.Contains(got[0].Fix, "Update the branch") || !strings.Contains(got[0].Fix, "words that skip CI") {
		t.Errorf("fix = %q", got[0].Fix)
	}
	if !got[0].Since.Equal(old) {
		t.Errorf("since = %v", got[0].Since)
	}
}

func TestCheckNames(t *testing.T) {
	t.Parallel()
	if got := checkNames([]string{"a", "b", "c", "d", "e", "f", "g"}); got != "`a`, `b`, `c`, `d`, `e` and 2 more" {
		t.Errorf("got %q", got)
	}
	if got := checkNames([]string{"x@y"}); got != "`x@\u200by`" {
		t.Errorf("got %q", got)
	}
}
