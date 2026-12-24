package jobwatch

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)

func names(l []Late) []string {
	var out []string
	for _, x := range l {
		out = append(out, x.Name)
	}
	return out
}

// The case we had: a job that never ran once is late after its time.
func TestNeverRanIsLate(t *testing.T) {
	t.Parallel()
	w := New()
	w.Expect("token report", 7*24*time.Hour, t0)
	if l := w.Late(t0.Add(20 * 24 * time.Hour)); len(l) != 0 {
		t.Fatalf("late before 3 paces: %v", l)
	}
	l := w.Late(t0.Add(21 * 24 * time.Hour))
	if len(l) != 1 || l[0].Name != "token report" || !l[0].Since.Equal(t0) || l[0].Quiet != 21*24*time.Hour {
		t.Fatalf("late = %+v", l)
	}
}

func TestMinimumAndFinishResets(t *testing.T) {
	t.Parallel()
	w := New()
	w.Expect("sweep", time.Minute, t0)
	if l := w.Late(t0.Add(MinLate - time.Second)); len(l) != 0 {
		t.Fatalf("a one-minute job is late before the minimum: %v", l)
	}
	if l := w.Late(t0.Add(MinLate)); len(l) != 1 {
		t.Fatalf("not late at the minimum: %v", l)
	}
	w.Done("sweep", t0.Add(MinLate))
	if l := w.Late(t0.Add(MinLate + time.Minute)); len(l) != 0 {
		t.Fatalf("late right after it finished: %v", l)
	}
	// An older finish never moves the last one back.
	w.Done("sweep", t0)
	if l := w.Late(t0.Add(MinLate + 10*time.Minute)); len(l) != 0 {
		t.Fatalf("an older finish made it late: %v", l)
	}
}

func TestNotExpectedIsNeverLate(t *testing.T) {
	t.Parallel()
	w := New()
	w.Done("unknown", t0)
	w.Expect("off", 0, t0)
	w.Expect("on", time.Hour, t0)
	w.Expect("on", 0, t0) // turned off
	if l := w.Late(t0.Add(1000 * time.Hour)); len(l) != 0 {
		t.Fatalf("late = %v", l)
	}
	if n := w.Names(); len(n) != 0 {
		t.Fatalf("names = %v", n)
	}
}

func TestExpectAgainKeepsFinish(t *testing.T) {
	t.Parallel()
	w := New()
	w.Expect("a", time.Hour, t0)
	w.Done("a", t0.Add(10*time.Hour))
	w.Expect("a", time.Hour, t0.Add(11*time.Hour))
	if l := w.Late(t0.Add(12 * time.Hour)); len(l) != 0 {
		t.Fatalf("late = %v", l)
	}
	w.Expect("b", time.Hour, t0)
	got := names(w.Late(t0.Add(14 * time.Hour)))
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("late = %v", got)
	}
}
