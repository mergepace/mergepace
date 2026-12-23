package web

import (
	"context"
	"testing"
)

// A saved-page read that starts a background job after WaitBackground began
// must not race with it: a WaitGroup at zero gets its first Add while
// another goroutine is already in Wait only when the wait doesn't hold back
// for the reads that start jobs (main's web-4 failure, run 51267477797).
func TestWaitBackgroundReadStartsJob(t *testing.T) {
	t.Parallel()
	s := &Server{}
	s.live.WG.Add(1)

	done := make(chan error, 1)
	go func() { done <- s.WaitBackground(context.Background()) }()

	release := make(chan struct{})
	s.goBackground("started by a read", func() { <-release })
	s.live.WG.Done()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("got %v, want nil", err)
	}
}
