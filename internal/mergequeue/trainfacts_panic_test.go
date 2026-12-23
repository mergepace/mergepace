package mergequeue

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// A read of the up-to-date rule that panics doesn't stop the server, counts
// as a failed read (not read, so the train stays off) and doesn't block the
// next read once 10 minutes have passed (#424).
func TestUpToDateReadThatPanics(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clock := &fakeClock{t: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
		u := &UpToDate{Now: clock.now}
		u.Ensure("a/b", func(context.Context, string) (bool, bool, error) { panic("test: the read broke") })
		synctest.Wait()
		if got := u.Known("a/b"); got != setupcheck.NotRead {
			t.Fatalf("after a read that panicked: %v, want NotRead", got)
		}
		clock.add(11 * time.Minute)
		u.Ensure("a/b", func(context.Context, string) (bool, bool, error) { return false, true, nil })
		synctest.Wait()
		if got := u.Known("a/b"); got != setupcheck.No {
			t.Fatalf("the read after the panic: %v, want No", got)
		}
	})
}
