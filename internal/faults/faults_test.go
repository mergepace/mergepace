package faults

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func TestCrashIsDueAtOnce(t *testing.T) {
	t.Parallel()
	var s Sightings
	s.Add(t0)
	if !s.Due(t0, true) {
		t.Fatal("a crash seen once is due")
	}
	if s.Due(t0, false) {
		t.Fatal("an ordinary error seen once is not due")
	}
}

func TestOrdinaryErrorDueOnThird(t *testing.T) {
	t.Parallel()
	var s Sightings
	s.Add(t0)
	s.Add(t0.Add(10 * time.Minute))
	if s.Due(t0.Add(10*time.Minute), false) {
		t.Fatal("2nd sighting is not due")
	}
	now := t0.Add(Window - time.Second) // 3rd, just inside the hour
	s.Add(now)
	if !s.Due(now, false) {
		t.Fatal("3rd sighting inside the hour is due")
	}
}

func TestThirdOutsideWindowNotDue(t *testing.T) {
	t.Parallel()
	var s Sightings
	s.Add(t0)
	s.Add(t0.Add(30 * time.Minute))
	now := t0.Add(Window) // first is exactly an hour old
	s.Add(now)
	if s.Due(now, false) {
		t.Fatal("3rd sighting an hour after the 1st is not due")
	}
}

func TestStaleStartsAgain(t *testing.T) {
	t.Parallel()
	var s Sightings
	s.Add(t0)
	s.Add(t0)
	if fresh := s.Add(t0.Add(Window - time.Second)); fresh {
		t.Fatal("inside the window is not fresh")
	}
	later := t0.Add(2*Window - time.Second)
	if s.Due(later, true) {
		t.Fatal("nothing seen for an hour is not due, crash or not")
	}
	if fresh := s.Add(later.Add(time.Second)); !fresh {
		t.Fatal("a sighting an hour after the last starts again")
	}
	if s.Due(later.Add(time.Second), false) {
		t.Fatal("the count started again, so one sighting is not due")
	}
}

func TestFullIsDue(t *testing.T) {
	t.Parallel()
	s := Full(t0)
	if !s.Due(t0, false) {
		t.Fatal("a kind put back is due")
	}
	if s.Due(t0.Add(Window), false) {
		t.Fatal("a put-back kind is stale an hour later")
	}
}

func TestOneForAll(t *testing.T) {
	t.Parallel()
	if OneForAll(Together - 1) {
		t.Fatal("one kind fewer than Together is one task each")
	}
	if !OneForAll(Together) {
		t.Fatal("Together kinds make one task")
	}
}

func TestDayKeyLimit(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for i := range MaxNewADay {
		k, ok := DayKey(t0, i)
		if !ok || seen[k] {
			t.Fatalf("task %d: key %q ok=%v, want a new key", i, k, ok)
		}
		seen[k] = true
	}
	if _, ok := DayKey(t0, MaxNewADay); ok {
		t.Fatal("the 11th task of a day has no key")
	}
	if _, ok := DayKey(t0, -1); ok {
		t.Fatal("a negative number has no key")
	}
	a, _ := DayKey(t0, 0)
	b, _ := DayKey(t0.Add(24*time.Hour), 0)
	if a == b {
		t.Fatal("a new day has new keys")
	}
	// The day follows UTC, whatever zone the time is in.
	z := time.FixedZone("x", -5*3600)
	c, _ := DayKey(time.Date(2026, 12, 23, 22, 0, 0, 0, z), 0) // 03:00 UTC on the 24th
	if c != b {
		t.Fatalf("got %q, want the 24th's key %q", c, b)
	}
}

func TestNameHasNoTextOrLine(t *testing.T) {
	t.Parallel()
	a := Name("*errors.errorString", "internal/web/x.go:12", "web.(*Server).page", "")
	b := Name("*errors.errorString", "internal/web/x.go:99", "web.(*Server).page", "")
	if a != b {
		t.Fatalf("a moved line changes the name: %q vs %q", a, b)
	}
	if want := "*errors.errorString|internal/web/x.go|web.(*Server).page"; a != want {
		t.Fatalf("got %q, want %q", a, want)
	}
	if Name("T", "f.go", "fn", "checkout") != Name("U", "g.go", "other", " checkout ") {
		t.Fatal("the tool's own group names the kind, whatever the rest")
	}
	if Name("T", "f.go", "fn", "") == Name("T", "f.go", "other", "") {
		t.Fatal("another function is another kind")
	}
}
