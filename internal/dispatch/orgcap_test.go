package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// #90: an organization at its monthly merge cap gets no builder for new
// work, with the cap's code, sentence and end; finishing work (a reviewer,
// a builder for requested changes or failing CI) still starts. With no
// hold, new work starts as before.
func TestDecideOrgMergeCap(t *testing.T) {
	t.Parallel()
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	why := "acme merged the 200 agent pull requests this server allows each organization a month: new work waits until 1 Jan 00:00 UTC (reviews, fixes and merges go on), or ask whoever runs this server for more."
	rules := func(d Decision) map[Rule]bool {
		m := map[Rule]bool{}
		for _, s := range d.Starts {
			m[s.Rule] = true
		}
		return m
	}

	// New work alone: it starts with no hold, and waits at the cap.
	f := base()
	f.FreeTask = true
	if got := rules(Decide(f)); !got[RuleNewWork] {
		t.Fatalf("no hold: starts %v, want new work", got)
	}
	f.OrgCap = orglimits.MonthHold{Why: why, Until: end}
	d := Decide(f)
	if got := rules(d); got[RuleNewWork] {
		t.Fatalf("at the cap: new work started (%v)", got)
	}
	var held *Hold
	for i, h := range d.Held {
		if h.Code == HoldOrgMergeCap {
			held = &d.Held[i]
		}
	}
	if held == nil || held.Why != why || held.Role != RoleBuilder || !held.Resets.Equal(end) {
		t.Fatalf("held %+v: want the cap's hold, its sentence and the month's end", d.Held)
	}

	// Finishing work still starts at the cap.
	fin := base()
	fin.FreeTask = true
	fin.OrgCap = orglimits.MonthHold{Why: why, Until: end}
	fin.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	fin.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
	fin.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
	fin.Launchers = map[Role]int{RoleBuilder: 3, RoleReviewer: 1}
	fd := Decide(fin)
	got := rules(fd)
	for _, r := range []Rule{RuleReview, RuleChanges, RuleCIFailing} {
		if !got[r] {
			t.Errorf("at the cap: %s not started (%v, held %+v)", r, got, fd.Held)
		}
	}
	if got[RuleNewWork] {
		t.Errorf("at the cap with finishing work: new work started (%v)", got)
	}

	// No free task: nothing to hold, so no line about the cap.
	f.FreeTask = false
	for _, h := range Decide(f).Held {
		if h.Code == HoldOrgMergeCap {
			t.Fatalf("no free task: held %+v", h)
		}
	}
}

// #90: the runner asks about the cap only while a task is free, and only
// when one is wired; an empty sentence still holds (fail closed).
func TestRunnerOrgCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asked := 0
	ans := orglimits.MonthHold{Why: "held", Until: now.Add(time.Hour)}
	held := true
	r := &Runner{OrgCap: func(_ context.Context, repo string, at time.Time) (orglimits.MonthHold, bool) {
		asked++
		if repo != "acme/app" || !at.Equal(now) {
			t.Errorf("asked for %s at %v", repo, at)
		}
		return ans, held
	}}
	if h := r.orgCap(ctx, "acme/app", RepoFacts{}, now); h != (orglimits.MonthHold{}) || asked != 0 {
		t.Fatalf("no free task: %+v, asked %d times", h, asked)
	}
	free := RepoFacts{FreeTask: true}
	if h := r.orgCap(ctx, "acme/app", free, now); h != ans || asked != 1 {
		t.Fatalf("at the cap: %+v, asked %d times", h, asked)
	}
	held = false
	if h := r.orgCap(ctx, "acme/app", free, now); h != (orglimits.MonthHold{}) {
		t.Fatalf("under the cap: %+v", h)
	}
	held, ans = true, orglimits.MonthHold{}
	if h := r.orgCap(ctx, "acme/app", free, now); h.Why == "" {
		t.Fatal("held with no sentence: want a sentence, not no hold")
	}
	if h := (&Runner{}).orgCap(ctx, "acme/app", free, now); h != (orglimits.MonthHold{}) {
		t.Fatalf("not wired: %+v", h)
	}
}

// #90: OrgCapOf reads the caps at each ask, so the server's current ones
// count, and holds with the cap's sentence at the cap.
func TestOrgCapOf(t *testing.T) {
	t.Parallel()
	limit := 2
	limits := func() orglimits.Limits { return orglimits.From(config.OrgLimits{MergesPerMonth: &limit}) }
	count := func(context.Context, string, time.Time) (int, error) { return 2, nil }
	f := OrgCapOf(limits, count, nil)
	if h, held := f(context.Background(), "acme/app", now); !held || h.Why == "" || h.Until.IsZero() {
		t.Fatalf("at the cap: %+v %v", h, held)
	}
	limit = 3
	if h, held := f(context.Background(), "acme/app", now); held {
		t.Fatalf("cap raised to 3: %+v", h)
	}
}
