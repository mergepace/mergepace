package stats

import (
	"math"
	"sort"
	"strconv"
	"time"
)

// HeadlineInput is the stored rows Headline reads (design, "Headline
// numbers (amendment, 2026-12-18)"): a repository's pull request rows
// (stats_pulls), runs (stats_runs) and red episodes of main (from the
// main_red events). It holds no code host data: Headline reads nothing
// else, so every page and the digest show the same values for the same
// period.
type HeadlineInput struct {
	Pulls    []Pull
	Runs     []Run
	Episodes []RedEpisode
	// FirstSuggestion is the first suggestion of the period, for "Biggest
	// wait"; nil when there is none.
	FirstSuggestion *Suggestion
}

// Verdicts of a change between two periods.
const (
	VerdictBetter = "better"
	VerdictWorse  = "worse"
	VerdictSame   = "about the same"
)

// HeadlineChangePct is the smallest change, in percent, that gets an arrow.
const HeadlineChangePct = 20

// HeadlinePeriod is the six numbers for one period [From, To).
type HeadlinePeriod struct {
	From, To time.Time
	// Ended is the agent pull requests that ended (merged or closed) in the
	// period; Merged those that merged, Closed those that closed without
	// merging.
	Ended, Merged, Closed int
	// Few is true under MinEndedPulls ended pull requests: numbers 2 to 5
	// are then "too few" and show Ended.
	Few bool
	// MergedPerDay is number 1.
	MergedPerDay float64
	// ReadyMedian and ReadySlowest are number 2: the median and the slowest
	// 10% of the task's start to merged (pr_opened to merged when the pull
	// request has no task). Zero when none merged.
	ReadyMedian, ReadySlowest time.Duration
	// FirstTime is number 3: the share (0 to 1) of merged pull requests with
	// no changes asked and no failed commit.
	FirstTime float64
	// RunsWasted of Runs is number 4: the runs that did nothing, idle and
	// silent. A pull request that closed without merging isn't one (#1576):
	// Closed counts it.
	RunsWasted, Runs int
	// MainGreen is number 5: the share (0 to 1) of the period with no open
	// red; MainBreaks the reds that began in it.
	MainGreen  float64
	MainBreaks int
}

// HeadlineChange compares a number with the period before. Verdict is ""
// (no comparison: too little data), VerdictSame, VerdictBetter or
// VerdictWorse; Up says the number rose. Both are set only at a change of
// HeadlineChangePct or more with MinEndedPulls in both periods.
type HeadlineChange struct {
	Verdict string
	Up      bool
}

// BiggestWait is number 6: the part of the period's waiting that took most.
type BiggestWait struct {
	Part     string
	Sentence string // "Waiting for the reviewer agent: 41% of waiting"
	Share    int    // percent
	// Suggestion is the period's first suggestion, or nil.
	Suggestion *Suggestion
}

// HeadlineNumbers are the six numbers of a period and the period before it.
type HeadlineNumbers struct {
	This, Before HeadlinePeriod
	// Changes of numbers 1 to 5, this period against the one before.
	Merged, Ready, FirstTime, Wasted, MainGreen HeadlineChange
	// Wait is number 6 for this period; nil when no pull request waited.
	Wait *BiggestWait
}

var waitLabels = map[string]string{
	PartAgent:        "Waiting for an agent",
	PartFreeTask:     "Waiting for a free task",
	PartTests:        "Waiting for tests",
	PartFixTests:     "Fixing failed tests",
	PartFixReview:    "Fixing after changes were asked",
	PartReviewAgent:  "Waiting for the reviewer agent",
	PartReviewPeople: "Waiting for people to approve",
	PartMerge:        "Waiting to be merged",
	PartHeld:         "Held by the rules",
}

// Headline computes the six numbers for [from, to) and for the period of the
// same length before it, from in's rows only. Pull requests count in the
// period they ended in.
func Headline(in HeadlineInput, from, to time.Time) HeadlineNumbers {
	span := to.Sub(from)
	h := HeadlineNumbers{
		This:   headlinePeriod(in, from, to),
		Before: headlinePeriod(in, from.Add(-span), from),
	}
	enough := !h.This.Few && !h.Before.Few
	h.Merged = headlineChange(float64(h.This.MergedPerDay), h.Before.MergedPerDay, enough, true)
	h.Ready = headlineChange(float64(h.This.ReadyMedian), float64(h.Before.ReadyMedian), enough, false)
	h.FirstTime = headlineChange(h.This.FirstTime, h.Before.FirstTime, enough, true)
	h.Wasted = headlineChange(ratio(h.This.RunsWasted, h.This.Runs), ratio(h.Before.RunsWasted, h.Before.Runs), enough, false)
	h.MainGreen = headlineChange(h.This.MainGreen, h.Before.MainGreen, enough, true)
	h.Wait = biggestWait(in, from, to)
	return h
}

func ratio(n, m int) float64 {
	if m == 0 {
		return 0
	}
	return float64(n) / float64(m)
}

func inPeriod(t, from, to time.Time) bool { return !t.IsZero() && !t.Before(from) && t.Before(to) }

