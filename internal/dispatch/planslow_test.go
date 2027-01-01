package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// stopReader is a repository's stops at a plan's limit and usage reports.
type stopReader struct {
	stops   []interrupted.AccountHold
	reports []store.UsageReport
	reads   int
	err     error
}

func (r *stopReader) CreditStops(_ context.Context, _ string, since time.Time) ([]interrupted.AccountHold, error) {
	r.reads++
	var out []interrupted.AccountHold
	for _, s := range r.stops {
		if !s.Since.Before(since) {
			out = append(out, s)
		}
	}
	return out, r.err
}

func (r *stopReader) UsageReports(_ context.Context, _ string, from, to time.Time) ([]store.UsageReport, error) {
	var out []store.UsageReport
	for _, u := range r.reports {
		if !u.ReceivedAt.Before(from) && u.ReceivedAt.Before(to) {
			out = append(out, u)
		}
	}
	return out, nil
}

// tokens is a report of start's run at at, with n tokens read.
func tokens(start string, at time.Time, n int64) store.UsageReport {
	return store.UsageReport{ReceivedAt: at, Login: "octo", Report: usage.Report{Repo: "acme/app", StartID: start, Tokens: usage.Tokens{Read: &n}}}
}

// The share used is the one the runs report; without one, it is worked out
// from the tokens reported before earlier stops; with neither, nothing waits.
func TestPlanSlowOf(t *testing.T) {
	t.Parallel()
	resets := start0.Add(2 * time.Hour)
	plan := func(p float64) []store.UsageReport {
		return []store.UsageReport{{ReceivedAt: start0.Add(-time.Minute), Report: usage.Report{Repo: "acme/app", StartID: "s-a1",
			Plan: []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: &p, ResetsAt: resets.Format(time.RFC3339)}}}}}
	}
	stopped := start0.Add(-48 * time.Hour)
	learned := func(used int64, reset time.Time) *stopReader {
		return &stopReader{stops: []interrupted.AccountHold{{Account: "octo", Start: "s-old1", Since: stopped, ResetsAt: reset}},
			reports: []store.UsageReport{tokens("s-old0", stopped.Add(-time.Hour), 400), tokens("s-old1", stopped, 600), tokens("s-a1", start0.Add(-time.Hour), used)}}
	}
	first := start0.Add(4 * time.Hour)
	for _, c := range []struct {
		name    string
		reports []store.UsageReport
		rd      *stopReader
		want    usage.PlanSlow
	}{
		{"79% reported", plan(79), nil, usage.PlanSlow{}},
		{"80% reported", plan(80), nil, usage.PlanSlow{Big: resets}},
		{"90% reported", plan(90), nil, usage.PlanSlow{Big: resets, New: resets}},
		{"a reported share wins over what was learned", plan(10), learned(990, time.Time{}), usage.PlanSlow{}},
		{"learned, below", nil, learned(700, time.Time{}), usage.PlanSlow{}},
		{"learned, 80%", nil, learned(800, stopped.Add(time.Hour)), usage.PlanSlow{Big: first}},
		{"learned, 90%", nil, learned(900, time.Time{}), usage.PlanSlow{Big: first, New: first}},
		{"a weekly limit teaches nothing", nil, learned(990, stopped.Add(72*time.Hour)), usage.PlanSlow{}},
		{"no stop yet", nil, &stopReader{reports: []store.UsageReport{tokens("s-a1", start0.Add(-time.Hour), 990)}}, usage.PlanSlow{}},
	} {
		var rd StopReader
		if c.rd != nil {
			rd = c.rd
		}
		got, err := PlanSlowOf(context.Background(), rd, "acme/app", UsageChain{}, c.reports, start0)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	if _, err := PlanSlowOf(context.Background(), &stopReader{err: errors.New("away")}, "acme/app", UsageChain{}, nil, start0); err == nil {
		t.Error("stops that can't be read are an error")
	}
}

