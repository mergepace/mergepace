package stats

// Usage rollups: the stats worker's usage rows and numbers (docs/design/
// usage/README.md, "3. Evaluate", build step U8). UsageRollup turns
// usage.Attribute and usage.Split output into the usage_runs, usage_tasks
// and usage_daily rows and the stats_pulls usage columns, and adds up the
// numbers the Report shows, each with "from N of M runs".
//
// Not known is never zero: a run with no report adds nothing to any usage
// sum (it only counts in "M"), averages and medians use reported runs only,
// and a pull request or task with any run not known is left out of them
// (its total would be too low).
//
// This package can't import the store (the store imports it), so the rows
// have the store's shapes and the caller copies them across.

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/usage"
)

// Roles a day's usage is counted under (design, "Numbers": usage by role).
const (
	UsageBuilding   = "building"
	UsageFixing     = "fixing"
	UsageReviewing  = "reviewing"
	UsageMerging    = "merging"
	UsagePlanning   = "planning"
	UsageDidNothing = "did_nothing"
)

// Kinds of work thrown away (design, "Usage on work thrown away").
const (
	ThrownGivenBack = "given_back" // the claim was given back, no pull request
	ThrownRanOut    = "ran_out"    // the claim expired, no pull request
	ThrownClosed    = "closed"     // its pull request closed without merging
	ThrownRedone    = "redone"     // the first attempt of a redone task
	ThrownDuplicate = "duplicate"  // two pull requests for one task at once
	ThrownIdle      = "did_nothing"
)

// ReviewWrongWindow is how long after a review's approval a revert, a
// broken main or a "Caused by" bug makes it a review later wrong.
const ReviewWrongWindow = 30 * 24 * time.Hour

