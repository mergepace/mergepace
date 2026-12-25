package web

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

// moreOf fills the Report's "More" lines (stats design, "Under More") from
// the stored rows and saved events: nothing is read from the code host.
// Numbers that aren't recorded (test minutes, free tasks left, commits by
// people) are left to the lines to hide.
func (v *reportStatsView) moreOf(ctx context.Context, s *Server, repo string, rows statsRows, from, to time.Time) {
	end := to.AddDate(0, 0, 1)
	in := stats.MoreInput{Pulls: headlinePulls(rows.pulls)}
	if s.Events != nil {
		in.Reverts = revertsOf(s.Events.KeptLonger(repo))
	}
	if st, ok := s.settingsShown(ctx, repo); ok {
		in.MostAgents = st.MaxAgents
	}
	if u := v.Usage; u != nil && !u.Hidden && !u.Failed {
		if rd := s.reportUsageReader(); rd != nil {
			if days, err := rd.UsageDays(ctx, []string{repo}, from, to); err == nil {
				for _, d := range days {
					in.RunsReported += d.RunsReported
					in.Runs += d.RunsReported + d.RunsNotKnown
				}
				for _, t := range u.Tiers {
					if t.PerMerged != "" && t.PerMerged != "—" && t.PerMerged != "not known" {
						in.Tiers = append(in.Tiers, stats.MoreTier{Name: t.Name, PerMerged: t.PerMerged})
					}
				}
				v.MoreSetupAt = u.SetupAt
			}
		}
	}
	v.MoreLines = stats.More(in, from, end)
}

// revertsOf are the merged reverts in evs: a pull request opened as a revert
// ("Reverts #41") counts when it merged, and Mergepace's own revert (by itself or
// by "Undo this merge") counts when it was made. Only numbers are read, never text.
func revertsOf(evs []events.Event) []stats.Revert {
	mergedAt := map[int]time.Time{}
	for _, e := range evs {
		if e.Kind == events.PRMerged {
			mergedAt[e.PR] = e.At
		}
	}
	var out []stats.Revert
	for _, e := range evs {
		switch e.Kind {
		case events.PRReverts:
			n, err := strconv.Atoi(strings.TrimSpace(e.Detail))
			if at, ok := mergedAt[e.PR]; ok && err == nil && n > 0 {
				out = append(out, stats.Revert{Undone: n, At: at})
			}
		case events.AutoReverted, events.MergeUndone:
			// Mergepace opened the revert as a pull request: it counts
			// when it was made (#960).
			if e.PR > 0 {
				out = append(out, stats.Revert{Undone: e.PR, At: e.At})
			}
		}
	}
	return out
}
