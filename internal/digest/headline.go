package digest

import (
	"math"
	"strconv"

	"github.com/mergepace/mergepace/internal/stats"
)

// Keys of the six headline numbers (stats design, "Headline numbers"), in
// the order they are shown. Each page maps a key to the part of the Report
// it opens.
const (
	HeadlineMerged = "merged"
	HeadlineReady  = "ready"
	HeadlineFirst  = "first"
	HeadlineWasted = "wasted"
	HeadlineMain   = "main"
	HeadlineWait   = "wait"
)

// HeadlineRow is one headline number in words, the same on Today and in the
// digest: both are made from stats.Headline's answer by HeadlineRows, so
// the same week shows the same six values everywhere. Last is "" for the
// biggest wait, which has no number to compare. Change is "" when there is
// no comparison (too little data), else "about the same" or an arrow with
// "better" or "worse".
type HeadlineRow struct {
	Key, Label, Value, Sub, Last, Change string
}

const headlineDash = "–"

func percent(x float64) string { return strconv.Itoa(int(math.Round(x*100))) + "%" }

// greenPercent is percent for "Main was working", except that any red time shows:
// a share under 1 never rounds up to 100%.
func greenPercent(x float64) string {
	if s := percent(x); x >= 1 || s != "100%" {
		return s
	}
	return strconv.FormatFloat(math.Floor(x*1000)/10, 'f', 1, 64) + "%"
}

func perDay(p stats.HeadlinePeriod) string { return stats.PerDayWords(p.MergedPerDay) }

func headlineChange(c stats.HeadlineChange) string {
	switch c.Verdict {
	case stats.VerdictBetter, stats.VerdictWorse:
		if c.Up {
			return "↑ " + c.Verdict
		}
		return "↓ " + c.Verdict
	case stats.VerdictSame:
		return stats.VerdictSame
	}
	return ""
}

// HeadlineRows are the six headline numbers of h, this week against the
// week before, as the pages and the digest say them. Pull requests that
// ended in fewer than stats.MinEndedPulls make numbers 2 to 5 say how many
// it takes (stats.TooFewYet), never a number from too little; a week before
// with too few says so.
func HeadlineRows(h stats.HeadlineNumbers) []HeadlineRow {
	few := func(p stats.HeadlinePeriod, f func(stats.HeadlinePeriod) (value, sub string)) (string, string) {
		if p.Few {
			return p.TooFew(), ""
		}
		return f(p)
	}
	row := func(key, label string, c stats.HeadlineChange, f func(stats.HeadlinePeriod) (string, string)) HeadlineRow {
		v, sub := few(h.This, f)
		l := "too few to compare"
		if !h.Before.Few {
			l, _ = f(h.Before)
		}
		return HeadlineRow{Key: key, Label: label, Value: v, Sub: sub, Last: l, Change: headlineChange(c)}
	}
	merged := HeadlineRow{Key: HeadlineMerged, Label: "Agents' pull requests merged a day", Value: perDay(h.This), Last: perDay(h.Before), Change: headlineChange(h.Merged)}
	merged.Sub = strconv.Itoa(h.This.Merged) + " merged"
	if n := h.This.Closed; n > 0 {
		merged.Sub += ", " + strconv.Itoa(n) + " closed without merging"
	}
	rows := []HeadlineRow{merged,
		row(HeadlineReady, "From start to merged", h.Ready, func(p stats.HeadlinePeriod) (string, string) {
			if p.Merged == 0 {
				return headlineDash, ""
			}
			return stats.Duration(p.ReadyMedian) + " usual", "1 in 10 took over " + stats.Duration(p.ReadySlowest)
		}),
		row(HeadlineFirst, "Merged without a fix", h.FirstTime, func(p stats.HeadlinePeriod) (string, string) {
			if p.Merged == 0 {
				return headlineDash, ""
			}
			return percent(p.FirstTime), "no changes asked for, no failed tests"
		}),
		row(HeadlineWasted, "Runs that did nothing", h.Wasted, func(p stats.HeadlinePeriod) (string, string) {
			if p.Runs == 0 {
				return headlineDash, ""
			}
			return stats.WastedShare(p.RunsWasted, p.Runs), strconv.Itoa(p.RunsWasted) + " of " + strconv.Itoa(p.Runs) + " runs"
		}),
		row(HeadlineMain, "Main was working", h.MainGreen, func(p stats.HeadlinePeriod) (string, string) {
			sub := strconv.Itoa(p.MainBreaks) + " breaks"
			if p.MainBreaks == 1 {
				sub = "1 break"
			}
			return greenPercent(p.MainGreen), sub
		}),
	}
	wait := HeadlineRow{Key: HeadlineWait, Label: "Biggest wait, finished changes", Value: headlineDash}
	if h.Wait != nil {
		wait.Value = h.Wait.Sentence
	}
	return append(rows, wait)
}

// WeekRows is the headline rows as the digest's "This week" lines: a
// number and what is under it ("3.2 h usual (1 in 10 took over 9 h)"), last
// week's value and the change.
func WeekRows(rows []HeadlineRow) []stats.WeekRow {
	out := make([]stats.WeekRow, 0, len(rows))
	for _, r := range rows {
		v := r.Value
		if r.Sub != "" {
			v += " (" + r.Sub + ")"
		}
		out = append(out, stats.WeekRow{Label: r.Label, This: v, Last: r.Last, Change: r.Change})
	}
	return out
}
