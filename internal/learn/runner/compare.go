package runner

import (
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/stats"
)

// side is one side's sums over its days.
type side struct {
	breaks, merged, undone, reviewed, asked int
	tokens                                  float64
	reported, runs                          int
}

func (s *side) add(d Day) {
	s.breaks += d.Breaks
	s.merged += d.Merged
	s.undone += d.Undone
	s.reviewed += d.Reviewed
	s.asked += d.Asked
	s.tokens += d.Tokens
	s.reported += d.RunsReported
	s.runs += d.Runs
}

// per is n over of, 0 when of is none.
func per(n float64, of int) float64 {
	if of <= 0 {
		return 0
	}
	return n / float64(of)
}

// goalValue is d's value of goal, in seconds, and whether d has one: the
// average wait for the reviewer agent on a day with a wait, or the time
// from a task's start to merged per pull request merged on a day with a
// merge.
func goalValue(goal string, d Day) (float64, bool) {
	if goal == GoalReviewerWait {
		if d.Waits <= 0 {
			return 0, false
		}
		return float64(d.WaitSeconds) / float64(d.Waits), true
	}
	if d.Merged <= 0 {
		return 0, false
	}
	return float64(d.FlowSeconds) / float64(d.Merged), true
}

// compare lays days over t's 14 days: the pairs of t's goal (goalValue)
// and the guards of each side. Days outside the trial, and a second row of the
// same day, are left out.
func compare(t learn.Trial, days []Day) ([]learn.Day, learn.Guards) {
	first := FirstDay(t)
	var byDay [learn.TrialDays]*Day
	for i := range days {
		d := &days[i]
		at := d.Day.UTC().Truncate(day)
		if at.Before(first) {
			continue
		}
		n := int(at.Sub(first) / day)
		if n < learn.TrialDays && byDay[n] == nil {
			byDay[n] = d
		}
	}
	var sides [2]side // new, old
	pairs := make([]learn.Day, learn.TrialPairs)
	for n, d := range byDay {
		if d == nil {
			continue
		}
		isNew := learn.DaySide(t.Seed, n) == learn.SideNew
		if isNew {
			sides[0].add(*d)
		} else {
			sides[1].add(*d)
		}
		wait, ok := goalValue(t.Goal, *d)
		if !ok {
			continue
		}
		p := &pairs[n/2]
		if isNew {
			p.New, p.HasNew = wait, true
		} else {
			p.Old, p.HasOld = wait, true
		}
	}
	nw, od := sides[0], sides[1]
	g := learn.Guards{
		NewBreaks: nw.breaks, OldBreaks: od.breaks,
		NewUndone: nw.undone, OldUndone: od.undone,
		NewAsked: per(float64(nw.asked), nw.reviewed), OldAsked: per(float64(od.asked), od.reviewed),
	}
	runs, reported := nw.runs+od.runs, nw.reported+od.reported
	if runs > 0 && reported*100 >= stats.TokensKnownPct*runs && nw.merged > 0 && od.merged > 0 {
		g.TokensKnown = true
		g.NewTokens, g.OldTokens = per(nw.tokens, nw.merged), per(od.tokens, od.merged)
	}
	return pairs, g
}
