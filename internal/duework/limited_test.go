package duework

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// A run refused because a service's rate limit is used up is waiting, not
// failing (#1995): it runs again once the limit resets, however often it
// was refused, and never counts towards a broken job.
func TestRateLimitIsNoFailure(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	s := newScheduler(t, db, c, "copy-a", Options{})
	var log strings.Builder
	s.o.Log = slog.New(slog.NewTextHandler(&log, nil))
	var answer error
	register(t, s, Job{Name: "facts", Repos: repos("acme/app"), Run: func(_ context.Context, _ string, now time.Time) (time.Time, error) {
		return now.Add(time.Hour), answer
	}})
	run := func(err error) Ran {
		t.Helper()
		answer = err
		rep, rerr := s.RunDue(ctx, time.Hour)
		if rerr != nil || len(rep.Ran) != 1 {
			t.Fatalf("ran %+v, %v", rep.Ran, rerr)
		}
		p, _, perr := db.DuePairOf(ctx, "facts", "acme/app")
		if perr != nil || p.Failures != rep.Ran[0].Failures || !p.Next.Equal(rep.Ran[0].Next.Truncate(time.Microsecond)) {
			t.Fatalf("saved %+v, %v; ran %+v", p, perr, rep.Ran[0])
		}
		return rep.Ran[0]
	}
	limit := func(wait time.Duration) error {
		return fmt.Errorf("reading the newest commit: %w", &integration.Error{RateLimited: true, Until: c.Now().Add(wait)})
	}

	// A real failure first: the limit neither adds to its count nor clears it.
	if r := run(errors.New("the code host answered 502")); r.Failures != 1 {
		t.Fatalf("a real failure counts %d, want 1", r.Failures)
	}
	c.Add(time.Minute)
	for i := range BrokenAfter + 1 {
		r := run(limit(20 * time.Minute))
		if r.Err == nil || r.Failures != 1 {
			t.Fatalf("refusal %d: %+v, want its error and still 1 failure", i+1, r)
		}
		if wait := r.Next.Sub(c.Now()); wait < 20*time.Minute || wait >= 20*time.Minute+limitSpread {
			t.Fatalf("refusal %d: next in %v, want just after the reset in 20 min", i+1, wait)
		}
		c.Add(20*time.Minute + limitSpread)
	}

	// A reset far away is looked at again within MaxBackoff.
	if wait := run(limit(24 * time.Hour)).Next.Sub(c.Now()); wait < DefaultMaxBackoff || wait >= DefaultMaxBackoff+limitSpread {
		t.Fatalf("a far reset: next in %v, want about %v", wait, DefaultMaxBackoff)
	}
	c.Add(DefaultMaxBackoff + limitSpread)
	if got := log.String(); strings.Contains(got, "level=ERROR") {
		t.Fatalf("a rate limit was logged as an error:\n%s", got)
	}

	// A limit that is over already explains nothing: it counts as a failure.
	if r := run(limit(-time.Minute)); r.Failures != 2 {
		t.Fatalf("a refusal after the reset counts %d, want 2", r.Failures)
	}
	c.Add(2 * time.Minute)
	if r := run(nil); r.Failures != 0 {
		t.Fatalf("a run that worked kept %d failures", r.Failures)
	}
}
