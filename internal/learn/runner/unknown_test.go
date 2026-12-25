package runner

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// A repository whose saved facts can't be told without the code host is no
// failure: it is looked at again later, sooner with a trial open, which
// goes on meanwhile. Any other read that fails still is one (#1012).
func TestNotKnownIsLookedAtLater(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	notKnown := fmt.Errorf("reading: %w", ErrNotKnown)

	r, m, src := newRun(t)
	src.problems = []Problem{{Target: Target{Setting: config.TrialReviewParallel}, Source: "report:reviewer_wait"}}
	src.factErr = notKnown
	if next, err := r.Run(t.Context(), "acme/app", now); err != nil || !next.Equal(now.Add(IdleEvery)) {
		t.Fatalf("no trial open: next %v, %v; want %v and no error", next, err, now.Add(IdleEvery))
	}

	src.factErr = nil
	run(t, r, now)
	if got := m.only(t).State; got != stateTrying {
		t.Fatalf("trial is %s, want it started", got)
	}
	src.factErr = notKnown
	later := now.Add(48 * time.Hour)
	if next, err := r.Run(t.Context(), "acme/app", later); err != nil || !next.Equal(later.Add(TryingEvery)) {
		t.Fatalf("a trial open: next %v, %v; want %v and no error", next, err, later.Add(TryingEvery))
	}
	if got := m.only(t).State; got != stateTrying {
		t.Fatalf("trial is %s, want it left trying", got)
	}

	src.factErr = errors.New("the database is away")
	if _, err := r.Run(t.Context(), "acme/app", later); !errors.Is(err, src.factErr) {
		t.Fatalf("a read that failed gave %v, want its error", err)
	}
}
