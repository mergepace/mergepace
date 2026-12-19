package lease

import (
	"testing"
	"time"
)

func TestReleaseStalledEndsQuietClaimsAndSaysSo(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	t0 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	clock := t0
	s.Now = func() time.Time { return clock }
	var kinds []string
	s.OnEvent = func(kind string, l Lease) { kinds = append(kinds, kind+" "+l.Task) }
	a, _ := s.GrantBy("o/r", "b-a", "token:A", "#1", []string{"a.go"}, 2*time.Hour, t0)
	s.GrantBy("o/other", "b-c", "token:C", "#3", []string{"c.go"}, 2*time.Hour, t0)
	clock = t0.Add(30 * time.Minute)
	cut := clock.Add(-20 * time.Minute)
	// A call that came in after the cut-off keeps the claim.
	if _, err := s.Renew(a.ID, 2*time.Hour, clock); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReleaseStalled("o/r", cut); err != nil || len(got) != 0 {
		t.Fatalf("renewed claim ended: %v %v", got, err)
	}
	clock = t0.Add(60 * time.Minute)
	got, err := s.ReleaseStalled("o/r", clock.Add(-20*time.Minute))
	if err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("ended %+v %v", got, err)
	}
	if len(s.Active("o/other", clock)) != 1 {
		t.Fatal("another repository's claim was touched")
	}
	e, ok, _ := s.Ended(a.ID, clock)
	if !ok || e.Reason != EndStalled || e.Task != "#1" {
		t.Fatalf("end record %+v %v", e, ok)
	}
	if kinds[len(kinds)-1] != "stalled #1" {
		t.Fatalf("events %v", kinds)
	}
	if again, _ := s.ReleaseStalled("o/r", clock); len(again) != 0 {
		t.Fatal("ended twice")
	}
}