// usageFrom is how far back a refresh rewrites usage rows: yesterday and
// today (UTC), like the stats days.
func usageFrom(now time.Time) time.Time {
	n := now.UTC()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// UsageInputs is what a repository's usage rollup reads besides its events.
type UsageInputs struct {
	// Starts are the repository's launcher starts, Reports its stored
	// usage reports (ignored ones marked; they count nowhere).
	Starts  []usage.Start
	Reports []usage.StoredReport
	// Weights gives the usage weights for a report source; nil means the
	// defaults for every source.
	Weights func(source string) usage.Weights
	// Tiers is each start's tier by lower-case start ID (the launcher's
	// tier); TaskTiers each task's tier. A missing one is "" (not known).
	Tiers     map[string]string
	TaskTiers map[string]string
	// Wider are the repository's events of the last ReviewWrongWindow
	// (they may repeat the refresh's own events): reviews later wrong
	// count approvals and trouble over that long, not only the refresh's
	// 48 hours.
	Wider []Event
}

// UsageRunRow is a usage_runs row (store.UsageRun).
type UsageRunRow struct {
	Run, Agent, Role, Tier string
	Started, Ended         time.Time // Ended is zero while it runs
	Setup, Working, Tests  int64     // seconds
	Tokens                 usage.Tokens
	Usage                  *float64 // nil when not known
	Cost                   usage.Cost
	Status                 string // usage.StatusReported, StatusPartial or StatusNotKnown
	EndReason              string
	Steps                  *int64
	Tasks                  []string
	PRs                    []int
}

// UsageTaskRow is a usage_tasks row (store.UsageTask). The estimate shown
// when the task was handed out isn't in the events yet, so it is left out.
type UsageTaskRow struct {
	Task         string
	Round        int
	Taken, Ended time.Time
	Usage        *float64 // this round's builder usage; nil when not known
	Seconds      *int64   // taken to merged; nil until merged
	ReviewRounds int
	SetAside     bool // the round's work was thrown away
	Reverted     bool
	Bugs         int // bugs that point back
	ThrownKind   string
	PR           int
	Tier         string
	Merged       bool
}

// UsageDayRow is a usage_daily row (store.UsageDay). The row with no agent,
// role, tier and model holds the repository's thrown-away usage and holds
// of the day; it never holds usage.
type UsageDayRow struct {
	Day                      time.Time // 00:00 UTC
	Agent, Role, Tier, Model string
	Usage                    *float64
	Tokens                   usage.Tokens
	RunsReported             int
	RunsNotKnown             int
	ThrownAway               map[string]float64
	Holds                    map[string][24]int
}

// UsagePullRow is a pull request's usage columns in stats_pulls
// (store.UsagePull): nil when not known.
type UsagePullRow struct {
	PR           int
	Usage        *float64
	ReviewUsage  *float64
	ReviewRounds int
}

// UsageCover says how much a number covers: "from N of M runs".
type UsageCover struct{ Reported, Runs int }

// UsageLine is a usage sum with what it covers. Usage is only of the runs
// that reported.
type UsageLine struct {
	Usage float64
	Cover UsageCover
}

// MergedUsage is the usage per merged pull request.
type MergedUsage struct {
	// Merged is the merged pull requests in the period, Counted those of
	// them whose runs all reported (the only ones the averages use).
	Merged, Counted int
	Usage           float64  // of the counted ones, their share of planning included
	Average         *float64 // nil when none counted
	Median          *float64
	// PlanningShare is added to each: planner usage per task written.
	PlanningShare float64
}

// TierNumbers is the tier comparison's line for one tier.
type TierNumbers struct {
	Tasks           int // tasks taken
	Merged          int // of them merged
	MergedShare     *float64
	ReviewRounds    *float64 // average over merged pull requests
	UsagePerMerged  *float64 // reported only
	MedianToMerge   *time.Duration
	ReviewsWrong    int
	ReviewsApproved int
}

// PlannerNumbers are the planner's line.
type PlannerNumbers struct {
	TasksWritten   int
	NeededQuestion int
	ClosedNoPR     int
	Duplicates     int
	Usage          UsageLine
	PerTask        *float64 // planner usage per task written; reported runs only
}

// LimitNumbers are the limits hit.
type LimitNumbers struct {
	Limited    int // starts a launcher refused with a 429
	PlanLimits int // runs that ended on their plan's limit
	Holds      map[string][24]int
}

// ReviewsWrong counts reviews later wrong: approved in the last
// ReviewWrongWindow, then reverted, broke main or got a "Caused by" bug
// within ReviewWrongWindow of the approval.
type ReviewsWrong struct{ Approved, Wrong int }

// UsageNumbers are the numbers of one refresh's period.
type UsageNumbers struct {
	Total        UsageLine
	ByRole       map[string]UsageLine
	ByTier       map[string]UsageLine
	ByModel      map[string]UsageLine
	ByAgent      map[string]UsageLine
	Merged       MergedUsage
	Thrown       map[string]UsageLine
	Tiers        map[string]TierNumbers
	Planner      PlannerNumbers
	Limits       LimitNumbers
	ReviewsWrong ReviewsWrong
}

// UsageRows is everything one refresh computed for usage.
type UsageRows struct {
	Repo     string
	From, To time.Time // the period the rows replace
	Runs     []UsageRunRow
	Tasks    []UsageTaskRow
	Days     []UsageDayRow
	Pulls    []UsagePullRow
	Numbers  UsageNumbers
}

// UsageStore is what the worker may also offer: reading a repository's
// usage inputs and writing its usage rows (the caller holds its lock).
type UsageStore interface {
	// UsageInputs reads repo's starts since since and its reports.
	UsageInputs(ctx context.Context, repo string, since time.Time) (UsageInputs, error)
	// SaveUsage replaces repo's usage rows for [rows.From, rows.To).
	SaveUsage(ctx context.Context, rows UsageRows) error
}

func lowerTrim(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// usageRole labels a part's role.
func usageRole(p usage.Part, r usage.Run, st usage.Start, planner bool) string {
	switch {
	case planner:
		return UsagePlanning
	case p.DidNothing():
		return UsageDidNothing
	case p.Role == usage.RoleMerger:
		return UsageMerging
	case p.Role == usage.RoleReviewer:
		return UsageReviewing
	case st.PR != 0:
		return UsageFixing
	}
	return UsageBuilding
}

// UsageRollup computes repo's usage rows and numbers as of now from its
// events (the same ones the stats read), starts, reports and tiers. The
// same inputs give the same rows. Events after now are ignored.
func UsageRollup(repo string, evs []Event, in UsageInputs, now time.Time) UsageRows {
	from := usageFrom(now)
	rows := UsageRows{Repo: repo, From: from, To: now}
	weights := func(source string) usage.Weights {
		if in.Weights != nil {
			return in.Weights(source)
		}
		return usage.DefaultWeights()
	}
	plain := make([]events.Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.After(now) {
			plain = append(plain, e.Event)
		}
	}
	slices.SortStableFunc(plain, func(a, b events.Event) int { return a.At.Compare(b.At) })
	// every adds the wider events (each event once) for the reviews later
	// wrong; the rest of the rollup reads plain.
	// every gets its own backing array, sized once, so the appends below
	// neither touch plain nor copy the whole list for each event (which
	// made this quadratic: hundreds of GB allocated on a busy repository).
	every := make([]events.Event, len(plain), len(plain)+len(in.Wider))
	copy(every, plain)
	// longEvs is evs and the wider events, each once: tasks and pull
	// requests are read from it, so a task taken days ago whose pull request
	// merges in the period still has its claim.
	longEvs := slices.Clone(evs)
	{
		seen := map[eventKey]bool{}
		for _, e := range evs {
			seen[keyOf(e)] = true
		}
		for _, e := range in.Wider {
			if k := keyOf(e); !e.At.After(now) && !seen[k] {
				seen[k] = true
				every = append(every, e.Event)
				longEvs = append(longEvs, e)
			}
		}
		slices.SortStableFunc(every, func(a, b events.Event) int { return a.At.Compare(b.At) })
	}

	planners := map[string]bool{} // lower start ID → a planner run
	for _, r := range in.Reports {
		if !r.Ignored && r.Role == "planner" && r.StartID != "" {
			planners[lowerTrim(r.StartID)] = true
		}
	}
	startOf := map[string]usage.Start{}
	for _, s := range in.Starts {
		startOf[lowerTrim(s.ID)] = s
	}

	// Usage with the weights of each run's own report source.
	runs := usage.Attribute(in.Starts, plain, in.Reports, now)
	var parts []usage.Part
	var bd usage.Breakdown
	{
		// Split takes one set of weights; runs of different sources are
		// split apart so each one uses its own.
		bySource := map[string][]usage.Run{}
		for _, r := range runs {
			bySource[r.Source] = append(bySource[r.Source], r)
		}
		pulls := map[[2]string]*usage.PullUsage{}
		tasks := map[[2]string]*usage.TaskUsage{}
		for _, src := range slices.Sorted(mapKeys(bySource)) {
			b := usage.Split(bySource[src], plain, in.Reports, weights(src), now)
			parts = append(parts, b.Parts...)
			for i := range b.Pulls {
				mergePull(pulls, b.Pulls[i])
			}
			for i := range b.Tasks {
				mergeTask(tasks, b.Tasks[i])
			}
		}
		for _, p := range pulls {
			bd.Pulls = append(bd.Pulls, *p)
		}
		for _, t := range tasks {
			bd.Tasks = append(bd.Tasks, *t)
		}
		sort.Slice(bd.Pulls, func(i, j int) bool { return bd.Pulls[i].PR < bd.Pulls[j].PR })
		sort.Slice(bd.Tasks, func(i, j int) bool { return bd.Tasks[i].Task < bd.Tasks[j].Task })
	}

	runByID := map[string]usage.Run{}
	var inPeriod []usage.Run
	for _, r := range runs {
		runByID[r.ID] = r
		if !r.Started.Before(from) {
			inPeriod = append(inPeriod, r)
		}
	}
	tierOf := func(r usage.Run) string { return in.Tiers[lowerTrim(r.ID)] }
	runUsage := func(r usage.Run) (float64, bool) { return r.Usage(weights(r.Source)) }

	// Runs rows.
	for _, r := range inPeriod {
		row := UsageRunRow{
			Run: r.ID, Agent: r.Agent, Role: r.Role, Tier: tierOf(r), Started: r.Started, Ended: r.Ended,
			Setup: int64(r.Setup.Seconds()), Working: int64(r.Working.Seconds()), Tests: int64(r.Tests.Seconds()),
			Tokens: r.Tokens, Status: r.Status, EndReason: r.End, Steps: r.Steps,
			Tasks: r.Tasks, PRs: r.PRs,
		}
		if planners[lowerTrim(r.ID)] {
			row.Role = "planner"
		}
		if r.Cost != nil {
			row.Cost = *r.Cost
		}
		if u, ok := runUsage(r); ok {
			row.Usage = &u
		}
		rows.Runs = append(rows.Runs, row)
	}

	// Days rows, and the by role, tier, model and agent numbers.
	type dayKey struct {
		day                      time.Time
		agent, role, tier, model string
	}
	days := map[dayKey]*UsageDayRow{}
	counted := map[dayKey]map[string]bool{} // runs already counted in a row
	day := func(k dayKey) *UsageDayRow {
		d := days[k]
		if d == nil {
			d = &UsageDayRow{Day: k.day, Agent: k.agent, Role: k.role, Tier: k.tier, Model: k.model}
			days[k] = d
			counted[k] = map[string]bool{}
		}
		return d
	}
	num := &rows.Numbers
	num.ByRole, num.ByTier = map[string]UsageLine{}, map[string]UsageLine{}
	num.ByModel, num.ByAgent = map[string]UsageLine{}, map[string]UsageLine{}
	add := func(m map[string]UsageLine, key string, u float64, known bool, seen map[string]bool, runID string) {
		l := m[key]
		if known {
			l.Usage += u
		}
		if !seen[key+"\x00"+runID] {
			seen[key+"\x00"+runID] = true
			l.Cover.Runs++
			if known {
				l.Cover.Reported++
			}
		}
		m[key] = l
	}
	seenBy := [4]map[string]bool{{}, {}, {}, {}}
	totalSeen := map[string]bool{}
	partsOf := map[string][]usage.Part{}
	for _, p := range parts {
		partsOf[p.Run] = append(partsOf[p.Run], p)
	}
	for _, r := range inPeriod {
		d0 := time.Date(r.Started.Year(), r.Started.Month(), r.Started.Day(), 0, 0, 0, 0, time.UTC)
		st := startOf[lowerTrim(r.ID)]
		planner := planners[lowerTrim(r.ID)]
		tier := tierOf(r)
		u, known := runUsage(r)
		if !totalSeen[r.ID] {
			totalSeen[r.ID] = true
			num.Total.Cover.Runs++
			if known {
				num.Total.Cover.Reported++
				num.Total.Usage += u
			}
		}
		if !known {
			role := UsageBuilding
			switch {
			case planner:
				role = UsagePlanning
			case !r.DidSomething && !r.Silent:
				role = UsageDidNothing
			case r.Role == usage.RoleReviewer:
				role = UsageReviewing
			case st.PR != 0:
				role = UsageFixing
			}
			k := dayKey{d0, r.Agent, role, tier, ""}
			d := day(k)
			if !counted[k][r.ID] {
				counted[k][r.ID] = true
				d.RunsNotKnown++
			}
			add(num.ByRole, role, 0, false, seenBy[0], r.ID)
			add(num.ByTier, tier, 0, false, seenBy[1], r.ID)
			add(num.ByModel, "", 0, false, seenBy[2], r.ID)
			add(num.ByAgent, r.Agent, 0, false, seenBy[3], r.ID)
			continue
		}
		rp := partsOf[r.ID]
		if len(rp) == 0 {
			// A run with usage and no part (nothing to tie it to).
			rp = []usage.Part{{Repo: r.Repo, Run: r.ID, Role: r.Role, Usage: u, Rule: usage.RuleOtherwise}}
		}
		models := modelShares(r, weights(r.Source))
		for _, p := range rp {
			role := usageRole(p, r, st, planner)
			frac := 0.0
			if u > 0 {
				frac = p.Usage / u
			} else if len(rp) > 0 {
				frac = 1 / float64(len(rp))
			}
			add(num.ByRole, role, p.Usage, true, seenBy[0], r.ID)
			add(num.ByTier, tier, p.Usage, true, seenBy[1], r.ID)
			add(num.ByAgent, r.Agent, p.Usage, true, seenBy[3], r.ID)
			for _, m := range models {
				k := dayKey{d0, r.Agent, role, tier, m.model}
				d := day(k)
				mu := p.Usage * m.share
				if d.Usage == nil {
					d.Usage = new(float64)
				}
				*d.Usage += mu
				d.Tokens = addTokens(d.Tokens, scaleTokens(m.tokens, frac))
				if !counted[k][r.ID] {
					counted[k][r.ID] = true
					d.RunsReported++
				}
				add(num.ByModel, m.model, mu, true, seenBy[2], r.ID)
			}
		}
	}

	// Pulls and tasks, from the same events the stats read.
	parts2 := Timeline(longEvs, now)
	pulls := Pulls(longEvs, parts2, now)
	rounds := Tasks(longEvs, now)
	pullOf := map[int]Pull{}
	for _, p := range pulls {
		pullOf[p.PR] = p
	}
	pu := map[int]usage.PullUsage{}
	for _, p := range bd.Pulls {
		pu[p.PR] = p
	}
	tu := map[string]usage.TaskUsage{}
	for _, t := range bd.Tasks {
		tu[lowerTrim(t.Task)] = t
	}

	// A task's tier: its own, else its first builder run's.
	taskTier := map[string]string{}
	for _, r := range runs {
		if r.Role != usage.RoleBuilder {
			continue
		}
		for _, t := range r.Tasks {
			if _, ok := taskTier[lowerTrim(t)]; !ok {
				taskTier[lowerTrim(t)] = tierOf(r)
			}
		}
	}
	for t, tier := range in.TaskTiers {
		taskTier[lowerTrim(t)] = tier
	}

	dups := duplicates(pulls)
	later := laterWrong(every)
	thrown := map[string]*UsageLine{}
	thrownAdd := func(kind string, u float64, known bool, d time.Time) {
		l := thrown[kind]
		if l == nil {
			l = &UsageLine{}
			thrown[kind] = l
		}
		l.Cover.Runs++
		if known {
			l.Cover.Reported++
			l.Usage += u
			if !d.IsZero() && !d.Before(from) {
				k := dayKey{time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC), "", "", "", ""}
				dr := day(k)
				if dr.ThrownAway == nil {
					dr.ThrownAway = map[string]float64{}
				}
				dr.ThrownAway[kind] += u
			}
		}
	}

	byTask := map[string][]TaskRound{}
	for _, r := range rounds {
		byTask[lowerTrim(r.Task)] = append(byTask[lowerTrim(r.Task)], r)
	}
	tierNums := map[string]*TierNumbers{}
	var mergedUsages []float64
	var tierUsage = map[string][]float64{}
	var tierRounds = map[string][]float64{}
	var tierToMerge = map[string][]time.Duration{}
	for key, rs := range byTask {
		t := tu[key]
		total := 0.0
		weightSum := 0.0
		for _, r := range rs {
			weightSum += r.Agent
		}
		known := t.Builder.NotKnown == 0 && t.Builder.Runs > 0
		total = t.Builder.Usage
		for i, r := range rs {
			share := 1.0 / float64(len(rs))
			if weightSum > 0 {
				share = r.Agent / weightSum
			}
			row := UsageTaskRow{Task: r.Task, Round: r.Round, Taken: r.Taken, Ended: r.Ended, PR: r.PR, Tier: taskTier[key]}
			if known {
				u := total * share
				row.Usage = &u
			}
			p, hasPR := pullOf[r.PR]
			if hasPR {
				row.ReviewRounds = pu[r.PR].Rounds
				row.Merged = p.Outcome == OutcomeMerged
				if row.Merged && !r.Taken.IsZero() {
					s := int64(p.Ended.Sub(r.Taken).Seconds())
					row.Seconds = &s
				}
				row.Reverted = later.reverted[r.PR]
				row.Bugs = later.bugs[strconv.Itoa(r.PR)] + later.bugs[strings.TrimPrefix(r.Task, "#")]
			}
			// What kind of work thrown away this round was, if any.
			switch {
			case r.Outcome == TaskGivenBack:
				row.ThrownKind = ThrownGivenBack
			case r.Outcome == TaskRanOut:
				row.ThrownKind = ThrownRanOut
			case hasPR && dups[r.PR]:
				row.ThrownKind = ThrownDuplicate
			case hasPR && p.Outcome == OutcomeClosed && i < len(rs)-1:
				row.ThrownKind = ThrownRedone
			case hasPR && p.Outcome == OutcomeClosed:
				row.ThrownKind = ThrownClosed
			}
			row.SetAside = row.ThrownKind != ""
			end := r.Ended
			if end.IsZero() {
				end = r.Taken
			}
			// Only work that ended (or was taken) in the period counts.
			if row.ThrownKind != "" && !end.IsZero() && !end.Before(from) {
				var u float64
				if row.Usage != nil {
					u = *row.Usage
				}
				thrownAdd(row.ThrownKind, u, row.Usage != nil, end)
			}
			// A pull request that merged in the period counts too, even when
			// the task was taken earlier.
			mergedNow := hasPR && row.Merged && !p.Ended.IsZero() && !p.Ended.Before(from)
			if !r.Taken.Before(from) || (!r.Ended.IsZero() && !r.Ended.Before(from)) || mergedNow {
				rows.Tasks = append(rows.Tasks, row)
			}
			// Tier comparison: tasks taken in the period.
			if !r.Taken.IsZero() && !r.Taken.Before(from) {
				tn := tierNums[row.Tier]
				if tn == nil {
					tn = &TierNumbers{}
					tierNums[row.Tier] = tn
				}
				tn.Tasks++
				if row.Merged {
					tn.Merged++
					tierRounds[row.Tier] = append(tierRounds[row.Tier], float64(row.ReviewRounds))
					if row.Seconds != nil {
						tierToMerge[row.Tier] = append(tierToMerge[row.Tier], time.Duration(*row.Seconds)*time.Second)
					}
					if p := pu[r.PR]; p.Total().Complete() && p.Total().Runs > 0 {
						tierUsage[row.Tier] = append(tierUsage[row.Tier], p.Total().Usage)
					}
				}
			}
		}
	}
	// Idle runs: usage of runs that did nothing.
	for _, p := range parts {
		if !p.DidNothing() {
			continue
		}
		r := runByID[p.Run]
		if r.Started.Before(from) || planners[lowerTrim(r.ID)] {
			continue
		}
		thrownAdd(ThrownIdle, p.Usage, true, r.Started)
	}
	for _, r := range inPeriod {
		if planners[lowerTrim(r.ID)] || r.DidSomething || r.Silent {
			continue
		}
		if _, known := runUsage(r); !known {
			thrownAdd(ThrownIdle, 0, false, time.Time{})
		}
	}
	num.Thrown = map[string]UsageLine{}
	for k, l := range thrown {
		num.Thrown[k] = *l
	}

	// Planner.
	pl := &num.Planner
	for _, r := range inPeriod {
		if !planners[lowerTrim(r.ID)] {
			continue
		}
		pl.Usage.Cover.Runs++
		if u, ok := runUsage(r); ok {
			pl.Usage.Cover.Reported++
			pl.Usage.Usage += u
		}
	}
	prCount := map[string]bool{}
	for _, e := range plain {
		if e.Kind == events.PROpened && e.Task != "" {
			prCount[lowerTrim(e.Task)] = true
		}
	}
	seenTask := map[string]bool{}
	for _, e := range plain {
		if e.At.Before(from) {
			continue
		}
		switch e.Kind {
		case events.TaskSeen:
			if k := lowerTrim(e.Task); k != "" && !seenTask[k] {
				seenTask[k] = true
				pl.TasksWritten++
			}
		case events.TaskQuestion:
			if strings.HasPrefix(strings.TrimSpace(e.Detail), "set") {
				pl.NeededQuestion++
			}
		case events.IssueClosed:
			if !prCount[lowerTrim(e.Task)] {
				pl.ClosedNoPR++
			}
			if strings.HasPrefix(strings.TrimSpace(e.Detail), "duplicate") {
				pl.Duplicates++
			}
		}
	}
	if pl.TasksWritten > 0 && pl.Usage.Cover.Reported > 0 {
		v := pl.Usage.Usage / float64(pl.TasksWritten)
		pl.PerTask = &v
	}

	// Merged pull requests, with their share of planning.
	m := &num.Merged
	if pl.PerTask != nil {
		m.PlanningShare = *pl.PerTask
	}
	for _, p := range pulls {
		if p.Outcome != OutcomeMerged || p.Ended.Before(from) {
			continue
		}
		m.Merged++
		t := pu[p.PR].Total()
		if t.Complete() && t.Runs > 0 {
			m.Counted++
			v := t.Usage + m.PlanningShare
			m.Usage += v
			mergedUsages = append(mergedUsages, v)
		}
	}
	if m.Counted > 0 {
		avg := m.Usage / float64(m.Counted)
		m.Average = &avg
		m.Median = median(mergedUsages)
	}

	// Tier comparison.
	for tier, tn := range tierNums {
		if tn.Tasks > 0 {
			s := float64(tn.Merged) / float64(tn.Tasks)
			tn.MergedShare = &s
		}
		tn.ReviewRounds = mean(tierRounds[tier])
		tn.UsagePerMerged = mean(tierUsage[tier])
		if d := tierToMerge[tier]; len(d) > 0 {
			slices.Sort(d)
			v := d[len(d)/2]
			if len(d)%2 == 0 {
				v = (d[len(d)/2-1] + d[len(d)/2]) / 2
			}
			tn.MedianToMerge = &v
		}
	}

	// Reviews later wrong: approved reviews, then a revert, a broken main
	// or a "Caused by" bug within the window.
	approvedPR := map[int]time.Time{}
	for _, e := range every {
		if e.Kind == events.Approved && e.PR != 0 {
			if _, ok := approvedPR[e.PR]; !ok {
				approvedPR[e.PR] = e.At
			}
		}
	}
	for pr, at := range approvedPR {
		if at.Before(now.Add(-ReviewWrongWindow)) {
			continue
		}
		wrong := later.wrongWithin(pr, at)
		num.ReviewsWrong.Approved++
		if wrong {
			num.ReviewsWrong.Wrong++
		}
		if p, ok := pullOf[pr]; ok {
			tier := taskTier[lowerTrim(p.Task)]
			tn := tierNums[tier]
			if tn == nil {
				tn = &TierNumbers{}
				tierNums[tier] = tn
			}
			tn.ReviewsApproved++
			if wrong {
				tn.ReviewsWrong++
			}
		}
	}
	num.Tiers = map[string]TierNumbers{}
	for tier, tn := range tierNums {
		num.Tiers[tier] = *tn
	}

	// Limits hit.
	lim := &num.Limits
	lim.Holds = map[string][24]int{}
	for _, s := range in.Starts {
		if s.Fire == "limited" && !s.Started.Before(from) && !s.Started.After(now) {
			lim.Limited++
			addHold(lim.Holds, "rate_limited", s.Started)
		}
	}
	for _, r := range in.Reports {
		if r.Ignored || r.ReceivedAt.Before(from) || r.ReceivedAt.After(now) {
			continue
		}
		if r.End == "plan_limit" && r.Kind != "snapshot" {
			lim.PlanLimits++
		}
	}
	for _, e := range plain {
		if e.At.Before(from) {
			continue
		}
		code := ""
		switch e.Kind {
		case events.StartHeld:
			code, _, _ = strings.Cut(strings.TrimSpace(e.Detail), " ")
		case events.TaskAsked:
			if c, _, _ := strings.Cut(strings.TrimSpace(e.Detail), " "); strings.HasPrefix(c, "usage_") {
				code = c
			}
		}
		if code != "" {
			h := lim.Holds[code]
			h[e.At.UTC().Hour()]++
			lim.Holds[code] = h
			d := time.Date(e.At.Year(), e.At.Month(), e.At.Day(), 0, 0, 0, 0, time.UTC)
			dr := day(dayKey{d, "", "", "", ""})
			if dr.Holds == nil {
				dr.Holds = map[string][24]int{}
			}
			dh := dr.Holds[code]
			dh[e.At.UTC().Hour()]++
			dr.Holds[code] = dh
		}
	}

	// Pull rows: usage of each pull request that has a row (the caller
	// writes only existing stats_pulls rows).
	for _, p := range pulls {
		if p.Opened.Before(from.AddDate(0, 0, -30)) && p.Ended.Before(from) && !p.Ended.IsZero() {
			continue
		}
		x, ok := pu[p.PR]
		if !ok {
			continue
		}
		row := UsagePullRow{PR: p.PR, ReviewRounds: x.Rounds}
		if t := x.Total(); t.Complete() && t.Runs > 0 {
			u := t.Usage
			row.Usage = &u
		}
		if x.Review.Complete() && x.Review.Runs > 0 {
			u := x.Review.Usage
			row.ReviewUsage = &u
		}
		rows.Pulls = append(rows.Pulls, row)
	}

	keys := make([]dayKey, 0, len(days))
	for k := range days {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if !a.day.Equal(b.day) {
			return a.day.Before(b.day)
		}
		return strings.Join([]string{a.agent, a.role, a.tier, a.model}, "\x00") < strings.Join([]string{b.agent, b.role, b.tier, b.model}, "\x00")
	})
	for _, k := range keys {
		rows.Days = append(rows.Days, *days[k])
	}
	sort.Slice(rows.Tasks, func(i, j int) bool {
		a, b := rows.Tasks[i], rows.Tasks[j]
		if a.Task != b.Task {
			return a.Task < b.Task
		}
		return a.Round < b.Round
	})
	return rows
}

