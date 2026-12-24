package web

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// ReportUsageReader reads the usage rollups the Report's Usage section
// needs. *store.DB is one; without one the Report shows no usage.
type ReportUsageReader interface {
	UsageDays(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error)
	UsageTasks(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageTask, error)
	UsagePulls(ctx context.Context, repo string, prs []int) ([]store.UsagePull, error)
}

// reportUsageReader is the store reading usage rollups, or nil.
func (s *Server) reportUsageReader() ReportUsageReader {
	r, _ := s.Usage.(ReportUsageReader)
	return r
}

// reportTierLookback is how far before the period usage_tasks is read for
// the tiers of pull requests merged in the period: a task can be taken
// days before its pull request merges.
const reportTierLookback = 30

// The Usage section's sentences.
const (
	msgUsageHidden = "Usage is shown to people with write access."
	msgUsageFailed = "Usage couldn't be read just now. Reload in a minute."
	msgUsageIntro  = "Usage is counted in tokens, the units AI agents are measured in (about 4 characters of text each). Numbers come from your agents' own reports."
)

// reportUsage is the Report's Usage section. Exactly one of Hidden,
// Failed, NoReports or the numbers is drawn.
type reportUsage struct {
	// Hidden: the person may not see this repository's usage ("Who sees
	// usage"); nothing else is filled.
	Hidden bool
	// Failed: the rows couldn't be read.
	Failed bool
	// NoReports is the no_usage_reports state: no run in the period
	// reported usage. SetupAt is Setup's "Agents report their usage".
	NoReports bool
	SetupAt   string

	// The four numbers, each with what it covers.
	Total, Cover        string // "about 4.5M tokens", "from 52 of 60 runs; 8 not known"
	PerMerged, MergedOf string // "about 210k", "Usually about 150k · from 8 of 10 merged"
	Thrown, ThrownOf    string // "about 0.9M", "20% of usage"
	Unknown             string // "8 of 60"

	// Tiers is "Light, standard and strong agents compared", weakest
	// first; only tiers with a task taken or a pull request merged.
	Tiers    []reportTier
	TierNote string

	// Prevented is "What Mergepace prevented": nil when the counts can't be
	// read (nothing is drawn then).
	Prevented *reportPrevented
}

// reportPrevented is "What Mergepace prevented" (#3019): counts only, never
// a token or dollar figure. Lines holds one sentence per count that is
// known and not 0; Nothing is the one short line shown instead when there
// are none.
type reportPrevented struct {
	Lines   []string
	Nothing string
}

// PreventedCounter counts a repository's saved events of a period [from,
// to) that "What Mergepace prevented" reads, grouped by kind and detail
// (store.DB.PreventedCounts). Without one the counts are not shown.
type PreventedCounter interface {
	PreventedCounts(ctx context.Context, repo string, from, to time.Time) ([]stats.PreventedGroup, error)
}

// msgNothingPrevented is shown when every count is 0.
const msgNothingPrevented = "Nothing prevented this period."

// startHeldWords is each start_held reason (dispatch.HoldCode) in plain
// words.
var startHeldWords = map[string]string{
	string(dispatch.HoldBudget):         "because the day's starts were used up",
	string(dispatch.HoldHourlyLimit):    "over the hourly limit",
	string(dispatch.HoldPaused):         "while paused",
	string(dispatch.HoldWatchOnly):      "while Mergepace only watched",
	string(dispatch.HoldMainBroken):     "while main was broken",
	string(dispatch.HoldNoLauncher):     "with no way to start an agent",
	string(dispatch.HoldCINotStarted):   "while tests weren't starting",
	string(dispatch.HoldCodeHostLimit):  "near the code host's call limit",
	string(dispatch.HoldReviewParallel): "because enough reviewers were at work",
	string(dispatch.HoldQuietHours):     "in quiet hours",
	string(dispatch.HoldPlanLimit):      "at an agent's plan limit",
	string(dispatch.HoldUsageBudget):    "over the usage budget",
	string(dispatch.HoldUsagePace):      "to spread the usage budget",
	string(dispatch.HoldOrgMergeCap):    "over the month's merges",
}

// reportTier is one line of the tier comparison.
type reportTier struct {
	Name, Label                           string
	Tasks, Merged, Rounds, PerMerged, TTM string
}

