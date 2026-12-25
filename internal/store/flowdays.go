package store

import (
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// FlowDay is one UTC day's flow numbers, worked out from the daily rows
// the Report reads. The trial runner and the Check answers both read
// these, so their numbers never drift apart.
type FlowDay struct {
	Day time.Time // the UTC date, at midnight
	// Whole: the day has the whole repository's row (Mergepace was
	// counting then). A day only the agents' rows have is not Whole and
	// has only Merged.
	Whole bool
	// Waits is how many times a pull request waited for the reviewer
	// agent, and WaitSeconds how long in all.
	Waits       int
	WaitSeconds int64
	// FlowSeconds is the time spent that day in every part of a task.
	FlowSeconds int64
	// Merged is how many pull requests the agents merged (accounts left
	// out, as the Report counts them).
	Merged int
	// Breaks, Reviewed and Asked are the whole row's main breaks, pull
	// requests reviewed and those with changes asked.
	Breaks, Reviewed, Asked int
}

// FlowDays turns a repository's whole rows (StatsDays) and agent rows
// (StatsAgentDays) into one FlowDay per day, in day order.
func FlowDays(whole, agents []StatsDay) []FlowDay {
	byDay := map[time.Time]*FlowDay{}
	at := func(t time.Time) *FlowDay {
		k := t.UTC().Truncate(24 * time.Hour)
		if d := byDay[k]; d != nil {
			return d
		}
		d := &FlowDay{Day: k}
		byDay[k] = d
		return d
	}
	for _, r := range whole {
		d := at(r.Day)
		d.Whole = true
		p := r.Parts[stats.PartReviewAgent]
		d.Waits, d.WaitSeconds = p.Starts, p.Seconds
		for _, part := range r.Parts {
			d.FlowSeconds += part.Seconds
		}
		d.Breaks, d.Reviewed, d.Asked = r.MainBreaks, r.PRsReviewed, r.PRsChangesAsked
	}
	for _, r := range agents {
		if !r.Account {
			at(r.Day).Merged += r.Merged
		}
	}
	out := make([]FlowDay, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b FlowDay) int { return a.Day.Compare(b.Day) })
	return out
}
