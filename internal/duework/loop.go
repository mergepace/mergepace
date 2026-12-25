package duework

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

const (
	// loopEvery is about how often Loop looks for due work: how late a run
	// may start, and how long another copy's wake may wait. A look with
	// nothing due is one read of saved rows.
	loopEvery = 15 * time.Second
	// loopMost is the longest wait between two looks while the saved rows
	// can't be read: each failure in a row doubles it.
	loopMost = 2 * time.Minute
)

// Loop runs the due pairs of the jobs marked Loop until ctx ends, for a
// server that has CPU all the time: at most workers at once, so background
// work leaves the database's other connections to pages, and a slow job
// holds up only its own worker. Every copy runs it: a pair's lease keeps it
// to one of them. While wait says so, or can't tell, nothing runs (nil:
// never). It returns once its runs have ended.
func (s *Scheduler) Loop(ctx context.Context, workers int, wait func(context.Context) (bool, error)) {
	slots := make(chan struct{}, max(workers, 1))
	var runs sync.WaitGroup
	defer runs.Wait()
	fails := 0
	for ctx.Err() == nil {
		more, err := false, error(nil)
		safe.Step(ctx, "due work", func() { more, err = s.look(ctx, slots, &runs, wait) })
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			fails = 0
			if more {
				continue
			}
		} else {
			fails++
			if fails == 1 { // once for each time it stops working
				s.o.Log.Warn("background work couldn't be read or saved; trying again, less often until it can", "err", err)
			}
		}
		every := loopEvery
		for range min(fails, 4) {
			every *= 2
		}
		every = min(every, loopMost)
		// Half to all of it, so copies started together don't ask together.
		t := time.NewTimer(every/2 + rand.N(every/2))
		nudge := s.nudge
		if fails > 0 {
			nudge = nil // an event doesn't make a struggling database answer
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-nudge:
		}
		t.Stop()
	}
}

// look starts a run for each pair due now, waiting for a free slot before
// each, and says whether there may be more past what it read.
func (s *Scheduler) look(ctx context.Context, slots chan struct{}, runs *sync.WaitGroup, wait func(context.Context) (bool, error)) (more bool, err error) {
	if wait != nil {
		if w, err := wait(ctx); w || err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	var names []string
	for _, n := range s.names {
		if s.jobs[n].Loop {
			names = append(names, n)
		}
	}
	s.mu.Unlock()
	if len(names) == 0 {
		return false, nil
	}
	// A list that can't be read keeps its saved pairs: the rest still runs.
	syncErr := s.sync(ctx, false, names...)
	list, err := s.st.DueWork(ctx, names, s.o.Now(), s.o.MaxRead)
	if err != nil {
		return false, fmt.Errorf("due work: reading what is due: %w", err)
	}
	for _, p := range list {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return false, nil
		}
		runs.Add(1)
		safe.Go("due work", func() {
			defer runs.Done()
			defer func() { <-slots }()
			if _, _, err := s.runPair(ctx, p); err != nil && ctx.Err() == nil {
				s.o.Log.Warn("background work couldn't be saved; it runs again later", "job", p.Job, "repo", p.Repo, "err", err)
			}
		})
	}
	return len(list) >= s.o.MaxRead, syncErr
}
