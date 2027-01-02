package settings

import (
	"encoding/json"
	"testing"
	"time"
)

func utc(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC)
}

// everyDay is the hours on each weekday.
func everyDay(hours ...int) QuietHours {
	q := QuietHours{}
	for _, d := range Weekdays {
		q[d] = hours
	}
	return q
}

func TestQuietHoursJSONKeepsTodaysForm(t *testing.T) {
	t.Parallel()
	var q QuietHours
	if err := json.Unmarshal([]byte(`{"mon":[22,23],"tue":[0]}`), &q); err != nil {
		t.Fatal(err)
	}
	if !q.Quiet("mon", 22) || !q.Quiet("tue", 0) || len(q.Zones()) != 1 || q.Zones()[0] != "" {
		t.Fatalf("hours without a zone are universal time: %v", q)
	}
	out, _ := json.Marshal(q)
	if string(out) != `{"mon":[22,23],"tue":[0]}` {
		t.Fatalf("saved form changed: %s", out)
	}
}

func TestQuietHoursJSONCarriesAZone(t *testing.T) {
	t.Parallel()
	var q QuietHours
	if err := json.Unmarshal([]byte(`{"zone":"Europe/Paris","mon":[22,23]}`), &q); err != nil {
		t.Fatal(err)
	}
	if !q.Quiet("Europe/Paris|mon", 22) || q.Quiet("mon", 22) {
		t.Fatalf("hours are on the zone's clock, not universal time: %v", q)
	}
	out, _ := json.Marshal(q)
	var back QuietHours
	if err := json.Unmarshal(out, &back); err != nil || !q.Add(nil).equal(back) {
		t.Fatalf("zone doesn't round trip: %s %v", out, err)
	}
	if err := json.Unmarshal([]byte(`{"zone":3}`), &q); err == nil {
		t.Fatal("a zone that is no text must be refused")
	}
}

func (q QuietHours) equal(o QuietHours) bool {
	return !q.Loosens(o, utc(2027, 1, 1, 0, 0)) && !o.Loosens(q, utc(2027, 1, 1, 0, 0))
}

func TestQuietHoursRefusesAnUnknownZone(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"Mars/Olympus", "Local", "Europe/Paris|x"} {
		if err := InZone(zone, QuietHours{"mon": {1}}).Validate(); err == nil {
			t.Errorf("zone %q was accepted", zone)
		}
	}
	if err := InZone("Asia/Kolkata", QuietHours{"mon": {1}}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := InZone("UTC", QuietHours{"mon": {1}}).Validate(); err != nil {
		t.Fatalf("UTC is universal time: %v", err)
	}
	if err := (QuietHours{"|mon": {1}}).Validate(); err == nil {
		t.Fatal("a zone with no name was accepted")
	}
}

func TestQuietHoursZoneThatCantBeReadIsQuietAllDay(t *testing.T) {
	t.Parallel()
	q := QuietHours{"Mars/Olympus|mon": {3}}
	if !q.ValidShape() {
		t.Fatal("the hours are readable; only the zone isn't")
	}
	for _, at := range []time.Time{utc(2027, 1, 4, 12, 0), utc(2027, 1, 6, 5, 0)} {
		if !q.QuietAt(at) {
			t.Fatalf("%v should be quiet", at)
		}
	}
}

// 22:00 to 06:00 on the clock stays that all year, across a night the clocks change.
func TestQuietEndOnTheZonesClock(t *testing.T) {
	t.Parallel()
	night := []int{22, 23, 0, 1, 2, 3, 4, 5}
	for _, tc := range []struct {
		name, zone string
		// from is a moment in the night (on the zone's clock), and the
		// morning it should end at 06:00 on.
		from    [5]int
		morning [3]int
	}{
		{"winter in a zone that springs forward", "Europe/Paris", [5]int{2027, 1, 10, 22, 30}, [3]int{2027, 1, 11}},
		{"summer in the same zone", "Europe/Paris", [5]int{2027, 7, 10, 22, 30}, [3]int{2027, 7, 11}},
		{"the night the clocks go forward", "Europe/Paris", [5]int{2027, 3, 27, 23, 0}, [3]int{2027, 3, 28}},
		{"the night the clocks go back", "Europe/Paris", [5]int{2027, 10, 30, 22, 30}, [3]int{2027, 10, 31}},
		{"a zone that never changes", "Asia/Tokyo", [5]int{2027, 7, 10, 22, 0}, [3]int{2027, 7, 11}},
		{"a zone half an hour off", "Asia/Kolkata", [5]int{2027, 1, 10, 22, 0}, [3]int{2027, 1, 11}},
		{"a zone whose clocks change at midnight", "America/Santiago", [5]int{2027, 9, 4, 22, 0}, [3]int{2027, 9, 5}},
		{"a change of half an hour", "Australia/Lord_Howe", [5]int{2027, 4, 3, 22, 30}, [3]int{2027, 4, 4}},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		f := tc.from
		from := time.Date(f[0], time.Month(f[1]), f[2], f[3], f[4], 0, 0, loc)
		want := time.Date(tc.morning[0], time.Month(tc.morning[1]), tc.morning[2], 6, 0, 0, 0, loc)
		q := InZone(tc.zone, everyDay(night...))
		if got := q.QuietEnd(from); !got.Equal(want) {
			t.Errorf("%s: quiet until %v, want %v", tc.name, got.In(loc), want)
		}
		// 06:00 itself is free, and the hour before is quiet.
		if q.QuietAt(want) || !q.QuietAt(want.Add(-30*time.Minute)) {
			t.Errorf("%s: 06:00 should be the first free moment", tc.name)
		}
	}
}

