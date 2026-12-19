package route

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

func TestReleaseStalledGivesBackOnlyQuietClaims(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	now := t0
	leases, _ := lease.Open("")
	leases.Now = func() time.Time { return now }
	r := &Router{Leases: leases, Now: func() time.Time { return now }}
	ttl := 2 * time.Hour
	quiet, err := leases.GrantBy("o/r", "b-quiet", "token:A", "#1", []string{"a.go"}, ttl, t0)
	if err != nil {
		t.Fatal(err)
	}
	busy, err := leases.GrantBy("o/r", "b-busy", "token:B", "#2", []string{"b.go"}, ttl, t0)
	if err != nil {
		t.Fatal(err)
	}
	now = t0.Add(StalledAfter - time.Minute)
	if n, _ := leases.Seen("o/r", "b-busy", "token:B", ttl, now); n != 1 {
		t.Fatalf("seen %d claims", n)
	}
	if gone, err := r.ReleaseStalled("o/r"); err != nil || len(gone) != 0 {
		t.Fatalf("before the time: %v %v", gone, err)
	}
	now = t0.Add(StalledAfter + time.Minute)
	gone, err := r.ReleaseStalled("o/r")
	if err != nil || len(gone) != 1 || gone[0].ID != quiet.ID {
		t.Fatalf("gave back %+v %v, want only the quiet claim", gone, err)
	}
	if _, ok := leases.Get(busy.ID, now); !ok {
		t.Fatal("a run that keeps calling in lost its claim")
	}
	if _, ok := leases.Get(quiet.ID, now); ok {
		t.Fatal("the quiet claim is still held")
	}
	e, ok, err := leases.Ended(quiet.ID, now)
	if err != nil || !ok || e.Reason != lease.EndStalled {
		t.Fatalf("end record %+v %v %v, want stalled", e, ok, err)
	}
}