// reportAgentUsage is one agent's usage over the period.
type reportAgentUsage struct {
	usage             float64
	reported, unknown int
}

// reportTiers are the tiers the comparison shows, weakest first.
var reportTiers = []dispatch.Tier{dispatch.TierLight, dispatch.TierStandard, dispatch.TierStrong}

// usageOf fills the Usage section and the Agents table's Usage column for
// repo over [from, to] (UTC dates), from the rows already read. seeUsage
// is whether the person may see repo's usage: when not, the section says
// so and the column isn't drawn.
func (v *reportStatsView) usageOf(ctx context.Context, s *Server, rd ReportUsageReader, repo string, rows statsRows, from, to time.Time, seeUsage bool) error {
	if rd == nil {
		return nil
	}
	if !seeUsage {
		v.Usage = &reportUsage{Hidden: true}
		return nil
	}
	u, byAgent, err := readReportUsage(ctx, rd, repo, rows.pulls, from, to)
	if err != nil {
		v.Usage = &reportUsage{Failed: true}
		return err
	}
	// The coverage names the period of the numbers beside it: it is the
	// runs of that same period (readReportUsage), not the last 7 days.
	if !u.NoReports {
		u.Cover += " (" + periodWords(from, to) + ")"
	}
	u.SetupAt = repoPath(repo) + "/setup#setup-" + setupcheck.KeyUsageReport
	v.Usage = u
	v.AgentsUsage = true
	for i := range v.Agents {
		a := &v.Agents[i]
		a.Usage = agentUsageCell(byAgent[a.key], a.merged, a.reviews, a.reviewer)
	}
	return nil
}

// readReportUsage reads and sums the period's usage: the section, and each
// agent's usage by lower-case stable name.
func readReportUsage(ctx context.Context, rd ReportUsageReader, repo string, pulls []store.StatsPull, from, to time.Time) (*reportUsage, map[string]reportAgentUsage, error) {
	repos := []string{repo}
	days, err := rd.UsageDays(ctx, repos, from, to)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := rd.UsageTasks(ctx, repos, from.AddDate(0, 0, -reportTierLookback), to)
	if err != nil {
		return nil, nil, err
	}
	// Merged pull requests of the period, and their usage columns.
	toAt := to.AddDate(0, 0, 1)
	merged := mergedIn(pulls, from, to)
	cols, err := usagePullCols(ctx, rd, repo, merged)
	if err != nil {
		return nil, nil, err
	}

	u := &reportUsage{}
	byAgent := map[string]reportAgentUsage{}
	var total, thrown float64
	reported, unknown := 0, 0
	for _, d := range days {
		for _, x := range d.ThrownAway {
			thrown += x
		}
		reported += d.RunsReported
		unknown += d.RunsNotKnown
		if d.Usage != nil {
			total += *d.Usage
		}
		if strings.TrimSpace(d.Agent) == "" {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(d.Agent))
		a := byAgent[k]
		a.reported += d.RunsReported
		a.unknown += d.RunsNotKnown
		if d.Usage != nil {
			a.usage += *d.Usage
		}
		byAgent[k] = a
	}
	if reported == 0 {
		u.NoReports = true
		return u, byAgent, nil
	}
	runs := reported + unknown
	n := strconv.Itoa
	u.Total = aboutTokens(total) + " tokens"
	u.Cover = "from " + n(reported) + " of " + plural(runs, "run", "runs")
	if unknown > 0 {
		u.Cover += "; " + n(unknown) + " not known"
	}
	u.Unknown = n(unknown) + " of " + n(runs)
	u.Thrown = aboutTokens(thrown)
	u.ThrownOf = "0% of usage"
	if total > 0 {
		u.ThrownOf = strconv.Itoa(int(thrown/total*100+0.5)) + "% of usage"
	}

	per := perMergedOf(merged, cols)
	switch {
	case per.merged == 0:
		u.PerMerged, u.MergedOf = "—", "Nothing merged in this period"
	case len(per.known) == 0:
		u.PerMerged, u.MergedOf = "not known", per.from()
	default:
		u.PerMerged = aboutTokens(meanOf(per.known))
		u.MergedOf = "Usually " + aboutTokens(medianOf(per.known)) + " · " + per.from()
	}
	u.Tiers, u.TierNote = reportTierRows(tasks, merged, cols, from, toAt)
	return u, byAgent, nil
}