func TestQuietEndNotQuietIsZero(t *testing.T) {
	t.Parallel()
	q := InZone("Europe/Paris", everyDay(22))
	if got := q.QuietEnd(utc(2027, 7, 10, 12, 0)); !got.IsZero() {
		t.Fatalf("not quiet, got %v", got)
	}
}

func TestQuietEndTwoLevelsOnDifferentClocks(t *testing.T) {
	t.Parallel()
	// Paris 22:00-06:00 ends at 04:00 UTC in summer; Tokyo 08:00-10:00 ends 01:00 UTC.
	q := InZone("Europe/Paris", everyDay(22, 23, 0, 1, 2, 3, 4, 5)).Add(InZone("Asia/Tokyo", everyDay(8, 9)))
	at := utc(2027, 7, 10, 23, 30) // Tokyo 08:30, Paris 01:30
	if got, want := q.QuietEnd(at), utc(2027, 7, 11, 4, 0); !got.Equal(want) {
		t.Fatalf("until %v, want %v", got, want)
	}
	// Where one level's quiet time is followed by the other's, the end is after both.
	r := InZone("Asia/Tokyo", everyDay(8, 9)).Add(InZone("Europe/Paris", QuietHours{"sat": {3}}))
	if got, want := r.QuietEnd(utc(2027, 7, 10, 23, 30)), utc(2027, 7, 11, 1, 0); !got.Equal(want) {
		t.Fatalf("until %v, want %v", got, want)
	}
}

func TestQuietHoursAllWeekQuietEndsInAWeek(t *testing.T) {
	t.Parallel()
	all := []int{}
	for h := range 24 {
		all = append(all, h)
	}
	q := InZone("Asia/Kolkata", everyDay(all...))
	if got, want := q.QuietEnd(utc(2027, 1, 1, 10, 20)), utc(2027, 1, 8, 10, 0); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestQuietHoursLoosensMeansNotWrittenAs(t *testing.T) {
	t.Parallel()
	now := utc(2027, 1, 1, 0, 0)
	paris := InZone("Europe/Paris", everyDay(22, 23, 0, 1, 2, 3, 4, 5))
	// The same wall-clock hours, on a clock that keeps them all year: the hours are not the same.
	if !paris.Loosens(InZone("UTC", everyDay(22, 23, 0, 1, 2, 3, 4, 5)), now) {
		t.Error("22:00 in Paris is not 22:00 UTC: freeing some of it is looser")
	}
	// Written with more hours on its own clock: never looser.
	if paris.Loosens(InZone("Europe/Paris", everyDay(21, 22, 23, 0, 1, 2, 3, 4, 5)), now) {
		t.Error("more hours on the same clock are stricter")
	}
	// A quiet part kept by another level's zone that covers it all year.
	all := []int{}
	for h := range 24 {
		all = append(all, h)
	}
	if paris.Loosens(InZone("Asia/Tokyo", everyDay(all...)), now) {
		t.Error("all day, every day is not looser than any hours")
	}
	// The same hours moved to another zone free time in part of the year at least.
	if !InZone("Europe/Paris", everyDay(22)).Loosens(InZone("Europe/London", everyDay(22)), now) {
		t.Error("London's 22:00 is not Paris's 22:00")
	}
	if QuietHours(nil).Loosens(paris, now) {
		t.Error("no hours can't be freed")
	}
	if !paris.Loosens(nil, now) {
		t.Error("removing every hour is looser")
	}
}
