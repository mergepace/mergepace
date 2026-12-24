package events

import (
	"slices"
	"strings"
	"time"
)

// StopPeriod is a time when nothing could merge in a repository: "Pause
// everything" was on, or the stop after a bad merge held merges (#5622,
// #5623), or main's tests were failing, when only the fix may merge (#6497).
type StopPeriod struct{ From, To time.Time }

// StopPeriods turns a repository's pause and merge hold events (oldest
// first, the last of each kind before the window included) into the
// periods nothing could merge, up to end: sorted and never overlapping.
// A pause ends at its Resume, or at its "until" when that came first; a
// hold ends at MergeHoldEnded or a person's MergeResumed; main failing
// lasts from a MainRed to the next MainGreen. An event it
// can't read adds no period, so merge time is never counted shorter than
// it was.
func StopPeriods(evs []Event, end time.Time) []StopPeriod {
	var out []StopPeriod
	var pause, hold, red bool
	var pauseAt, holdAt, redAt, until time.Time
	closePause := func(t time.Time) {
		if !until.IsZero() && until.Before(t) {
			t = until
		}
		if t.After(pauseAt) {
			out = append(out, StopPeriod{pauseAt, t})
		}
		pause = false
	}
	closeHold := func(t time.Time) {
		if t.After(holdAt) {
			out = append(out, StopPeriod{holdAt, t})
		}
		hold = false
	}
	for _, e := range evs {
		if pause && !until.IsZero() && !until.After(e.At) {
			closePause(until) // it ended by itself before this event
		}
		switch e.Kind {
		case PausedEverything, PauseUntilChanged:
			if !pause {
				pause, pauseAt = true, e.At
			}
			until = pauseUntil(e.Detail)
		case ResumedEverything:
			if pause {
				closePause(e.At)
			}
		case MergeHoldStarted:
			if !hold {
				hold, holdAt = true, e.At
			}
		case MergeHoldEnded, MergeResumed:
			if hold {
				closeHold(e.At)
			}
		case MainRed:
			if !red {
				red, redAt = true, e.At
			}
		case MainGreen:
			if red {
				if e.At.After(redAt) {
					out = append(out, StopPeriod{redAt, e.At})
				}
				red = false
			}
		}
	}
	if pause {
		closePause(end)
	}
	if hold {
		closeHold(end)
	}
	if red && end.After(redAt) {
		out = append(out, StopPeriod{redAt, end})
	}
	return JoinPeriods(out)
}

// StopEventKinds are the kinds StopPeriods reads.
var StopEventKinds = []string{PausedEverything, ResumedEverything, PauseUntilChanged, MergeHoldStarted, MergeHoldEnded, MergeResumed, MainRed, MainGreen}

// MainEventKinds are the kinds stats.MainRedEpisodes reads: when the tests
// on main failed and passed again, and what says why.
var MainEventKinds = []string{MainRed, MainGreen, PRMerged, AutoReverted, Flaky, PRRerunAfterMain}

// JoinPeriods sorts ps and joins the ones that overlap, so a pause and a
// hold at the same time, or a repository's own pause and its
// organization's (#5711), count once.
func JoinPeriods(ps []StopPeriod) []StopPeriod {
	slices.SortFunc(ps, func(a, b StopPeriod) int { return a.From.Compare(b.From) })
	var out []StopPeriod
	for _, p := range ps {
		if n := len(out); n > 0 && !p.From.After(out[n-1].To) {
			if p.To.After(out[n-1].To) {
				out[n-1].To = p.To
			}
			continue
		}
		out = append(out, p)
	}
	return out
}

// pauseUntil reads the "until <RFC 3339>" an event's detail holds; zero
// for a pause until a person resumes.
func pauseUntil(detail string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimPrefix(detail, "until "))
	if err != nil {
		return time.Time{}
	}
	return t
}

// Unstopped is how long of from..to the periods leave: the time that
// counts as waiting to merge.
func Unstopped(ps []StopPeriod, from, to time.Time) time.Duration {
	d := to.Sub(from)
	for _, p := range ps {
		lo, hi := p.From, p.To
		if lo.Before(from) {
			lo = from
		}
		if hi.After(to) {
			hi = to
		}
		if hi.After(lo) {
			d -= hi.Sub(lo)
		}
	}
	return max(d, 0)
}