// usagePullCols reads the usage columns of the merged pull requests, a
// bounded number at a time, by pull request number.
func usagePullCols(ctx context.Context, rd ReportUsageReader, repo string, merged []store.StatsPull) (map[int]store.UsagePull, error) {
	prs := make([]int, 0, len(merged))
	for _, p := range merged {
		prs = append(prs, p.PR)
	}
	cols := map[int]store.UsagePull{}
	for len(prs) > 0 {
		n := min(len(prs), store.MaxStatsRefs)
		list, err := rd.UsagePulls(ctx, repo, prs[:n])
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			cols[c.PR] = c
		}
		prs = prs[n:]
	}
	return cols, nil
}

// perMerged is the usage per merged pull request: how many merged, and
// the usage of those whose runs all reported (their usage column is set);
// the others are "not known", never 0. The Usage section and This week vs
// last week both say it.
type perMerged struct {
	merged int
	known  []float64
}

func perMergedOf(merged []store.StatsPull, cols map[int]store.UsagePull) perMerged {
	p := perMerged{merged: len(merged)}
	for _, m := range merged {
		if c, ok := cols[m.PR]; ok && c.Usage != nil {
			p.known = append(p.known, *c.Usage)
		}
	}
	return p
}

// from says what the number is from: "from 3 of 4 merged".
func (p perMerged) from() string {
	return "from " + strconv.Itoa(len(p.known)) + " of " + strconv.Itoa(p.merged) + " merged"
}

// readPerMerged is perMergedOf for merged, reading their usage columns.
func readPerMerged(ctx context.Context, rd ReportUsageReader, repo string, merged []store.StatsPull) (perMerged, error) {
	cols, err := usagePullCols(ctx, rd, repo, merged)
	if err != nil {
		return perMerged{}, err
	}
	return perMergedOf(merged, cols), nil
}

// weekDash is a week's number that isn't known (stats' own).
const weekDash = "–"

// weekTokensRow is This week vs last week's "Tokens per merged pull
// request": the Usage section's number for each week, "about 300k (from 3
// of 4 merged)", "not known (from 0 of 4 merged)", or "–" when nothing
// merged; marked as WeekRows marks the other rows of a week that lost
// events or wasn't counted fully.
func weekTokensRow(this, last perMerged, thisW, lastW stats.Week) stats.WeekRow {
	say := func(p perMerged, w stats.Week) string {
		var out string
		switch {
		case w.Partial:
			return stats.WeekNotCounted
		case p.merged == 0:
			return weekDash
		case len(p.known) == 0:
			out = "not known (" + p.from() + ")"
		default:
			out = aboutTokens(meanOf(p.known)) + " (" + p.from() + ")"
		}
		if w.Lost {
			out += stats.WeekMayBeLow
		}
		return out
	}
	r := stats.WeekRow{Label: stats.WeekTokensLabel, This: say(this, thisW), Last: say(last, lastW)}
	if !thisW.Partial && !lastW.Partial && len(this.known) > 0 && len(last.known) > 0 {
		switch d := meanOf(this.known) - meanOf(last.known); {
		case d > 0:
			r.Change = "up " + aboutTokens(d)
		case d < 0:
			r.Change = "down " + aboutTokens(-d)
		default:
			r.Change = "same"
		}
	}
	return r
}

