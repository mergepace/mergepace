package operator

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeLimitOut struct {
	open   []LimitOutCase
	closed []int64
	fail   map[int64]bool
}

func (f *fakeLimitOut) OpenLimitOutCases(context.Context) ([]LimitOutCase, error) { return f.open, nil }
func (f *fakeLimitOut) CloseLimitOutCase(_ context.Context, id int64, why string, _ time.Time) (bool, error) {
	if f.fail[id] {
		return false, errors.New("database down")
	}
	if why != LimitOutClosedWhy {
		return false, errors.New("wrong why")
	}
	f.closed = append(f.closed, id)
	return true, nil
}

func TestLimitOutCauseRoundTrips(t *testing.T) {
	t.Parallel()
	c := LimitOutCause(" Acme ")
	if inst, ok := LimitOutInstallation(c); !ok || inst != "acme" {
		t.Fatalf("got %q %v from %q", inst, ok, c)
	}
	for _, other := range []string{ConnCause, "github-limit-out:", ""} {
		if _, ok := LimitOutInstallation(other); ok {
			t.Fatalf("%q read as a limit-out cause", other)
		}
	}
}

func TestCloseLimitOutClosesOnlyWhatIsOver(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
	st := &fakeLimitOut{open: []LimitOutCase{
		{ID: 1, Installation: "back", Opened: now.Add(-time.Hour)},
		{ID: 2, Installation: "still", Opened: now.Add(-10 * time.Minute)},
		{ID: 3, Installation: "unknown-new", Opened: now.Add(-10 * time.Minute)},
		{ID: 4, Installation: "unknown-old", Opened: now.Add(-LimitOutMostFor)},
	}}
	stillUntil := now.Add(20 * time.Minute)
	end := func(inst string) (time.Time, bool) {
		switch inst {
		case "back":
			return now.Add(-time.Second), true
		case "still":
			return stillUntil, true
		}
		return time.Time{}, false
	}
	next, err := CloseLimitOut(context.Background(), st, end, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.closed) != 2 || st.closed[0] != 1 || st.closed[1] != 4 {
		t.Fatalf("closed %v, want cases 1 and 4", st.closed)
	}
	if !next.Equal(stillUntil) {
		t.Fatalf("next look %v, want when the limit ends (%v)", next, stillUntil)
	}
}

func TestCloseLimitOutKeepsGoingAfterAFailureAndLooksAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
	st := &fakeLimitOut{fail: map[int64]bool{1: true}, open: []LimitOutCase{
		{ID: 1, Installation: "a", Opened: now.Add(-time.Hour)},
		{ID: 2, Installation: "b", Opened: now.Add(-time.Hour)},
	}}
	over := func(string) (time.Time, bool) { return time.Time{}, true }
	next, err := CloseLimitOut(context.Background(), st, over, now)
	if err == nil || len(st.closed) != 1 || st.closed[0] != 2 || !next.Equal(now.Add(time.Minute)) {
		t.Fatalf("got closed %v next %v err %v, want case 2 closed and another look in a minute", st.closed, next, err)
	}
	if next, err := CloseLimitOut(context.Background(), &fakeLimitOut{}, over, now); err != nil || !next.IsZero() {
		t.Fatalf("no cases: next %v err %v, want none", next, err)
	}
}
