package todayline

import (
	"slices"
	"time"
)

// Merge is one merged pull request, when it merged and its title ("" when
// not kept).
type Merge struct {
	PR    int
	At    time.Time
	Title string
}

// lastShown is how many of the newest merges main lists.
const lastShown = 3

// MergedToday is how many pull requests merged since midnight in zone (UTC
// when nil), and the newest three, however old. A pull request in list
// twice counts once.
func MergedToday(list []Merge, now time.Time, zone *time.Location) (n int, last []Merge) {
	list = Newest(list, now)
	day := Midnight(now, zone)
	for _, m := range list {
		if !m.At.Before(day) {
			n++
		}
	}
	return n, list[:min(len(list), lastShown)]
}

// Midnight is the start of now's day in zone (UTC when nil).
func Midnight(now time.Time, zone *time.Location) time.Time {
	if zone == nil {
		zone = time.UTC
	}
	y, m, d := now.In(zone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, zone)
}

// Newest is list without the merges after now, each pull request once, the
// newest first.
func Newest(list []Merge, now time.Time) []Merge {
	out := make([]Merge, 0, len(list))
	seen := map[int]int{} // where each pull request is in out
	for _, m := range slices.SortedStableFunc(slices.Values(list), func(a, b Merge) int { return b.At.Compare(a.At) }) {
		if m.PR <= 0 || m.At.After(now) {
			continue
		}
		if i, ok := seen[m.PR]; ok {
			if out[i].Title == "" {
				out[i].Title = m.Title
			}
			continue
		}
		seen[m.PR] = len(out)
		out = append(out, m)
	}
	return out
}