func headlinePeriod(in HeadlineInput, from, to time.Time) HeadlinePeriod {
	p := HeadlinePeriod{From: from, To: to}
	var ready []time.Duration
	var first int
	for _, r := range in.Pulls {
		if !r.ended() || !inPeriod(r.Ended, from, to) {
			continue
		}
		p.Ended++
		if r.Outcome == OutcomeClosed {
			p.Closed++
			continue
		}
		p.Merged++
		if r.ChangesAsked == 0 && r.CommitsFailed == 0 {
			first++
		}
		if d, ok := readyToMerged(r); ok {
			ready = append(ready, d)
		}
	}
	p.Few = !EnoughData(p.Ended)
	p.MergedPerDay = PerDay(p.Merged, to.Sub(from).Hours()/24)
	p.ReadyMedian, p.ReadySlowest = durMedian(ready), durSlowest(ready)
	p.FirstTime = ratio(first, p.Merged)
	for _, r := range in.Runs {
		if !inPeriod(r.Started, from, to) {
			continue
		}
		p.Runs++
		if r.Silent || r.Idle() {
			p.RunsWasted++
		}
	}
	p.MainGreen, p.MainBreaks = mainGreen(in.Episodes, from, to)
	return p
}

// readyToMerged is a merged pull request's time from its task's start to
// merged: the sum of its parts when it has a task, else (or when no part
// was timed) from pr_opened.
func readyToMerged(r Pull) (time.Duration, bool) {
	if r.Task != "" {
		var sec float64
		for _, s := range r.Seconds {
			sec += s
		}
		if sec > 0 {
			return time.Duration(sec * float64(time.Second)), true
		}
	}
	if r.Opened.IsZero() || r.Ended.Before(r.Opened) {
		return 0, false
	}
	return r.Ended.Sub(r.Opened), true
}

func durMedian(v []time.Duration) time.Duration {
	if len(v) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// durSlowest is the slowest 10%: the value 90% of them are at or under
// (nearest rank).
func durSlowest(v []time.Duration) time.Duration {
	if len(v) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(math.Ceil(0.9*float64(len(s))))-1]
}

// mainGreen is the share of [from, to) outside a red episode, and the
// episodes that began in it. A period with no length is all green.
func mainGreen(eps []RedEpisode, from, to time.Time) (float64, int) {
	span := to.Sub(from)
	var red time.Duration
	breaks := 0
	for _, e := range eps {
		if inPeriod(e.Start, from, to) {
			breaks++
		}
		end := e.End
		if e.Open || end.IsZero() || end.After(to) {
			end = to
		}
		start := e.Start
		if start.Before(from) {
			start = from
		}
		if end.After(start) {
			red += end.Sub(start)
		}
	}
	if span <= 0 {
		return 1, breaks
	}
	return math.Max(0, 1-float64(red)/float64(span)), breaks
}

// headlineChange sets the verdict: none without data in both periods, "about
// the same" under HeadlineChangePct, else better or worse by goodIsUp. A
// number that was 0 before has no percentage, so no verdict.
func headlineChange(now, before float64, enough, goodIsUp bool) HeadlineChange {
	if !enough || before == 0 {
		return HeadlineChange{}
	}
	pct := (now - before) / before * 100
	if math.Abs(pct) < HeadlineChangePct {
		return HeadlineChange{Verdict: VerdictSame}
	}
	up := pct > 0
	c := HeadlineChange{Up: up, Verdict: VerdictWorse}
	if up == goodIsUp {
		c.Verdict = VerdictBetter
	}
	return c
}

func biggestWait(in HeadlineInput, from, to time.Time) *BiggestWait {
	sec := map[string]float64{}
	var total float64
	for _, r := range in.Pulls {
		if !r.ended() || !inPeriod(r.Ended, from, to) {
			continue
		}
		for part, s := range r.Seconds {
			if _, waiting := waitLabels[part]; waiting && s > 0 {
				sec[part] += s
				total += s
			}
		}
	}
	if total == 0 {
		return nil
	}
	best := ""
	for part, s := range sec {
		if best == "" || s > sec[best] || (s == sec[best] && part < best) {
			best = part
		}
	}
	share := int(math.Round(sec[best] / total * 100))
	return &BiggestWait{Part: best, Share: share, Suggestion: in.FirstSuggestion,
		Sentence: waitLabels[best] + ": " + strconv.Itoa(share) + "% of waiting"}
}

// TooFew words numbers 2 to 5 of a period with under MinEndedPulls ended
// pull requests.
func (p HeadlinePeriod) TooFew() string { return TooFewYet(p.Ended) }

// The words below are the one way every page and the digest say these
// numbers, so the same days never read two ways (#1576).

// TooFewYet is what a number says while only ended agent pull requests
// ended in its period, too few for EnoughData.
func TooFewYet(ended int) string {
	return "Shows after " + strconv.Itoa(MinEndedPulls) + " finished pull requests from agents (" + strconv.Itoa(ended) + " so far)"
}

// PerDay is n over days days with one decimal, 0 for no days.
func PerDay(n int, days float64) float64 {
	if days <= 0 {
		return 0
	}
	return math.Round(float64(n)/days*10) / 10
}

// PerDayWords is a PerDay number in words: "1.3 a day".
func PerDayWords(perDay float64) string {
	return strconv.FormatFloat(perDay, 'f', -1, 64) + " a day"
}

// WastedShare is the share of runs that did nothing, "33%": idle of runs,
// "" without a run.
func WastedShare(idle, runs int) string {
	if runs <= 0 {
		return ""
	}
	return strconv.Itoa((200*idle+runs)/(2*runs)) + "%"
}
