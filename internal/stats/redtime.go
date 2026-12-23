package stats

import (
	"strings"
	"time"
)

// SavedBreak is a merge that broke main's tests as it is saved: main
// failed from From to To, or To is zero when no passing run was recorded.
type SavedBreak struct {
	Repo     string
	Pull     int
	From, To time.Time
}

// BreaksIn is the breaks that failed main in the period from from to now,
// in the order given, each with how long it failed inside the period:
//   - the part before the period doesn't count, and a break that ended
//     before it isn't listed;
//   - a break with no recorded end runs to now, unless main's tests passed
//     after a later break in the same repository: then it did end, nobody
//     knows when, and it isn't listed rather than counted to now.
func BreaksIn(breaks []SavedBreak, from, now time.Time) []MainBreak {
	// lastEnded is the start of each repository's newest break with an end.
	lastEnded := map[string]time.Time{}
	for _, b := range breaks {
		k := strings.ToLower(b.Repo)
		if !b.To.IsZero() && b.From.After(lastEnded[k]) {
			lastEnded[k] = b.From
		}
	}
	var out []MainBreak
	for _, b := range breaks {
		end := b.To
		if end.IsZero() {
			if last, ok := lastEnded[strings.ToLower(b.Repo)]; ok && !last.Before(b.From) {
				continue
			}
			end = now
		}
		start := maxTime(b.From, from)
		if end.After(now) {
			end = now
		}
		if end.After(start) {
			out = append(out, MainBreak{Pull: b.Pull, Failed: end.Sub(start)})
		}
	}
	return out
}
