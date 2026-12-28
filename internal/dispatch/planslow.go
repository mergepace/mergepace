package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// Slowing down before a plan's limit (docs/design/resume/README.md, section
// 6; #1475): the facts are gathered here, for the dispatcher's starts and for
// hand-outs alike; usage.PlanSlow says what they hold.

const (
	// slowStopsSince is how far back a limit is learned from stops, and
	// slowStopsRead how many of them are read.
	slowStopsSince = 14 * 24 * time.Hour
	slowStopsRead  = 5
)

// StopReader reads the runs that stopped at their plan's limit and the usage
// reports before each (*store.DB is one).
type StopReader interface {
	CreditStops(ctx context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error)
	UsageReports(ctx context.Context, repo string, from, to time.Time) ([]store.UsageReport, error)
}

// PlanSlowOf is until when repo's new work waits for a plan window that is
// nearly used. The share used is the one the runs report (reports, as
// PlanReports read them). When none of repo's runs reports one, it is worked
// out from the tokens they reported before their earlier stops at the limit
// (rd; nil: not read). With neither, nothing waits.
func PlanSlowOf(ctx context.Context, rd StopReader, repo string, c UsageChain, reports []store.UsageReport, now time.Time) (usage.PlanSlow, error) {
	at := func(percent int) time.Time {
		c := c
		c.PlanPercent = percent
		return planHeldUntil(repo, c, reports, now)
	}
	slow := usage.PlanSlow{Big: at(usage.SlowPercent), New: at(usage.FinishPercent)}
	if rd == nil || tellsPercent(repo, reports) {
		return slow, nil
	}
	learned, err := learnedLimits(ctx, rd, repo, now)
	if err != nil || len(learned) == 0 {
		return slow, err
	}
	list, err := readings(ctx, rd, repo, now.Add(-usage.WindowLength(usage.FiveHourWindow)), now)
	if err != nil {
		return slow, err
	}
	for _, l := range learned {
		slow = slow.Later(l.SlowFor(list, now))
	}
	return slow, nil
}

// tellsPercent says whether a run of repo reported how much of a plan window
// is used.
func tellsPercent(repo string, reports []store.UsageReport) bool {
	for _, rep := range reports {
		if !strings.EqualFold(rep.Report.Repo, repo) {
			continue
		}
		for _, w := range rep.Plan {
			if w.UsedPercent != nil {
				return true
			}
		}
	}
	return false
}

// learnedLimits is what repo's newest stops at a plan's limit teach, by the
// account that sent their reports. A stop whose limit reset more than one
// 5-hour window later was at another limit (a weekly one), so its 5 hours say
// nothing.
func learnedLimits(ctx context.Context, rd StopReader, repo string, now time.Time) ([]usage.Learned, error) {
	stops, err := rd.CreditStops(ctx, repo, now.Add(-slowStopsSince))
	if err != nil {
		return nil, err
	}
	window := usage.WindowLength(usage.FiveHourWindow)
	var out []usage.Learned
	for _, s := range stops[:min(len(stops), slowStopsRead)] {
		if s.ResetsAt.After(s.Since.Add(window)) {
			continue
		}
		list, err := readings(ctx, rd, repo, s.Since.Add(-window), s.Since)
		if err != nil {
			return nil, err
		}
		login := ""
		for _, r := range list {
			if r.Run == s.Start {
				login = r.Login
			}
		}
		used, _ := usage.WindowUse(list, login, s.Since.Add(-window), s.Since)
		i := 0
		for i < len(out) && !strings.EqualFold(out[i].Login, login) {
			i++
		}
		if i == len(out) {
			out = append(out, usage.Learned{Login: login, ResetAt: s.ResetsAt})
		}
		out[i].Limits = append(out[i].Limits, used)
	}
	return out, nil
}

// readings are the usage reports of repo's runs received from from to to, both
// included. A report that names no run is left out: it can't be told from
// another of the same run.
func readings(ctx context.Context, rd StopReader, repo string, from, to time.Time) ([]usage.Reading, error) {
	reports, err := rd.UsageReports(ctx, repo, from, to.Add(time.Microsecond))
	if err != nil {
		return nil, err
	}
	var out []usage.Reading
	for _, r := range reports {
		run := r.StartID
		if run == "" {
			run = string(r.RunHash)
		}
		if run != "" {
			out = append(out, usage.Reading{Run: run, Login: r.Login, At: r.ReceivedAt, Total: usage.Usage(r.Report, usage.DefaultWeights())})
		}
	}
	return out, nil
}

// bigHeld says whether new big tasks (the strong tier) wait for a plan window
// that is nearly used.
func (d *decider) bigHeld() bool {
	_, _, held := d.f.Usage.PlanSlow.HoldsNew(true, d.f.Now)
	return held
}

// planSlows holds a new-work start of tier while a plan window is nearly used,
// and says why: fixes, reviews and merges still start.
func (d *decider) planSlows(tier Tier) bool {
	until, percent, held := d.f.Usage.PlanSlow.HoldsNew(tier == TierStrong, d.f.Now)
	if !held {
		return false
	}
	what := "task"
	if percent == usage.SlowPercent {
		what = "big task"
	}
	d.holdCode(HoldPlanLimit, Hold{Why: fmt.Sprintf("The plan's usage limit is %d%% used: no new %s starts until %s, so the work in progress can finish.", percent, what, resetAt(until, d.f.Now)),
		Role: RoleBuilder, Resets: until})
	return true
}
