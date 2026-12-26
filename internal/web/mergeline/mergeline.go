// Package mergeline puts the merge line into words for the Work page
// (docs/design/launch, "Merge planner", the screens): each running train
// with the minutes left, then what merges next, each pull request with its
// reason in a few words. It takes saved facts as arguments and reads
// nothing: the page's snapshot and the saved trains are all it is given.
package mergeline

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
)

// MaxNext is how many waiting pull requests the block lists before "and N
// more".
const MaxNext = 10

// MinLanded is how many landed trains the minutes left need: with fewer
// the block leaves them out rather than guess.
const MinLanded = 3

// Train is one running train, as the caller knows it from saved facts.
type Train struct {
	Number int
	// Refs is its pull requests in words ("#1431 and #1432").
	Refs string
	// State is its state in a word ("testing", "building", "merging").
	State   string
	Started time.Time
	// Typical is how long the last trains that landed ran (Median), 0
	// when unknown.
	Typical time.Duration
}

// Item is one row of the block.
type Item struct {
	// Title and Line are the row's words. Number is the pull request a
	// waiting row is about, 0 for a train.
	Title, Line string
	Number      int
}

// View is the block: running trains, then what comes next. The zero View
// is "nothing to show": the block isn't drawn.
type View struct {
	Trains []Item
	Next   []Item
	// More is "and 7 more" when more than MaxNext wait, else "".
	More string
}

// Empty says there is nothing to show.
func (v View) Empty() bool { return len(v.Trains) == 0 && len(v.Next) == 0 }

// Line is the block for trains running and next waiting at now, with wait
// the repository's merge wait. next is put in the merge line's order
// (mergequeue.Before) and each reason is the line's own words
// (Place.Why), the same as repo_status.
func Line(trains []Train, next []mergequeue.Place, now time.Time, wait time.Duration) View {
	var v View
	for _, t := range trains {
		v.Trains = append(v.Trains, Item{Title: fmt.Sprintf("Train #%d: %s %s", t.Number, t.Refs, t.State), Line: left(t, now)})
	}
	ordered := slices.Clone(next)
	slices.SortStableFunc(ordered, func(a, b mergequeue.Place) int { return mergequeue.Before(a, b, now, wait) })
	for i, p := range ordered {
		if i == MaxNext {
			v.More = "and " + strconv.Itoa(len(ordered)-MaxNext) + " more"
			break
		}
		v.Next = append(v.Next, Item{Title: "#" + strconv.Itoa(p.Number), Line: p.Why(now, wait), Number: p.Number})
	}
	return v
}

// left says how long a train has to go: the typical run minus what it has
// run, "about 6 min left"; "taking longer than usual" past that; "" when
// the typical run or the start is unknown.
func left(t Train, now time.Time) string {
	if t.Typical <= 0 || t.Started.IsZero() {
		return ""
	}
	rest := t.Typical - now.Sub(t.Started)
	if rest < time.Minute {
		return "taking longer than usual"
	}
	return fmt.Sprintf("about %d min left", int(rest/time.Minute))
}

// Median is the middle of the durations of the last trains that landed,
// 0 (unknown) with fewer than MinLanded of them. Durations of 0 or less
// are not counted.
func Median(landed []time.Duration) time.Duration {
	ds := slices.DeleteFunc(slices.Clone(landed), func(d time.Duration) bool { return d <= 0 })
	if len(ds) < MinLanded {
		return 0
	}
	slices.Sort(ds)
	return ds[len(ds)/2]
}
