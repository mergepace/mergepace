package usage

import (
	"sort"
	"strings"
	"time"
)

// SilentAfter is how many finished runs in a row, after one that reported,
// make a connection's token reports "stopped" (Needs you, #483).
const SilentAfter = 10

// FinishedRun is one run a connection started that has finished: its
// start's time and whether it sent a usage report. The caller passes only
// runs that called in and are older than RunLimit, so a run whose report
// may still be on its way is never counted.
type FinishedRun struct {
	Connection string // the launcher ID the run was started through
	At         time.Time
	Reported   bool
}

// Silent is a connection whose token reports stopped.
type Silent struct {
	Connection string
	// Since is when the first run after its last report was started.
	Since time.Time
	// Runs is how many finished runs came since, none with a report.
	Runs int
}

// SilentConnections finds the connections that reported before and then
// had SilentAfter or more finished runs in a row without a report. A
// connection that never reported in runs is left out (Setup covers it), and
// any report in its newest runs ends it. Decided from saved starts and
// reports only; sorted by connection.
func SilentConnections(runs []FinishedRun) []Silent {
	by := map[string][]FinishedRun{}
	for _, r := range runs {
		by[r.Connection] = append(by[r.Connection], r)
	}
	var out []Silent
	for conn, list := range by {
		sort.Slice(list, func(i, j int) bool { return list[i].At.After(list[j].At) }) // newest first
		n := 0
		for n < len(list) && !list[n].Reported {
			n++
		}
		if n >= SilentAfter && n < len(list) { // n < len: a report came before
			out = append(out, Silent{Connection: conn, Since: list[n-1].At, Runs: n})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.Compare(out[i].Connection, out[j].Connection) < 0 })
	return out
}
