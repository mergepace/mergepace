package github

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A read of a repository's ID that panics doesn't stop the server: those
// waiting get "ID unknown" (never an empty ID without an error), its slot
// is given back, and the next ask reads again (#424).
func TestRepoIDsReadThatPanics(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var panics atomic.Int32
	panics.Store(maxRepoIDLoads + 1) // more than the slots: a lost slot blocks the last read
	r := &RepoIDs{Now: func() time.Time { return now }, Fetch: func(_ context.Context, owner, name string) (string, error) {
		if panics.Add(-1) >= 0 {
			panic("test: the read broke")
		}
		return "7", nil
	}}
	ctx := context.Background()
	for range maxRepoIDLoads + 1 {
		if id, err := r.Current(ctx, "acme/app"); !errors.Is(err, ErrIDUnknown) || id != "" {
			t.Fatalf("a read that panicked: %q, %v; want ErrIDUnknown", id, err)
		}
	}
	wait, cancel := context.WithTimeout(ctx, time.Minute) // only a lost slot reaches it
	defer cancel()
	if id, err := r.Current(wait, "acme/app"); err != nil || id != "7" {
		t.Fatalf("the read after the panics: %q, %v; want 7", id, err)
	}
}
