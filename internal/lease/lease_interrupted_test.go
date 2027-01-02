package lease

import (
	"testing"
	"time"
)

// A stopped run's claim is remembered without a word to it until another
// agent continues its task; then the run is told its claim was taken over,
// days later too. The same agent going on, another task, and an end with a
// reason of its own change nothing.
func TestAStoppedRunIsToldOnceItsTaskWentOn(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	t0 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	clock := t0
	s.Now = func() time.Time { return clock }
	a, _ := s.GrantBy("o/r", "octo/b-a", "token:A", "#1", []string{"a.go"}, time.Hour, t0)
	b, _ := s.GrantBy("o/r", "octo/b-b", "token:A", "#2", []string{"b.go"}, time.Hour, t0)
	c, _ := s.GrantBy("o/r", "octo/b-c", "token:A", "#3", []string{"c.go"}, time.Hour, t0)
	clock = t0.Add(30 * time.Minute)
	if err := s.NoteInterrupted(a); err != nil {
		t.Fatal(err)
	}
	// Before its claim is given back it can still go on with it.
	if e, ok, err := s.Ended(a.ID, clock); ok || err != nil {
		t.Fatalf("told %+v %v before its task went on", e, err)
	}
	if ends, err := s.ReadEnds("o/r", clock); err != nil || len(ends) != 0 {
		t.Fatalf("ends %+v %v, want none told", ends, err)
	}
	if ends, err := s.ReadEveryEnd("o/r", clock); err != nil || len(ends) != 1 || ends[0].ID != a.ID {
		t.Fatalf("every end %+v %v, want the stopped run's", ends, err)
	}
	if n, err := s.ReleaseTaskEnded("o/r", "#3", "done", EndTaskClosed); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := s.NoteInterrupted(c); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(50 * time.Hour)
	for _, who := range []struct{ task, agent string }{{"#1", "Octo/b-a"}, {"#2", "octo/b-z"}, {"#3", "octo/b-z"}} {
		if n, err := s.WentOn("O/R", who.task, who.agent); err != nil || n != 0 {
			t.Fatalf("%+v: %d taken over, %v", who, n, err)
		}
	}
	if n, err := s.WentOn("O/R", "#1", "octo/b-z"); err != nil || n != 1 {
		t.Fatalf("%d taken over, %v; want 1", n, err)
	}
	clock = clock.Add(6 * 24 * time.Hour)
	if e, ok, err := s.Ended(a.ID, clock); err != nil || !ok || e.Reason != EndTakenOver || e.Task != "#1" || e.Holder != "token:A" {
		t.Fatalf("the stopped run is told %+v %v %v, want taken_over", e, ok, err)
	}
	if _, ok, _ := s.Ended(b.ID, clock); ok {
		t.Fatal("a claim nobody took over has an end")
	}
	clock = clock.Add(2 * 24 * time.Hour)
	if _, ok, _ := s.Ended(a.ID, clock); ok {
		t.Fatal("kept longer than a week")
	}
}

// A claim that ended as stalled keeps its reason, for as long, until its
// task goes on.
func TestAStalledRunIsToldLaterToo(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	t0 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	clock := t0
	s.Now = func() time.Time { return clock }
	a, _ := s.GrantBy("o/r", "b-a", "token:A", "#1", []string{"a.go"}, time.Hour, t0)
	clock = t0.Add(30 * time.Minute)
	if got, err := s.ReleaseStalled("o/r", clock); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if err := s.NoteInterrupted(a); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(48 * time.Hour)
	if e, ok, _ := s.Ended(a.ID, clock); !ok || e.Reason != EndStalled {
		t.Fatalf("%+v %v, want stalled two days later", e, ok)
	}
	if n, err := s.WentOn("o/r", "#1", "b-z"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if e, ok, _ := s.Ended(a.ID, clock); !ok || e.Reason != EndTakenOver {
		t.Fatalf("%+v %v, want taken_over", e, ok)
	}
	if err := s.NoteInterrupted(Lease{Repo: "o/r", Task: "#1"}); err != nil {
		t.Fatal("a claim with no ID:", err)
	}
}

// A claim given back because its computer went quiet is remembered and taken
// over like a stalled one.
func TestComputerQuietIsAStoppedRun(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	clock := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return clock }
	a, err := s.GrantBy("o/r", "b-a-s-1111", "token:A", "#1", []string{"a.go"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReleaseComputerQuiet("o/r", func(Lease) bool { return true }); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if err := s.NoteInterrupted(a); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(48 * time.Hour)
	if e, ok, _ := s.Ended(a.ID, clock); !ok || e.Reason != EndComputerQuiet {
		t.Fatalf("%+v %v, want it remembered two days later", e, ok)
	}
	if n, err := s.WentOn("o/r", "#1", "b-z"); err != nil || n != 1 {
		t.Fatalf("taken over %d %v, want 1", n, err)
	}
}
