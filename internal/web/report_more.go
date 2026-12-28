package web

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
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
	var eventReader teamEventReader
	if r, ok := s.Usage.(teamEventReader); ok {
		eventReader = r
	}
	v.MoreLines = append(stats.More(in, from, end), mergeFlowLines(ctx, s.Log, s.statsStore(), eventReader, func(since time.Time) ([]store.EndedMergeTrain, bool, error) {
		return s.trainHistoryFor(ctx, repo, since)
	}, repo, from, end, s.Now())...)
	if l, ok := attachedMoreLine(ctx, s.Launch.Store, s.Log, repo, s.Now()); ok {
		v.MoreLines = append(v.MoreLines, l)
	}
}

// attachedMoreLine is the line on files attached to the tasks handed out
// in the last 30 days (attachments design, step 1), from the facts saved
// at each hand-out: ok false without a database, when it can't be read
// or when no task was handed out (left out, never shown as 0).
func attachedMoreLine(ctx context.Context, launchers LauncherStore, log *slog.Logger, repo string, now time.Time) (stats.MoreLine, bool) {
	st, ok := launchers.(attachments.Store)
	if !ok {
		return stats.MoreLine{}, false
	}
	from := now.Add(-stats.AttachedWindow)
	saved, err := st.AttachedSince(ctx, repo, from)
	if err != nil {
		log.Warn("report: the attached files", "repo", repo, "err", err)
		return stats.MoreLine{}, false
	}
	return stats.AttachedLine(stats.CountAttached(saved, from, now.Add(time.Nanosecond)))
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

// mergeFlowLines are the Report's four numbers on how well merging flows
// (launch design, "Merge planner"), each against the period before: from saved
// pull request rows, saved events and ended trains only, no read of the code
// host. A part that can't be read leaves its numbers out, never shown as 0.
// [from, end) is the period; trains reads the ended trains since a time.
func mergeFlowLines(ctx context.Context, log *slog.Logger, x StatsStore, er teamEventReader, trains func(time.Time) ([]store.EndedMergeTrain, bool, error), repo string, from, end, now time.Time) []stats.MoreLine {
	if x == nil {
		return nil
	}
	before := from.Add(-end.Sub(from))
	rows, err := readStatsRows(ctx, x, []string{repo}, before, end.AddDate(0, 0, -1), now)
	if err != nil {
		log.Warn("report merge flow", "repo", repo, "err", err)
		return nil
	}
	in := stats.MergeFlowInput{Pulls: headlinePulls(rows.pulls)}
	if er != nil {
		if got, err := er.StatsEventsBetween(ctx, repo, before, end, nil, nil); err == nil {
			in.Events = make([]events.Event, 0, len(got))
			for _, e := range got {
				in.Events = append(in.Events, e.Event)
			}
		} else {
			log.Warn("report merge flow: the events", "repo", repo, "err", err)
		}
	}
	if ended, ok, err := trains(before); err == nil && ok {
		in.TrainsRead = true
		for _, t := range ended {
			in.Trains = append(in.Trains, stats.TrainEnd{Why: t.Why, Pulls: t.Numbers, Started: t.Started, Ended: t.Ended})
		}
	} else if err != nil {
		log.Warn("report merge flow: the trains", "repo", repo, "err", err)
	}
	return append(stats.MergeFlowLines(in, from, end), stats.InterruptedLines(in.Events, from, end)...)
}
