package apperrors

import (
	"sort"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
)

// WouldDays is how many days back the question on Rules counts the tasks
// the saved errors would have made.
const WouldDays = 7

// KindDays is one saved kind of error as WouldMake reads it: whether it
// was ever fatal, and how often it was seen on each day (UTC,
// "2006-01-02").
type KindDays struct {
	Fatal bool
	Days  map[string]int64
}

// WouldMake says how many tasks the last WouldDays days of saved errors
// would have made under the rules that make them (internal/faults, as
// Maker uses them): a crash makes one on the first day it was seen, any
// other kind once it was seen faults.Often times, 5 or more kinds on one
// day make one task for all, and no more than faults.MaxNewADay a day.
//
// Only a count for each day is saved, not each time, so an ordinary kind
// counts when it was seen faults.Often times in a day, whether or not
// within one hour: the number is at most what the rules would have made.
// A kind that already has a task, from before the days counted, can't be
// told from the counts, so it counts too.
func WouldMake(kinds []KindDays, now time.Time) int {
	first := now.UTC().AddDate(0, 0, 1-WouldDays).Format(time.DateOnly)
	last := now.UTC().Format(time.DateOnly)
	due := map[string]int{} // day -> kinds that make a task that day
	for _, k := range kinds {
		days := make([]string, 0, len(k.Days))
		for d, n := range k.Days {
			if n > 0 && d >= first && d <= last {
				days = append(days, d)
			}
		}
		sort.Strings(days)
		var seen int64
		for _, d := range days {
			seen += k.Days[d]
			if k.Fatal || seen >= faults.Often {
				due[d]++
				break
			}
		}
	}
	total := 0
	for _, n := range due {
		if faults.OneForAll(n) {
			n = 1
		}
		total += min(n, faults.MaxNewADay)
	}
	return total
}