// reportTierRows is the tier comparison: tasks taken in the period by
// tier (usage_tasks), and the merged pull requests of the period by their
// task's tier, with their review rounds, usage and time to merge. The note
// says what the numbers count, and how many merged pull requests have no
// known tier and are left out.
func reportTierRows(tasks []store.UsageTask, merged []store.StatsPull, cols map[int]store.UsagePull, fromAt, toAt time.Time) ([]reportTier, string) {
	tierOf := map[string]string{}
	secsOf := map[string]int64{}
	taken := map[string]map[string]bool{}
	for _, k := range tasks {
		key := strings.ToLower(strings.TrimSpace(k.Task))
		if k.Tier != "" {
			tierOf[key] = k.Tier
		}
		if k.Seconds != nil {
			secsOf[key] = *k.Seconds
		}
		if k.Tier != "" && !k.Taken.Before(fromAt) && k.Taken.Before(toAt) {
			if taken[k.Tier] == nil {
				taken[k.Tier] = map[string]bool{}
			}
			taken[k.Tier][key] = true
		}
	}
	type sums struct {
		merged, rounds int
		usage          []float64
		ttm            []int64
	}
	by := map[string]*sums{}
	noTier := 0
	for _, p := range merged {
		key := strings.ToLower(strings.TrimSpace(p.Task))
		tier := tierOf[key]
		if key == "" || tier == "" {
			noTier++
			continue
		}
		x := by[tier]
		if x == nil {
			x = &sums{}
			by[tier] = x
		}
		x.merged++
		c := cols[p.PR]
		x.rounds += c.ReviewRounds
		if c.Usage != nil {
			x.usage = append(x.usage, *c.Usage)
		}
		if s, ok := secsOf[key]; ok {
			x.ttm = append(x.ttm, s)
		}
	}
	n := strconv.Itoa
	var out []reportTier
	for _, t := range reportTiers {
		x, tk := by[string(t)], len(taken[string(t)])
		if x == nil && tk == 0 {
			continue
		}
		if x == nil {
			x = &sums{}
		}
		name := string(t)
		row := reportTier{Name: strings.ToUpper(name[:1]) + name[1:], Label: t.Label(), Tasks: n(tk), Merged: n(x.merged),
			Rounds: "—", PerMerged: "—", TTM: "—"}
		if x.merged > 0 {
			row.Rounds = strconv.FormatFloat(float64(x.rounds)/float64(x.merged), 'f', 1, 64)
			row.PerMerged = "not known"
		}
		if len(x.usage) > 0 {
			row.PerMerged = aboutTokens(meanOf(x.usage))
		}
		if len(x.ttm) > 0 {
			slices.Sort(x.ttm)
			row.TTM = stats.Duration(time.Duration(x.ttm[len(x.ttm)/2]) * time.Second)
		}
		out = append(out, row)
	}
	note := "Usage per merged counts building and reviews of merged pull requests whose runs all reported, as the number above (work thrown away is apart)."
	if len(out) == 1 {
		note = "Only " + strings.ToLower(out[0].Name) + " agents ran in this period. " + note
	}
	switch {
	case noTier == 1:
		note += " 1 merged pull request has no known kind of agent and is left out."
	case noTier > 1:
		note += " " + strconv.Itoa(noTier) + " merged pull requests have no known kind of agent and are left out."
	}
	if len(out) == 0 && noTier == 0 {
		return nil, ""
	}
	return out, note
}

// agentUsageCell is an agent's Usage cell: its total, then per merged pull
// request (builders) or per review (reviewers); "not known" when none of
// its runs reported, "—" when it had no runs counted.
func agentUsageCell(a reportAgentUsage, merged, reviews int, reviewer bool) string {
	switch {
	case a.reported == 0 && a.unknown == 0:
		return "—"
	case a.reported == 0:
		return "not known"
	}
	cell := strings.TrimPrefix(aboutTokens(a.usage), "about ")
	switch {
	case reviewer && reviews > 0:
		cell += " · " + aboutTokens(a.usage/float64(reviews)) + " per review"
	case !reviewer && merged > 0:
		cell += " · " + aboutTokens(a.usage/float64(merged)) + " per merged"
	}
	if a.unknown > 0 {
		cell += " · from " + strconv.Itoa(a.reported) + " of " + plural(a.reported+a.unknown, "run", "runs")
	}
	return cell
}

func meanOf(xs []float64) float64 {
	var t float64
	for _, x := range xs {
		t += x
	}
	return t / float64(len(xs))
}

func medianOf(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// emptyStartsLine is Wasted work's line for the starts whose first request
// for a task found none in [from, to] (UTC dates; start_empty, #3079). It
// is "" when the count can't be read (a line in the log, none on the page).
func (s *Server) emptyStartsLine(ctx context.Context, repo string, from, to time.Time) string {
	c, _ := s.Usage.(PreventedCounter)
	if c == nil {
		return ""
	}
	groups, err := c.PreventedCounts(ctx, repo, from, to.AddDate(0, 0, 1))
	if err != nil {
		s.Log.Warn("report empty starts", "repo", repo, "err", err)
		return ""
	}
	es := stats.EmptyStartsOf(groups)
	line := "Agent starts that found no task: " + strconv.Itoa(es.NewWork+es.Unknown) + "."
	if es.Other > 0 {
		line += " Finished runs that asked for new work once more and found none: " + strconv.Itoa(es.Other) + "."
	}
	return line
}
