package launcher

import (
	"hash/fnv"
	"time"
)

// Trials: a launcher marked broken is tried again on its own (#2448), so a
// cause that went away (a fixed Mergepace bug, an outage that ended, a
// token someone renewed) doesn't need a person to press Test.

const (
	// TrialFirst is how long after a broken launcher's newest start its
	// first trial comes.
	TrialFirst = 30 * time.Minute
	// TrialEvery is the wait after each Test start (by a person or a
	// trial). It never grows and there is no daily stop (#1455): an
	// account's used-up credits can come back at any hour, and a run that
	// can't start costs nothing.
	TrialEvery = time.Hour
	// trialSpread spreads each launcher's trials over this much, by its
	// ID, so launchers marked broken at once aren't all tried at once.
	trialSpread = 5 * time.Minute
)

// TrialDue says whether a broken launcher (id) may get a trial start at
// now. starts are that launcher's starts in the last day or more, in any
// order; isTest tells which are Test starts (by a person or an earlier
// trial). The wait from the newest start is TrialEvery when that start was
// a Test, else TrialFirst, plus the launcher's own spread.
func TrialDue(id string, starts []Start, isTest func(Start) bool, now time.Time) bool {
	var newest Start
	for _, s := range starts {
		if s.At.After(newest.At) {
			newest = s
		}
	}
	if newest.At.IsZero() {
		return true
	}
	wait := TrialFirst
	if isTest(newest) {
		wait = TrialEvery
	}
	return !now.Before(newest.At.Add(wait + trialOffset(id)))
}

// trialOffset is id's place in trialSpread.
func trialOffset(id string) time.Duration {
	h := fnv.New32a()
	h.Write([]byte(id))
	return time.Duration(h.Sum32()%uint32(trialSpread/time.Second)) * time.Second
}
