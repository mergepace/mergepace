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
		slow = slow.Later(l.SlowFor(list.of(l.provider), now))
	}
	return slow, nil
}

// learnedAccount is what the stops of one account teach: its login's
// (usage.Learned) at one provider, the one the stops' reports named ("" for
// none: the whole login, the strictest).
type learnedAccount struct {
	usage.Learned
	provider string
}

// runReadings are usage readings, with the provider each run's final report
// named as the one whose account refused (by run; none for most runs).
type runReadings struct {
	list      []usage.Reading
	providers map[string]string
}

// of is the readings that count toward provider's account
// (docs/design/resume/README.md, sections 5 and 6; #1736): all of them for
// "" (the provider isn't known: the whole login, as before), else every
// run's but those whose report named another provider. A run that named
// none may be of either, so it counts (the strictest).
func (r runReadings) of(provider string) []usage.Reading {
	if provider == "" {
		return r.list
	}
	var out []usage.Reading
	for _, x := range r.list {
		if p := r.providers[x.Run]; p == "" || strings.EqualFold(p, provider) {
			out = append(out, x)
		}
	}
	return out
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
// account that sent their reports: its login and the provider the stop
// named (the same account a hold for credits covers, as far as the reports
// tell: a stop that named none counts for its whole login). A stop whose
// limit reset more than one 5-hour window later was at another limit (a
// weekly one), so its 5 hours say nothing.
func learnedLimits(ctx context.Context, rd StopReader, repo string, now time.Time) ([]learnedAccount, error) {
	stops, err := rd.CreditStops(ctx, repo, now.Add(-slowStopsSince))
	if err != nil {
		return nil, err
	}
	window := usage.WindowLength(usage.FiveHourWindow)
	var out []learnedAccount
	for _, s := range stops[:min(len(stops), slowStopsRead)] {
		if s.ResetsAt.After(s.Since.Add(window)) {
			continue
		}
		list, err := readings(ctx, rd, repo, s.Since.Add(-window), s.Since)
		if err != nil {
			return nil, err
		}
		login := ""
		for _, r := range list.list {
			if r.Run == s.Start {
				login = r.Login
			}
		}
		provider := strings.ToLower(s.Provider)
		used, _ := usage.WindowUse(list.of(provider), login, s.Since.Add(-window), s.Since)
		i := 0
		for i < len(out) && (!strings.EqualFold(out[i].Login, login) || out[i].provider != provider) {
			i++
		}
		if i == len(out) {
			out = append(out, learnedAccount{Learned: usage.Learned{Login: login, ResetAt: s.ResetsAt}, provider: provider})
		}
		out[i].Limits = append(out[i].Limits, used)
	}
	return out, nil
}

// readings are the usage reports of repo's runs received from from to to, both
// included, with the provider a run's report named (runReadings). A report
// that names no run is left out: it can't be told from another of the same
// run.
func readings(ctx context.Context, rd StopReader, repo string, from, to time.Time) (runReadings, error) {
	reports, err := rd.UsageReports(ctx, repo, from, to.Add(time.Microsecond))
	if err != nil {
		return runReadings{}, err
	}
	out := runReadings{providers: map[string]string{}}
	for _, r := range reports {
		run := r.StartID
		if run == "" {
			run = string(r.RunHash)
		}
		if run == "" {
			continue
		}
		out.list = append(out.list, usage.Reading{Run: run, Login: r.Login, At: r.ReceivedAt, Total: usage.Usage(r.Report, usage.DefaultWeights())})
		if usage.ValidProvider(r.Provider) {
			out.providers[run] = r.Provider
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
