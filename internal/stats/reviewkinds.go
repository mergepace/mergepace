package stats

import "github.com/mergepace/mergepace/internal/wording"

// KindWindowDays is how far back the Reviewers panel counts what a kind
// found, and KindIdleReads how many pull requests a kind reads without
// asking for one change before the panel offers to turn it off
// (docs/design/kinds/README.md, "Who reviews what").
const (
	KindWindowDays = 30
	KindIdleReads  = 50
)

// KindFound is what one kind of reviewer did in the window, from saved
// starts and saved change requests.
type KindFound struct{ Read, Asked int }

// Line says it in words for the kind's row: "read 12 pull requests, asked
// for a change 2 times in 30 days", or that it has not read any yet.
func (k KindFound) Line() string {
	if k.Read == 0 && k.Asked == 0 {
		return "no pull request read in 30 days"
	}
	return "read " + wording.Count(k.Read, "pull request", "pull requests") + ", asked for a change " +
		wording.Count(k.Asked, "time", "times") + " in 30 days"
}

// Idle reports whether the kind read KindIdleReads pull requests and found
// nothing: the panel then offers Turn off.
func (k KindFound) Idle() bool { return k.Read >= KindIdleReads && k.Asked == 0 }

// IdleAdvice is the sentence on a kind's panel when Idle: the next step, who
// does it. Turning it off is looser, so the panel asks "Looser:" first.
func (k KindFound) IdleAdvice(name string) string {
	return name + " read " + wording.Count(k.Read, "pull request", "pull requests") + " in 30 days and asked for no change. If you don't need it, press Turn off."
}
