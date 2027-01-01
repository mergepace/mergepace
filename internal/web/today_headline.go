package web

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// headlineFor is the six headline numbers of a repository's last 7 days
// against the 7 before (stats design, "Headline numbers"): the one place
// Today and the digest get them, from stored rows and saved events only.
// It reads nothing from the code host. ok is false without a database or
// when the rows can't be read.
func (s *Server) headlineFor(ctx context.Context, repo string, now time.Time) (stats.HeadlineNumbers, bool) {
	x := s.statsStore()
	if x == nil {
		return stats.HeadlineNumbers{}, false
	}
	return s.headlineOver(ctx, &reportRead{x: x, repo: repo, now: now}, weekDays)
}

// headlineOver is the six headline numbers of rd's repository's last days
// days against the same number of days before: Today and the digest ask for
// a week, the Report for the period its person picked, and the same days
// give the same numbers on each.
func (s *Server) headlineOver(ctx context.Context, rd *reportRead, days int) (stats.HeadlineNumbers, bool) {
	from, to := statsPeriod(days, rd.now)
	end := to.AddDate(0, 0, 1) // the period ends with today
	rows, err := rd.within(ctx, from.AddDate(0, 0, -days), to)
	if err != nil {
		s.Log.Warn("headline numbers", "repo", rd.repo, "err", err)
		return stats.HeadlineNumbers{}, false
	}
	in := stats.HeadlineInput{Pulls: headlinePulls(rows.pulls), Runs: headlineRuns(rows.agents)}
	if s.Events != nil {
		in.Episodes = rd.episodes(ctx, s, from.AddDate(0, 0, -days))
	}
	return stats.Headline(in, from, end), true
}

// headlinePulls are the stored pull request rows as Headline reads them.
func headlinePulls(rows []store.StatsPull) []stats.Pull {
	out := make([]stats.Pull, 0, len(rows))
	for _, r := range rows {
		p := stats.Pull{Repo: r.Repo, PR: r.PR, Task: r.Task, Agent: r.Agent, Opened: r.Opened, Ended: r.Ended,
			Outcome: r.Outcome, ChangesAsked: r.ChangesAsked, CommitsFailed: r.CommitsFailed,
			Seconds: map[string]float64{}, Started: map[string]int{}}
		for name, part := range r.Parts {
			p.Seconds[name] = float64(part.Seconds)
			p.Started[name] = part.Starts
		}
		out = append(out, p)
	}
	return out
}

// headlineRuns are the stored runs of each day as Headline reads them, from
// the same agents' day rows (accounts left out) as Wasted work and the
// Agents table: one run for each counted, silent or idle as the day says.
func headlineRuns(agents []store.StatsDay) []stats.Run {
	var out []stats.Run
	for _, d := range agents {
		if d.Account || d.Agent == "" {
			continue
		}
		for i := range d.Runs {
			r := stats.Run{Repo: d.Repo, Started: d.Day.UTC(), DidSomething: true}
			switch {
			case i < d.RunsSilent:
				r.Silent = true
			case i < runIdleOf(d):
				r.DidSomething = false
			}
			out = append(out, r)
		}
	}
	return out
}

// headlineHref is the part of the Report each headline number opens (stats
// design: 1 the merged list, 2 where the time went, 3 review rounds, 4
// wasted work, 5 tests on main, 6 the suggestion).
func headlineHref(repo, key string) string {
	return weekrows.At(repoPath(repo), weekDays, headlineAnchor(key))
}

// headlineAnchor is the id of the Report's part a headline number opens.
func headlineAnchor(key string) string {
	return map[string]string{
		digest.HeadlineMerged: "numbers", digest.HeadlineReady: "time", digest.HeadlineFirst: "change",
		digest.HeadlineWasted: "waste", digest.HeadlineMain: "mainred", digest.HeadlineWait: "suggestion-card",
	}[key]
}

// headlineTiles are the six rows as Today's tiles. A tile says what is
// under its number, then the 7 days before's value and the change.
func headlineTiles(repo string, h stats.HeadlineNumbers) []weekTile {
	return headlineTilesFor(h, "the 7 days before", func(key string) string { return headlineHref(repo, key) })
}

// headlineTilesFor is the six rows as tiles, each against the period named
// by before ("the 7 days before") and opening href(key): the
// one place Today and the Report make their tiles.
func headlineTilesFor(h stats.HeadlineNumbers, before string, href func(key string) string) []weekTile {
	var out []weekTile
	for _, r := range digest.HeadlineRows(h) {
		t := weekTile{Num: r.Value, Label: r.Label, Href: href(r.Key), Bad: strings.HasSuffix(r.Change, "worse")}
		t.Words = r.Key == digest.HeadlineWait && h.Wait != nil
		if h.This.Few && r.Value == h.This.TooFew() { // a sentence, not a number
			t.Num, t.Hint = "–", r.Value
			out = append(out, t)
			continue
		}
		sub := []string{}
		if r.Sub != "" {
			sub = append(sub, r.Sub)
		}
		if r.Last != "" {
			sub = append(sub, "vs. "+before+": "+r.Last)
		}
		if r.Change != "" {
			sub = append(sub, r.Change)
		}
		t.Hint = strings.Join(sub, " · ")
		out = append(out, t)
	}
	return out
}

// digestWeek is the digest's "This week": weeklyReview's suggestions and
// note with the six headline numbers (headlineFor, the same Today shows for
// the same 7 days) in place of its numbers. The tokens row, when there is
// one, follows them. ok is false when the week can't be read: no row rather
// than a different number.
func (s *Server) digestWeek(ctx context.Context, repo string, withUsage bool, link func(string) string) (*digest.Week, bool) {
	w, ok := s.weeklyReview(ctx, repo, withUsage, link)
	if !ok || len(w.Numbers) == 0 {
		return w, ok
	}
	h, ok := s.headlineFor(ctx, repo, s.Now())
	if !ok {
		return nil, false
	}
	rows := digest.WeekRows(digest.HeadlineRows(h))
	for _, r := range w.Numbers {
		if r.Label == stats.WeekTokensLabel {
			rows = slices.Insert(rows, min(2, len(rows)), r)
		}
	}
	w.Numbers = rows
	return w, true
}
