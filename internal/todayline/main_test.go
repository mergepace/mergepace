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
	list := []Merge{{1, at(23, 23)}, {2, at(24, 4)}, {3, at(24, 5)}, {4, at(24, 14)}, {5, at(24, 15)}, {5, at(24, 15)}, {6, at(24, 19)}, {7, at(24, 23)}}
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