// From 80% no builder starts for a big task and one still starts for the task
// behind it; from 90% none starts for new work, and a fix still does.
func TestDecidePlanSlow(t *testing.T) {
	t.Parallel()
	soon := now.Add(time.Hour)
	big, last := usage.PlanSlow{Big: soon}, usage.PlanSlow{Big: soon, New: soon}
	for _, c := range []struct {
		name  string
		slow  usage.PlanSlow
		tiers map[Tier]int
		first Tier
		red   bool
		rule  Rule
		tier  Tier
		why   string
	}{
		{"80%, a big task alone", big, map[Tier]int{TierStrong: 1}, TierStrong, false, "", "", "80% used: no new big task"},
		{"80%, a smaller one behind it", big, map[Tier]int{TierStrong: 1, TierStandard: 1}, TierStrong, false, RuleNewWork, TierStandard, ""},
		{"90%, a standard task", last, map[Tier]int{TierStandard: 1}, TierStandard, false, "", "", "90% used: no new task"},
		{"90%, main is broken", last, nil, TierStandard, true, RuleFixMain, "", ""},
		{"after the reset", usage.PlanSlow{Big: now, New: now}, map[Tier]int{TierStrong: 1}, TierStrong, false, RuleNewWork, TierStrong, ""},
	} {
		got := Decide(usageFacts(func(f *Facts) {
			f.Usage = UsageFacts{PlanSlow: c.slow}
			f.FreeTiers, f.FreeTaskTier = c.tiers, c.first
			f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStrong: 1, TierStandard: 1}}
			if c.red {
				f.MainRed, f.FreeTask = true, false
			}
		}))
		if c.rule == "" {
			if len(got.Starts) != 0 {
				t.Errorf("%s: started %+v", c.name, got.Starts)
			}
		} else if len(got.Starts) != 1 || got.Starts[0].Rule != c.rule || c.tier != "" && got.Starts[0].Tier != c.tier {
			t.Errorf("%s: started %+v, want %s %s", c.name, got.Starts, c.rule, c.tier)
		}
		why := ""
		for _, h := range got.Held {
			if h.Code == HoldPlanLimit {
				why = h.Why
			}
		}
		if c.why == "" && why != "" || !strings.Contains(why, c.why) {
			t.Errorf("%s: held %q, want %q", c.name, why, c.why)
		}
		if c.why != "" && !got.WakeAt.Equal(soon) {
			t.Errorf("%s: wakes at %v, want %v", c.name, got.WakeAt, soon)
		}
	}
}

// The first run that calls in after a reset is noted for the Report, with how
// long after the reset it came (#1475), once; a stop that named no reset notes
// nothing.
func TestCreditsBackIsNoted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		resets time.Duration
		want   string
	}{{40 * time.Minute, "7"}, {2 * time.Hour, "0"}, {0, ""}} {
		h, cs := creditHarness(t, "l-octo000000a")
		h.runner.Events = &events.Log{}
		var back []events.Event
		h.runner.Events.OnAdd = func(e events.Event) {
			if e.Kind == events.CreditsBack {
				back = append(back, e)
			}
		}
		since := h.clock.Now()
		stop := interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: since}
		if c.resets > 0 {
			stop.ResetsAt = since.Add(c.resets)
		}
		cs.stop(stop)
		h.run()
		h.clock.t = since.Add(47 * time.Minute)
		h.addStart("s-0000000c99", "l-octo000000a", launcher.RoleBuilder, time.Minute, launcher.ResultSent)
		h.store.mu.Lock()
		last := &h.store.starts[len(h.store.starts)-1]
		last.CalledIn, last.MCPLogin = h.clock.Now(), "octo"
		h.store.mu.Unlock()
		h.run()
		h.run()
		if c.want == "" && len(back) != 0 || c.want != "" && (len(back) != 1 || back[0].Detail != c.want || back[0].Repo != "acme/app") {
			t.Errorf("reset after %v: %+v, want %q once", c.resets, back, c.want)
		}
	}
}

// #1736: the slowing down before the limit counts by the account a hold
// covers: a stop that named its provider learns that provider's limit, and
// runs whose report named another provider of the same login don't count
// toward it. A run that named none may be of either, so it counts.
func TestPlanSlowCountsByProvider(t *testing.T) {
	t.Parallel()
	stopped := start0.Add(-48 * time.Hour)
	named := func(r store.UsageReport, provider string) store.UsageReport {
		r.Kind, r.End, r.Provider = "final", usage.EndPlanLimit, provider
		return r
	}
	for _, c := range []struct {
		name  string
		now   []store.UsageReport
		want  bool // whether new work waits
		stopP string
	}{
		{"another provider's run", []store.UsageReport{named(tokens("s-b1", start0.Add(-time.Hour), 950), "other"), tokens("s-a1", start0.Add(-time.Hour), 100)}, false, "acme"},
		{"the same provider's run", []store.UsageReport{named(tokens("s-b1", start0.Add(-time.Hour), 950), "acme")}, true, "acme"},
		{"a run that named none", []store.UsageReport{tokens("s-b1", start0.Add(-time.Hour), 950)}, true, "acme"},
		{"a stop that named none counts the whole login", []store.UsageReport{named(tokens("s-b1", start0.Add(-time.Hour), 950), "other")}, true, ""},
	} {
		before := []store.UsageReport{tokens("s-old0", stopped.Add(-time.Hour), 400), named(tokens("s-old1", stopped, 600), c.stopP)}
		if c.stopP != "" {
			// Another provider's run before the stop: not in its limit.
			before = append(before, named(tokens("s-old2", stopped.Add(-time.Hour), 5000), "zzz"))
		}
		rd := &stopReader{stops: []interrupted.AccountHold{{Account: "octo", Provider: c.stopP, Start: "s-old1", Since: stopped}},
			reports: append(before, c.now...)}
		got, err := PlanSlowOf(context.Background(), rd, "acme/app", UsageChain{}, nil, start0)
		if err != nil || got.New.IsZero() == c.want {
			t.Errorf("%s: %+v, %v; want waiting %v", c.name, got, err, c.want)
		}
	}
}
