package events

import (
	"testing"
	"time"
)

func TestSince(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	evs := []Event{{At: at.Add(-time.Hour)}, {At: at}, {At: at.Add(time.Hour)}}
	if got := Since(evs, at); len(got) != 2 || !got[0].At.Equal(at) {
		t.Errorf("events from the creation time on are kept, earlier ones dropped: %v", got)
	}
	if got := Since(evs, time.Time{}); len(got) != 3 {
		t.Errorf("no creation time keeps everything: %v", got)
	}
}
