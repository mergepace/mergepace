package route

import (
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/lease"
)

// stalledRouter is a router on claims of its own with a fake clock at t0,
// its repository's leases.quiet_minutes set to quiet.
func stalledRouter(t *testing.T, quiet int) (*Router, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	clock := &now
	leases, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	leases.Now = func() time.Time { return *clock }
	cfg := config.Default()
	cfg.Leases.QuietMinutes = quiet
	return &Router{Leases: leases, Config: cfg, Now: func() time.Time { return *clock }}, clock
}

// With a quiet time set, a claim whose run hasn't called for it is given
// back with its end record; one that keeps calling in keeps its claim.
func TestReleaseStalledGivesBackOnlyQuietClaims(t *testing.T) {
	t.Parallel()
	r, clock := stalledRouter(t, 30)
	t0, ttl, quiet := *clock, 2*time.Hour, 30*time.Minute
	q, err := r.Leases.GrantBy("o/r", "b-quiet", "token:A", "#1", []string{"a.go"}, ttl, t0)
	if err != nil {
		t.Fatal(err)
	}
	busy, err := r.Leases.GrantBy("o/r", "b-busy", "token:B", "#2", []string{"b.go"}, ttl, t0)
	if err != nil {
		t.Fatal(err)
	}
	*clock = t0.Add(quiet - time.Minute)
	if n, _ := r.Leases.Seen("o/r", "b-busy", "token:B", ttl, *clock); n != 1 {
		t.Fatalf("seen %d claims", n)
	}
	if gone, err := r.ReleaseStalled("o/r"); err != nil || len(gone) != 0 {
		t.Fatalf("before the time: %v %v", gone, err)
	}
	*clock = t0.Add(quiet + time.Minute)
	gone, err := r.ReleaseStalled("o/r")
	if err != nil || len(gone) != 1 || gone[0].ID != q.ID {
		t.Fatalf("gave back %+v %v, want only the quiet claim", gone, err)
	}
	if _, ok := r.Leases.Get(busy.ID, *clock); !ok {
		t.Fatal("a run that keeps calling in lost its claim")
	}
	if _, ok := r.Leases.Get(q.ID, *clock); ok {
		t.Fatal("the quiet claim is still held")
	}
	e, ok, err := r.Leases.Ended(q.ID, *clock)
	if err != nil || !ok || e.Reason != lease.EndStalled {
		t.Fatalf("end record %+v %v %v, want stalled", e, ok, err)
	}
}

// Nothing gets looser: by default (0), and with a value Mergepace can't
// read or one longer than the claim, a claim is kept for its full length
// however long its run is quiet; so it is when the settings can't be read.
func TestReleaseStalledDefaultKeepsTheClaimsFullLength(t *testing.T) {
	t.Parallel()
	for name, quiet := range map[string]int{"default": 0, "too short": 5, "negative": -30, "longer than the claim": 600} {
		r, clock := stalledRouter(t, quiet)
		t0 := *clock
		l, err := r.Leases.Grant("o/r", "b-a", "#1", []string{"a.go"}, 2*time.Hour, t0)
		if err != nil {
			t.Fatal(err)
		}
		*clock = t0.Add(2*time.Hour - time.Minute)
		if gone, err := r.ReleaseStalled("o/r"); err != nil || len(gone) != 0 {
			t.Errorf("%s: gave back %+v %v before the claim ended", name, gone, err)
		}
		if _, ok := r.Leases.Get(l.ID, *clock); !ok {
			t.Errorf("%s: the claim was lost before its time", name)
		}
	}
	r, clock := stalledRouter(t, 30)
	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("can't read") }
	if _, err := r.Leases.Grant("o/r", "b-a", "#1", []string{"a.go"}, 2*time.Hour, *clock); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Hour)
	if gone, err := r.ReleaseStalled("o/r"); err == nil || len(gone) != 0 {
		t.Fatalf("settings unreadable: gave back %+v %v", gone, err)
	}
}
