package apperrors

import (
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
)

// WouldMakeDays is how many days back "how many tasks would these errors
// have made" looks (docs/design/errors/README.md, "What a person sees").
const WouldMakeDays = 7

// Seen is one saved kind of error as WouldMake reads it: whether it was
// ever fatal, and how often it was seen on each day (UTC, "2006-01-02").
// It holds only saved counts, so working out the estimate reads no
// error tool.
type Seen struct {
	Fatal bool
	Days  map[string]int64
}

// WouldMake estimates how many tasks the last WouldMakeDays days (ending
// with the day of now, UTC) would have made, from the saved counts alone.
//
// It follows the fixed rules (faults) as far as a count for each day
// allows: a kind ever fatal makes a task on the first day it was seen; any
// other kind on the first day it was seen at least faults.Often times (the
// design's "3rd time in an hour" can't be told from a day's count, so this
// is an estimate that may run high); a kind makes one task only; at most
// faults.MaxNewADay new tasks a day, the rest waiting for a later day they
// are seen on. It doesn't know which kinds already had a task, and it
// leaves out "5 or more kinds at once make one task", so it is a guide,
// never a promise.
func WouldMake(kinds []Seen, now time.Time) int {
	now = now.UTC()
	made := make([]bool, len(kinds))
	total := 0
	for back := WouldMakeDays - 1; back >= 0; back-- {
		day := now.AddDate(0, 0, -back).Format(time.DateOnly)
		room := faults.MaxNewADay
		for i, k := range kinds {
			n := k.Days[day]
			if made[i] || room == 0 || n <= 0 || (!k.Fatal && n < faults.Often) {
				continue
			}
			made[i] = true
			room--
			total++
		}
	}
	return total
}

// WouldMakeText says what WouldMake found, in the words of the question on
// Rules: how many tasks the last 7 days would have made, and that it is an
// estimate. kinds is how many kinds of error were seen in them.
func WouldMakeText(n, kinds int) string {
	switch {
	case kinds == 0:
		return "No errors have been counted in the last 7 days, so there is nothing to base an estimate on yet."
	case n == 0:
		return "In the last 7 days, errors from your app would have made no tasks. This is an estimate from the errors already counted."
	case n == 1:
		return "In the last 7 days, errors from your app would have made 1 task. This is an estimate from the errors already counted."
	}
	return "In the last 7 days, errors from your app would have made " + strconv.Itoa(n) + " tasks. This is an estimate from the errors already counted."
}

// CountedText says how many kinds of error are counted so far, for the
// connection's card on Agents.
func CountedText(kinds int) string {
	switch kinds {
	case 0:
		return "No errors counted yet. Send a test error from your tool, then reload."
	case 1:
		return "1 kind of error counted so far."
	}
	return strconv.Itoa(kinds) + " kinds of error counted so far."
}
