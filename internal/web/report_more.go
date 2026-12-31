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
func (v *reportStatsView) moreOf(ctx context.Context, s *Server, rd *reportRead, rows statsRows, from, to time.Time) {
	repo := rd.repo
	end := to.AddDate(0, 0, 1)
	in := stats.MoreInput{Pulls: headlinePulls(rows.pulls)}
	if st, ok := s.settingsShown(ctx, repo); ok {
		in.MostAgents = st.MaxAgents
	}
	if u := v.Usage; u != nil && !u.Hidden && !u.Failed {
		if usage := s.reportUsageReader(); usage != nil {
			if days, err := usage.UsageDays(ctx, []string{repo}, from, to); err == nil {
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
	// The events of this period and the one before, as saved: the ones in
	// memory are only the newest few, so a busy repository's reverts could be
	// missed.
	before := from.Add(-end.Sub(from))
	saved, read := savedEvents(ctx, s.Usage, s.Events, s.Log, repo, before, end)
	in.Reverts, in.RevertsUnread = revertsOf(saved), !read
	v.MoreLines = append(stats.More(in, from, end), mergeFlowLines(ctx, s.Log, rd, saved, func(since time.Time) ([]store.EndedMergeTrain, bool, error) {
		return s.trainHistoryFor(ctx, repo, since)
	}, from, end)...)
	if l, ok := attachedMoreLine(ctx, s.Launch.Store, s.Log, repo, s.Now()); ok {
		v.MoreLines = append(v.MoreLines, l)
	}
}

// savedEvents are repo's events in [from, end) from the database (usage);
// without one, those in memory. read is false when neither holds the whole period.
func savedEvents(ctx context.Context, usage any, memory *events.Log, log *slog.Logger, repo string, from, end time.Time) (evs []events.Event, read bool) {
	er, ok := usage.(teamEventReader)
	if !ok {
		return memory.KeptLonger(repo), memory != nil
	}
	got, err := er.StatsEventsBetween(ctx, repo, from, end, nil, nil)
	if err != nil {
		log.Warn("report: the saved events", "repo", repo, "err", err)
		return nil, false
	}
	for _, e := range got {
		evs = append(evs, e.Event)
	}
	return evs, true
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
func mergeFlowLines(ctx context.Context, log *slog.Logger, rd *reportRead, evs []events.Event, trains func(time.Time) ([]store.EndedMergeTrain, bool, error), from, end time.Time) []stats.MoreLine {
	repo := rd.repo
	before := from.Add(-end.Sub(from))
	rows, err := rd.within(ctx, before, end.AddDate(0, 0, -1))
	if err != nil {
		log.Warn("report merge flow", "repo", repo, "err", err)
		return nil
	}
	in := stats.MergeFlowInput{Pulls: headlinePulls(rows.pulls), Events: evs}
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
