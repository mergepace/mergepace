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
	cases := []struct {
		name   string
		starts []Start
		want   bool
	}{
		{"no starts", nil, true},
		{"newest start too recent", []Start{at(TrialFirst-time.Minute, "review")}, false},
		{"first trial due", []Start{at(TrialFirst+spread, "review"), at(2*time.Hour, "review")}, true},
		{"one test: wait doubles", []Start{at(TrialFirst+spread, "test")}, false},
		{"one test, doubled wait passed", []Start{at(2*TrialFirst+spread, "test")}, true},
		{"wait capped", []Start{at(TrialMaxWait+spread, "test"), at(TrialMaxWait+time.Hour, "test"), at(TrialMaxWait+2*time.Hour, "test")}, true},
		{"day's trials used", []Start{at(7*time.Hour, "test"), at(8*time.Hour, "test"), at(9*time.Hour, "test"), at(10*time.Hour, "test")}, false},
		{"older tests don't count", []Start{at(TrialFirst+spread, "review"), at(25*time.Hour, "test"), at(26*time.Hour, "test"), at(27*time.Hour, "test"), at(28*time.Hour, "test")}, true},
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