// addHold counts a hold that has no event of its own (a launcher's 429) in
// the by hour counts.
func addHold(holds map[string][24]int, code string, at time.Time) {
	h := holds[code]
	h[at.UTC().Hour()]++
	holds[code] = h
}

type modelShare struct {
	model  string
	share  float64
	tokens usage.Tokens
}

// modelShares splits a run's usage across the models it reports (by each
// model's own usage); a run with no per-model counts is one share of "".
func modelShares(r usage.Run, w usage.Weights) []modelShare {
	if len(r.Models) == 0 {
		return []modelShare{{"", 1, r.Tokens}}
	}
	var total float64
	us := make([]float64, len(r.Models))
	for i, m := range r.Models {
		us[i] = usage.Usage(usage.Report{Tokens: m.Tokens}, w)
		total += us[i]
	}
	out := make([]modelShare, 0, len(r.Models))
	for i, m := range r.Models {
		s := 1 / float64(len(r.Models))
		if total > 0 {
			s = us[i] / total
		}
		out = append(out, modelShare{m.Model, s, m.Tokens})
	}
	return out
}

func scaleTokens(t usage.Tokens, f float64) usage.Tokens {
	sc := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		v := int64(float64(*p)*f + 0.5)
		return &v
	}
	return usage.Tokens{Read: sc(t.Read), Written: sc(t.Written), CacheRead: sc(t.CacheRead), CacheWrite: sc(t.CacheWrite), Reasoning: sc(t.Reasoning)}
}

