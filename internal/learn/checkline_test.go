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

// Live is the first deploy at or after the merge within the 14 days after
// it, else the merge; no merge, no live.
func TestCheckLive(t *testing.T) {
	t.Parallel()
	m := time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)
	h := time.Hour
	for _, c := range []struct {
		name    string
		merged  time.Time
		deploys []time.Time
		want    time.Time
	}{
		{"no merge", time.Time{}, []time.Time{m}, time.Time{}},
		{"no deploy", m, nil, m},
		{"first after", m, []time.Time{m.Add(-h), m.Add(5 * h), m.Add(2 * h)}, m.Add(2 * h)},
		{"at the merge", m, []time.Time{m}, m},
		{"too late", m, []time.Time{m.Add(CheckDays*24*h + h)}, m},
		{"last day", m, []time.Time{m.Add(CheckDays * 24 * h)}, m.Add(CheckDays * 24 * h)},
	} {
		if got := CheckLive(c.merged, c.deploys); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Each number's value of a day, as the Report counts it; a day without the
// daily numbers has none, and an unknown number has none.
func TestCheckValue(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	f := CheckFacts{Day: day, Counted: true, Waits: 2, WaitSeconds: 300, FlowSeconds: 900, Merged: 3, Refused: 1}
	for number, want := range map[string]float64{NumberReviewerWait: 150, NumberTaskTime: 300, NumberMerged: 3, NumberRefused: 1} {
		if !IsCheckNumber(number) {
			t.Errorf("%s isn't a number", number)
		}
		if d := CheckValue(number, f); !d.Has || d.Value != want || !d.Day.Equal(day) {
			t.Errorf("%s: %+v, want %v", number, d, want)
		}
	}
	if d := CheckValue("lines", f); d.Has || IsCheckNumber("lines") {
		t.Errorf("unknown number: %+v", d)
	}
	quiet := CheckFacts{Day: day, Counted: true}
	if CheckValue(NumberReviewerWait, quiet).Has || CheckValue(NumberTaskTime, quiet).Has {
		t.Error("a day with no wait or merge has an average")
	}
	if d := CheckValue(NumberMerged, quiet); !d.Has || d.Value != 0 {
		t.Errorf("a counted day with no merge: %+v", d)
	}
	if d := CheckValue(NumberMerged, CheckFacts{Day: day, Merged: 3}); d.Has {
		t.Errorf("a day not counted: %+v", d)
	}
	if got := CheckValues(NumberMerged, []CheckFacts{f, quiet}); len(got) != 2 || got[0].Value != 3 || got[1].Value != 0 {
		t.Errorf("values: %+v", got)
	}
}

// The window is the 14 days before live's day and the 14 after.
func TestCheckWindow(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)
	from, to := CheckWindow(live)
	if !from.Equal(time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)) || !to.Equal(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window %v to %v", from, to)
	}
}
