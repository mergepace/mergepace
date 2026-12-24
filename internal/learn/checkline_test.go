package learn

import (
	"strings"
	"testing"
	"time"
)

func TestParseCheck(t *testing.T) {
	t.Parallel()
	af := []string{"idea", "agent-found"}
	cases := []struct {
		name   string
		labels []string
		body   string
		want   Check
		ok     bool
	}{
		{"down", af, "What I saw.\nCheck: reviewer wait should go down\n", Check{NumberReviewerWait, true}, true},
		{"up, case, dot", af, "check: Merged should go up.", Check{NumberMerged, false}, true},
		{"underscore", af, "Check: task_time should go down", Check{NumberTaskTime, true}, true},
		{"no label", []string{"idea"}, "Check: merged should go up", Check{}, false},
		{"unknown number", af, "Check: my bonus should go up", Check{}, false},
		{"other direction", af, "Check: merged should go sideways", Check{}, false},
		{"inside a sentence", af, "Please Check: merged should go up now", Check{}, false},
		{"first valid wins", af, "Check: nope should go up\nCheck: refused should go down\nCheck: merged should go up", Check{NumberRefused, true}, true},
	}
	for _, c := range cases {
		got, ok := ParseCheck(c.labels, c.body)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestCheckDueIn(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	due := CheckDue(live)
	if want := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC); !due.Equal(want) {
		t.Fatalf("due %v, want %v", due, want)
	}
	since, now := due.Add(-2*time.Hour), due.Add(time.Hour)
	if !CheckDueIn(live, since, now) {
		t.Error("due between the previous start and now: want it given")
	}
	if CheckDueIn(live, now, now.Add(time.Hour)) {
		t.Error("due before the previous start: it was given then, not again")
	}
	if CheckDueIn(live, since, due.Add(-time.Minute)) || CheckDueIn(time.Time{}, since, now) {
		t.Error("not due yet, or no live time: not given")
	}
}

func series(live time.Time, before, after float64, nb, na int) []CheckDay {
	d0 := live.UTC().Truncate(24 * time.Hour)
	var out []CheckDay
	for i := 1; i <= nb; i++ {
		out = append(out, CheckDay{d0.AddDate(0, 0, -i), before, true})
	}
	for i := 1; i <= na; i++ {
		out = append(out, CheckDay{d0.AddDate(0, 0, i), after, true})
	}
	return out
}

func TestEvaluateCheck(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	down, up := Check{NumberReviewerWait, true}, Check{NumberMerged, false}
	cases := []struct {
		name string
		c    Check
		days []CheckDay
		want string
	}{
		{"down and went down", down, series(live, 100, 60, 14, 14), CheckBetter},
		{"down but went up", down, series(live, 100, 150, 14, 14), CheckWorse},
		{"up and went up", up, series(live, 10, 13, 14, 14), CheckBetter},
		{"small move", down, series(live, 100, 90, 14, 14), CheckNoChange},
		{"too few days after", down, series(live, 100, 10, 14, 6), CheckNoChange},
		{"too few days before", down, series(live, 100, 10, 3, 14), CheckNoChange},
		{"no days", down, nil, CheckNoChange},
		{"zero before", down, series(live, 0, 10, 14, 14), CheckNoChange},
	}
	for _, c := range cases {
		if got := EvaluateCheck(c.c, live, c.days); got.Answer != c.want {
			t.Errorf("%s: %q, want %q (%+v)", c.name, got.Answer, c.want, got)
		}
	}
	// The day it went live and days further out are in neither side.
	days := append(series(live, 100, 60, 14, 14), CheckDay{live, 1, true}, CheckDay{live.AddDate(0, 0, 20), 1000, true}, CheckDay{live.AddDate(0, 0, -20), 1000, true})
	if r := EvaluateCheck(down, live, days); r.BeforeDays != 14 || r.AfterDays != 14 || r.Before != 100 || r.After != 60 {
		t.Errorf("outside days counted: %+v", r)
	}
}

func TestCheckWordsNeverSaysCaused(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, a := range []float64{60, 100, 150} {
		w := CheckWords(EvaluateCheck(Check{NumberReviewerWait, true}, live, series(live, 100, a, 14, 14)))
		if strings.Contains(w, "caused by") || strings.Contains(w, "worked") || !strings.Contains(w, "100") {
			t.Errorf("words %q", w)
		}
	}
	if w := CheckWords(EvaluateCheck(Check{NumberMerged, false}, live, series(live, 100, 150, 14, 14))); !strings.Contains(w, "looks better") || !strings.Contains(w, "not proof") {
		t.Errorf("words %q", w)
	}
}