// addTokens adds b to a, a count known in either one staying known.
func addTokens(a, b usage.Tokens) usage.Tokens {
	ad := func(x, y *int64) *int64 {
		switch {
		case x == nil && y == nil:
			return nil
		case x == nil:
			v := *y
			return &v
		case y == nil:
			v := *x
			return &v
		}
		v := *x + *y
		return &v
	}
	return usage.Tokens{Read: ad(a.Read, b.Read), Written: ad(a.Written, b.Written), CacheRead: ad(a.CacheRead, b.CacheRead),
		CacheWrite: ad(a.CacheWrite, b.CacheWrite), Reasoning: ad(a.Reasoning, b.Reasoning)}
}

func mergePull(m map[[2]string]*usage.PullUsage, p usage.PullUsage) {
	k := [2]string{lowerTrim(p.Repo), strconv.Itoa(p.PR)}
	x := m[k]
	if x == nil {
		c := p
		m[k] = &c
		return
	}
	x.Builder.Usage += p.Builder.Usage
	x.Builder.Runs += p.Builder.Runs
	x.Builder.NotKnown += p.Builder.NotKnown
	x.Review.Usage += p.Review.Usage
	x.Review.Runs += p.Review.Runs
	x.Review.NotKnown += p.Review.NotKnown
	x.Merge.Usage += p.Merge.Usage
	x.Merge.Runs += p.Merge.Runs
	x.Merge.NotKnown += p.Merge.NotKnown
}

