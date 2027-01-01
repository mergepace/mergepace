package testclockcheck

import (
	"testing"
	"time"
)

// Trial only, removed in the next commit: a date that runs out in 10 days.
func TestSeededDateRunsOut(t *testing.T) {
	t.Parallel()
	if time.Now().After(time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("the pinned date ran out")
	}
}
