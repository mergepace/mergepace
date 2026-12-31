package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/settings"
)

func startRules(d Decision) map[Rule]bool {
	m := map[Rule]bool{}
	for _, s := range d.Starts {
		m[s.Rule] = true
	}
	return m
}

func capHold(d Decision) *Hold {
	for i, h := range d.Held {
		if h.Code == HoldOrgMergeCap {
			return &d.Held[i]
		}
	}
	return nil
}

// After the grace, an organization runs at the Low pace: new work starts
// while fewer than Low's agents work, and waits with the cap's hold once
// that many do; finishing work (reviews, fixes) always starts. In the
// grace, or under the cap, nothing changes.
func TestSlowedKeepsMerging(t *testing.T) {
	t.Parallel()
	end := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	slowed := orglimits.CapState{Org: "acme", Used: 320, Cap: 300, Slowed: true, MonthEnd: end, GraceUntil: end.AddDate(0, 0, -10)}

	f := base()
	f.FreeTask = true
	f.OrgCap = slowed
	if got := startRules(Decide(f)); !got[RuleNewWork] {
		t.Fatalf("slowed with no agent working: starts %v, want new work", got)
	}
	f.ActiveAgents = slowedSize().MaxAgents
	d := Decide(f)
	if got := startRules(d); got[RuleNewWork] {
		t.Fatalf("slowed with Low's agents working: new work started (%v)", got)
	}
	h := capHold(d)
	want := "Slower until 1 Feb: acme's merged agent pull requests this month are over its 300. Merges, reviews and fixes go on; new work starts 2 at a time."
	if h == nil || h.Why != want || h.Role != RoleBuilder || !h.Resets.Equal(end) {
		t.Fatalf("held %+v; want the cap's hold %q until the month ends", d.Held, want)
	}

	fin := base()
	fin.FreeTask = true
	fin.ActiveAgents = 5
	fin.OrgCap = slowed
	fin.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	fin.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
	fin.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
	fin.Launchers = map[Role]int{RoleBuilder: 3, RoleReviewer: 1}
	got := startRules(Decide(fin))
	for _, r := range []Rule{RuleReview, RuleChanges, RuleCIFailing} {
		if !got[r] {
			t.Errorf("slowed: %s not started (%v)", r, got)
		}
	}

	grace := base()
	grace.FreeTask = true
	grace.ActiveAgents = 5
	grace.OrgCap = orglimits.CapState{Org: "acme", Used: 300, Cap: 300, Near: true, GraceUntil: end.AddDate(0, 0, -3), MonthEnd: end}
	if h := capHold(Decide(grace)); h != nil {
		t.Fatalf("in the grace: held %+v", h)
	}
}

// Over the cap, Low's starts a day limit new work only: once that many
// agents were started for it, more new work waits with the cap's hold, and
// reviews and fixes start all the same. Reviews and fixes use up none of
// them, and neither does a start older than a day.
func TestSlowedReviewsAndFixesUseNoStarts(t *testing.T) {
	t.Parallel()
	end := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	most := slowedSize().DailyStarts
	facts := func(rule Rule, n int, at time.Time) Facts {
		f := base()
		f.FreeTask = true
		f.OrgCap = orglimits.CapState{Org: "acme", Used: 320, Cap: 300, Slowed: true, MonthEnd: end}
		f.Launchers = map[Role]int{RoleBuilder: 3, RoleReviewer: 1}
		f.Budget = 100
		for i := range n {
			f.Starts = append(f.Starts, Start{Role: RoleBuilder, Rule: rule, PR: 100 + i, Task: "#1", At: at, CalledIn: true, Ended: true, EndedAt: at.Add(time.Minute)})
		}
		return f
	}

	open := facts(RuleNewWork, most, ago(5*time.Hour))
	open.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	open.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
	if got := startRules(Decide(open)); !got[RuleReview] || !got[RuleChanges] || got[RuleNewWork] {
		t.Errorf("%d starts for new work: started %v; want the review and the fix only", most, got)
	}

	d := Decide(facts(RuleNewWork, most, ago(5*time.Hour)))
	if startRules(d)[RuleNewWork] {
		t.Errorf("%d starts for new work: one more started", most)
	}
	want := "Slower until 1 Feb: acme's merged agent pull requests this month are over its 300. Merges, reviews and fixes go on; new work waits, because 10 agents were started for it in the last 24 hours."
	if h := capHold(d); h == nil || h.Why != want || !h.Resets.Equal(end) {
		t.Errorf("held %+v; want %q", d.Held, want)
	}

	for name, f := range map[string]Facts{
		"fixes":     facts(RuleChanges, 3*most, ago(5*time.Hour)),
		"reviews":   facts(RuleReview, 3*most, ago(5*time.Hour)),
		"day-old":   facts(RuleNewWork, most, ago(25*time.Hour)),
		"one fewer": facts(RuleNewWork, most-1, ago(5*time.Hour)),
	} {
		if got := startRules(Decide(f)); !got[RuleNewWork] {
			t.Errorf("%s: no new work started (%v, held %+v)", name, got, Decide(f).Held)
		}
	}

	under := facts(RuleNewWork, 3*most, ago(5*time.Hour))
	under.OrgCap = orglimits.CapState{Org: "acme", Used: 10, Cap: 300, MonthEnd: end}
	if got := startRules(Decide(under)); !got[RuleNewWork] {
		t.Errorf("under the cap: no new work started (%v)", got)
	}
}