func mergeTask(m map[[2]string]*usage.TaskUsage, t usage.TaskUsage) {
	k := [2]string{lowerTrim(t.Repo), lowerTrim(t.Task)}
	x := m[k]
	if x == nil {
		c := t
		m[k] = &c
		return
	}
	x.Builder.Usage += t.Builder.Usage
	x.Builder.Runs += t.Builder.Runs
	x.Builder.NotKnown += t.Builder.NotKnown
}

func mapKeys[V any](m map[string]V) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// duplicates finds the pull requests that were duplicate work: two pull
// requests of one task open at the same time, the ones that didn't merge
// (all but the first when none did).
func duplicates(pulls []Pull) map[int]bool {
	by := map[string][]Pull{}
	for _, p := range pulls {
		if p.Task != "" {
			by[lowerTrim(p.Task)] = append(by[lowerTrim(p.Task)], p)
		}
	}
	out := map[int]bool{}
	for _, list := range by {
		if len(list) < 2 {
			continue
		}
		slices.SortFunc(list, func(a, b Pull) int { return a.Opened.Compare(b.Opened) })
		overlap := map[int]bool{}
		for i := range list {
			for j := i + 1; j < len(list); j++ {
				if list[i].Ended.IsZero() || list[j].Opened.Before(list[i].Ended) {
					overlap[list[i].PR], overlap[list[j].PR] = true, true
				}
			}
		}
		first := true
		for _, p := range list {
			if !overlap[p.PR] {
				continue
			}
			if p.Outcome != OutcomeMerged && (!first || anyMerged(list, overlap)) {
				out[p.PR] = true
			}
			first = false
		}
	}
	return out
}

