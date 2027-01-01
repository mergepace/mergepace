package main

import (
	"testing"
	"time"
)

// dayClockMargin is how much of the UTC day a test started by dayClock has
// left at least. Pages such as Work's "Merged today" count from midnight, so
// a test whose clock crosses it would lose what happened before it.
const dayClockMargin = 30 * time.Minute

// dayClockAt is now, or the first minute after the next UTC midnight when
// now is within dayClockMargin before it. It moves the start by at most
// dayClockMargin, so what a test saved with the real time (a sign-in that
// lasts an hour) stays valid.
func dayClockAt(now time.Time) time.Time {
	now = now.UTC()
	next := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
	if next.Sub(now) < dayClockMargin {
		return next.Add(time.Minute)
	}
	return now
}

// dayClock is a fake clock that starts now and doesn't cross UTC midnight
// in the first dayClockMargin minutes it is moved.
func dayClock() *fakeClock { return &fakeClock{t: dayClockAt(time.Now())} }

func TestDayClockAtStaysClearOfMidnight(t *testing.T) {
	t.Parallel()
	midnight := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct{ now, want time.Time }{
		"noon stays":          {midnight.Add(12 * time.Hour), midnight.Add(12 * time.Hour)},
		"just after stays":    {midnight.Add(time.Minute), midnight.Add(time.Minute)},
		"five before moves":   {midnight.Add(-5 * time.Minute), midnight.Add(time.Minute)},
		"edge moves":          {midnight.Add(-dayClockMargin + time.Second), midnight.Add(time.Minute)},
		"margin before stays": {midnight.Add(-dayClockMargin), midnight.Add(-dayClockMargin)},
	} {
		if got := dayClockAt(c.now); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
