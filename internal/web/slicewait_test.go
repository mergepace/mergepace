package web

import (
	"context"
	"errors"
	"testing"
	"time"
)

// settleBackground is the one way a web test waits for the background work
// of its server: page jobs, a slice of due work and launcher kicks. It
// fails the test if the work doesn't end before the test's deadline (#6138).
func settleBackground(t *testing.T, s *Server) {
	t.Helper()
	ctx := t.Context()
	if d, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d)
		defer cancel()
	}
	if err := s.WaitBackground(ctx); err != nil {
		t.Fatalf("background work didn't finish: %v", err)
	}
}

// #6138: WaitBackground returns only once a started job and a launcher kick
// have ended, and gives up with the context's error when ctx ends first.
func TestWaitBackground(t *testing.T) {
	t.Parallel()
	s := &Server{}

	// Nothing running: it returns at once.
	settleBackground(t, s)

	jobRelease, kickRelease := make(chan struct{}), make(chan struct{})
	kickIn, kicked := make(chan struct{}), make(chan struct{})
	s.goBackground("test job", func() { <-jobRelease })
	s.Launch.Kick = func(string) {
		close(kickIn)
		<-kickRelease
	}
	go func() {
		defer close(kicked)
		s.Launch.kick("acme/app")
	}()
	<-kickIn

	// Still running: a cancelled context ends the wait with its error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitBackground(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("with work running and ctx ended: got %v, want context.Canceled", err)
	}

	done := make(chan error, 1)
	go func() { done <- s.WaitBackground(context.Background()) }()
	close(jobRelease)
	close(kickRelease)
	<-kicked
	if err := <-done; err != nil {
		t.Fatalf("after the work ended: got %v, want nil", err)
	}
}

// #6144: WaitBackground also waits for a check the queue is running, and
// returns once it ends.
func TestWaitBackgroundChecks(t *testing.T) {
	t.Parallel()
	s := &Server{Now: time.Now}
	q := s.queue()
	key := checkKey("acme/app", 7)
	q.mu.Lock()
	q.looping = true
	q.running[key] = true
	q.mu.Unlock()

	// Still running: a cancelled context ends the wait with its error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitBackground(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("with a check running and ctx ended: got %v, want context.Canceled", err)
	}

	done := make(chan error, 1)
	go func() { done <- s.WaitBackground(context.Background()) }()
	q.mu.Lock()
	delete(q.running, key)
	q.mu.Unlock()
	s.checkEnded()
	if err := <-done; err != nil {
		t.Fatalf("after the check ended: got %v, want nil", err)
	}
}

// A saved-page read (the report's facts) left running by a view is background
// work too: WaitBackground waits for it, so the next view can't meet its
// late save (main's flaky web-2 job, TestMarkAgentCheckNotRunFromRules).
func TestWaitBackgroundWaitsForSavedPageReads(t *testing.T) {
	t.Parallel()
	s := &Server{}
	s.reportFacts.WG.Add(1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitBackground(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("with a saved-page read running: got %v, want context.Canceled", err)
	}
	s.reportFacts.WG.Done()
	settleBackground(t, s)
}