// The Low pace takes the smaller of the repository's own values and Low's,
// but leaves its starts a day alone: reviews and fixes count there too.
func TestSlowedSizeMin(t *testing.T) {
	t.Parallel()
	low := slowedSize()
	if low.MaxAgents != 2 || low.DailyStarts != 10 || low.Reviewers != 1 {
		t.Fatalf("Low is %+v; want 2 agents, 10 starts, 1 reviewer", low)
	}
	f := RepoFacts{MaxAgents: 20, PaceTarget: 8, MinAgents: 4, DailyStarts: 200, ReviewParallel: 3}
	slowFacts(&f)
	if f.MaxAgents != 2 || f.PaceTarget != 2 || f.MinAgents != 2 || f.DailyStarts != 200 || f.ReviewParallel != 1 {
		t.Fatalf("a large repository slowed: %+v", f)
	}
	own := RepoFacts{MaxAgents: 1, PaceTarget: 1, MinAgents: 1, DailyStarts: 5, ReviewParallel: 1}
	slowFacts(&own)
	if own.MaxAgents != 1 || own.PaceTarget != 1 || own.DailyStarts != 5 {
		t.Fatalf("a repository at less than Low: %+v; want its own values kept", own)
	}
	unset := RepoFacts{}
	slowFacts(&unset)
	if unset.MaxAgents != 2 || unset.DailyStarts != 0 || unset.ReviewParallel != 1 {
		t.Fatalf("unset values (0: defaults) slowed: %+v; want Low's", unset)
	}
}

// The runner asks about the cap on every run when one is wired (reviewers
// slow too), and not at all when none is.
func TestRunnerOrgCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asked := 0
	ans := orglimits.CapState{Org: "acme", Cap: 300, Used: 10}
	r := &Runner{OrgCap: func(_ context.Context, repo string, at time.Time) orglimits.CapState {
		asked++
		if repo != "acme/app" || !at.Equal(now) {
			t.Errorf("asked for %s at %v", repo, at)
		}
		return ans
	}}
	if s := r.orgCap(ctx, "acme/app", now); s != ans || asked != 1 {
		t.Fatalf("no free task: %+v, asked %d; want asked once", s, asked)
	}
	if s := (&Runner{}).orgCap(ctx, "acme/app", now); s != (orglimits.CapState{}) {
		t.Fatalf("not wired: %+v", s)
	}
}

// OrgCapOf reads the caps at each ask, so the server's current ones count.
func TestOrgCapOf(t *testing.T) {
	t.Parallel()
	limit := 2
	limits := func() orglimits.Limits { return orglimits.From(config.OrgLimits{MergesPerMonth: &limit}) }
	count := func(context.Context, string, time.Time) (int, error) { return 2, nil }
	grace := func(_ context.Context, _ string, _, at time.Time) (time.Time, error) {
		return at.AddDate(0, 0, -8), nil
	}
	f := OrgCapOf(limits, count, grace, nil)
	if s := f(context.Background(), "acme/app", now); !s.Slowed || s.Org != "acme" {
		t.Fatalf("at the cap, grace over: %+v", s)
	}
	limit = 3
	if s := f(context.Background(), "acme/app", now); s.Slowed {
		t.Fatalf("cap raised to 3: %+v", s)
	}
	var _ settings.UsagePreset = slowedSize()
}

// A count that can't be read holds all new work (fail closed), with no
// end, so Stuck says it starts again by itself; finishing work goes on.
func TestSlowedUnreadNoEnd(t *testing.T) {
	t.Parallel()
	f := base()
	f.FreeTask = true
	f.ActiveAgents = 0
	f.OrgCap = orglimits.CapState{Org: "acme", Cap: 300, Slowed: true, Unread: true, MonthEnd: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)}
	h := capHold(Decide(f))
	if h == nil || !h.Resets.IsZero() || h.Why != "No new work for now: Mergepace couldn't read acme's plan or how many agent pull requests it merged this month. Merges, reviews and fixes go on; new work starts again once it can." {
		t.Fatalf("unread: %+v", h)
	}
}
