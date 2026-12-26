package pace

import (
	"slices"
	"time"
)

// JobWait is one CI job's wait for a runner: Created is when it was queued;
// Started is when a runner took it, zero while it still waits. Kind is the
// kind of runner it needs ("" when not known), opaque here: jobs of one kind
// wait in one line.
type JobWait struct {
	Created, Started time.Time
	Kind             string
}

// RunnerWaitOf is how long CI jobs wait for a runner: the median wait of all
// jobs, or of the kind of runner with the longest median when that is longer
// (of kinds with RunnerKindMin jobs or more). One median over every kind lets
// short jobs on a free runner hide a long line for a full one, and a pull
// request needs them all. ok is false when no job counts: the wait isn't
// known, and callers keep today's behaviour.
func RunnerWaitOf(jobs []JobWait, now time.Time) (wait time.Duration, ok bool) {
	var all []time.Duration
	kinds := map[string][]time.Duration{}
	for _, j := range jobs {
		w, counts := j.wait(now)
		if !counts {
			continue
		}
		all = append(all, w)
		kinds[j.Kind] = append(kinds[j.Kind], w)
	}
	if len(all) == 0 {
		return 0, false
	}
	wait = median(all)
	for _, w := range kinds {
		if len(w) >= RunnerKindMin {
			wait = max(wait, median(w))
		}
	}
	return wait, true
}

// wait is how long the job waited, or has waited so far. counts is false for
// one queued too long ago: RunnerWaitWindow, or RunnerQueuedWindow while it
// still waits.
func (j JobWait) wait(now time.Time) (w time.Duration, counts bool) {
	window, end := RunnerWaitWindow, j.Started
	if end.IsZero() {
		window, end = RunnerQueuedWindow, now
	}
	if j.Created.IsZero() || now.Sub(j.Created) > window {
		return 0, false
	}
	return max(end.Sub(j.Created), 0), true
}

// median is the middle of waits (at least one), which it sorts.
func median(waits []time.Duration) time.Duration {
	slices.Sort(waits)
	n := len(waits)
	if n%2 == 1 {
		return waits[n/2]
	}
	return (waits[n/2-1] + waits[n/2]) / 2
}
