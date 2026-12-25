package todayline

import (
	"testing"
	"time"
)

// Merged today starts at midnight where the person is; the newest three are
// listed, however old, and one merge seen twice counts once.
func TestMerges(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC) // 15:00 at UTC-5, 05:00 on the 25th at UTC+9
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 30, 0, 0, time.UTC) }
	list := []Merge{{PR: 1, At: at(23, 23)}, {PR: 2, At: at(24, 4)}, {PR: 3, At: at(24, 5)}, {PR: 4, At: at(24, 14)}, {PR: 5, At: at(24, 15)}, {PR: 5, At: at(24, 15)}, {PR: 6, At: at(24, 19)}, {PR: 7, At: at(24, 23)}}
	for _, c := range []struct {
		zone *time.Location
		want int
	}{
		{nil, 5},                               // UTC: 2 to 6 (7 is ahead of now)
		{time.FixedZone("behind", -5*3600), 4}, // from 05:00 UTC: 3 to 6
		{time.FixedZone("ahead", 9*3600), 2},   // from 15:00 UTC: 5 and 6
	} {
		n, last := MergedToday(list, now, c.zone)
		if n != c.want {
			t.Errorf("%v: %d merged today, want %d", c.zone, n, c.want)
		}
		if len(last) != 3 || last[0].PR != 6 || last[1].PR != 5 || last[2].PR != 4 {
			t.Errorf("%v: newest = %+v, want 6, 5, 4", c.zone, last)
		}
	}
}

// Of a merge seen twice, the title is kept whichever has it.
func TestNewestKeepsTheTitle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	for _, list := range [][]Merge{{{PR: 5, At: now}, {PR: 5, At: now, Title: "Roles"}}, {{PR: 5, At: now, Title: "Roles"}, {PR: 5, At: now}}} {
		if got := Newest(list, now); len(got) != 1 || got[0].Title != "Roles" {
			t.Errorf("newest = %+v", got)
		}
	}
}