func anyMerged(list []Pull, among map[int]bool) bool {
	for _, p := range list {
		if among[p.PR] && p.Outcome == OutcomeMerged {
			return true
		}
	}
	return false
}

// eventKey says which event is which: its database ID, or, with none, what
// it holds.
type eventKey struct {
	id                 int64
	at                 time.Time
	kind, task, detail string
	pr                 int
}

func keyOf(e Event) eventKey {
	if e.ID != 0 {
		return eventKey{id: e.ID}
	}
	return eventKey{at: e.At, kind: e.Kind, task: e.Task, detail: e.Detail, pr: e.PR}
}

// later is what happened to pull requests afterwards.
type later struct {
	reverted map[int]bool
	bugs     map[string]int // by the number a "Caused by" line names
	// at: when each kind of trouble was recorded, by pull request number.
	at map[int][]time.Time
}

// laterWrong reads the reverts, broken mains and "Caused by" lines in evs.
func laterWrong(evs []events.Event) later {
	l := later{reverted: map[int]bool{}, bugs: map[string]int{}, at: map[int][]time.Time{}}
	for _, e := range evs {
		switch e.Kind {
		case events.PRReverts:
			if n, err := strconv.Atoi(strings.TrimSpace(e.Detail)); err == nil {
				l.reverted[n] = true
				l.at[n] = append(l.at[n], e.At)
			}
		case events.AutoReverted, events.MergeUndone:
			// A revert Mergepace opened as a pull request: PR is the
			// merge it undid.
			if e.PR > 0 {
				l.reverted[e.PR] = true
				l.at[e.PR] = append(l.at[e.PR], e.At)
			}
		case events.MainRed:
			if e.PR != 0 {
				l.at[e.PR] = append(l.at[e.PR], e.At)
			}
		case events.TaskCausedBy:
			d := strings.TrimSpace(e.Detail)
			l.bugs[d]++
			if n, err := strconv.Atoi(d); err == nil {
				l.at[n] = append(l.at[n], e.At)
			}
		}
	}
	return l
}

// wrongWithin says whether pull request pr, approved at at, was reverted,
// broke main or got a bug pointing back within ReviewWrongWindow.
func (l later) wrongWithin(pr int, at time.Time) bool {
	for _, t := range l.at[pr] {
		if !t.Before(at) && t.Sub(at) <= ReviewWrongWindow {
			return true
		}
	}
	return false
}

func mean(v []float64) *float64 {
	if len(v) == 0 {
		return nil
	}
	var s float64
	for _, x := range v {
		s += x
	}
	s /= float64(len(v))
	return &s
}

func median(v []float64) *float64 {
	if len(v) == 0 {
		return nil
	}
	s := slices.Clone(v)
	slices.Sort(s)
	m := s[len(s)/2]
	if len(s)%2 == 0 {
		m = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return &m
}
