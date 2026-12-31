package livepublic

import (
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/stats"
)

// WeekOf is a period's headline numbers as the live page's facts, nil when it
// has too few ended pull requests or nothing counted, so the page leaves the
// week out rather than show 0. lost says some events of the period were lost.
func WeekOf(p stats.HeadlinePeriod, lost bool) *livepage.WeekFacts {
	if p.Few || p.Ended == 0 {
		return nil
	}
	return &livepage.WeekFacts{First: p.From, Last: p.To.AddDate(0, 0, -1), Merged: p.Merged,
		MainGreen: p.MainGreen, MainBreaks: p.MainBreaks, FirstTime: p.FirstTime,
		RunsWasted: p.RunsWasted, Runs: p.Runs, EventsLost: lost}
}
