package launcher

import (
	"testing"
	"time"
)

func TestTrialDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 20, 0, 0, 0, time.UTC)
	isTest := func(s Start) bool { return s.Rule == "test" }
	at := func(ago time.Duration, rule string) Start { return Start{At: now.Add(-ago), Rule: rule} }
	spread := trialOffset("l-1")
	// Credits that come back after a day are noticed within the hour (#1455).
	var hourly []Start
	for h := 1; h <= 24; h++ {
		hourly = append(hourly, at(time.Duration(h)*time.Hour+spread, "test"))
	}
	cases := []struct {
		name   string
		starts []Start
		want   bool
	}{
		{"no starts", nil, true},
		{"newest start too recent", []Start{at(TrialFirst-time.Minute, "review")}, false},
		{"first trial due", []Start{at(TrialFirst+spread, "review"), at(2*time.Hour, "review")}, true},
		{"a test under an hour ago", []Start{at(TrialEvery-time.Minute, "test")}, false},
		{"a test an hour ago", []Start{at(TrialEvery+spread, "test")}, true},
		{"a test, then a start", []Start{at(TrialFirst+spread, "review"), at(2*time.Hour, "test")}, true},
		{"a day of hourly tests", hourly, true},
		{"a day of hourly tests, the last just now", append([]Start{at(time.Minute, "test")}, hourly...), false},
	}
	for _, c := range cases {
		if got := TrialDue("l-1", c.starts, isTest, now); got != c.want {
			t.Errorf("%s: TrialDue = %v, want %v", c.name, got, c.want)
		}
	}
	if first, again := trialOffset("l-1"), trialOffset("l-1"); first >= trialSpread || first != again {
		t.Errorf("trialOffset = %s, want the same each time and under %s", trialOffset("l-1"), trialSpread)
	}
}
