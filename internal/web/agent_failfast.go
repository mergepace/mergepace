package web

import (
	"context"
	"errors"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
)

// A worker whose agent ends within agentFailFast of its start, with its
// claim still held and nothing pushed, gives the claim back saying so
// (release with ended_fast, #6509). The give-back says the agent is
// broken, not the task, so it doesn't count toward setting the task aside.
// Two such runs in a row from one worker key hold the key
// (store.DB.FastEndedWorkerKeys, workhub_sweep.go).

// agentFailFast is how soon after its start an agent's end counts as
// "ended at once" (the worker uses the same time).
const agentFailFast = savedfacts.FastEnd

// fastEndGrace is how far past agentFailFast a claim may be and still have
// its give-back believed: the worker's clock and a slow call make up the
// rest. A claim held longer than this counts as any other give-back, so an
// agent can't use the flag to keep a task it can't do from being set aside.
const fastEndGrace = 3 * time.Minute

// noteEndedFast marks held's give-back as one from an agent that ended at
// once, when the caller says so and the claim is young enough to believe it.
func (s *Server) noteEndedFast(held lease.Lease, endedFast bool) {
	if !endedFast || held.Task == "" {
		return
	}
	if s.Now().Sub(held.Granted) > agentFailFast+fastEndGrace {
		return
	}
	s.Router.NoteFastEnd(held.Repo, held.Task)
}

// FastEndKeys reads which worker keys' last two runs ended at once (usage
// end ended_fast; store.DB.FastEndedWorkerKeys), each with the time of the
// newer report. The launcher store implements it with a database; without
// it, no key is held for it.
type FastEndKeys interface {
	FastEndedWorkerKeys(ctx context.Context, since time.Time) (map[string]time.Time, error)
}

// fastEndHold is how long a worker key whose last two runs ended at once
// gets no work, counted from the newer report. Then it gets one start
// again: if that one ends at once too, it is held again (the worker backs
// off for as long itself).
const fastEndHold = time.Hour

// fastEndSince is how far back the runs that hold a key are looked for.
const fastEndSince = 24 * time.Hour

// fastHeldProblem answers the waits of a worker key whose last two agents
// ended as soon as they started.
const fastHeldProblem = "This computer's agent fails as soon as it starts: its last 2 runs ended within 2 minutes without doing anything. Check it on this machine (run the agent by hand, with git access and the tools it needs), then start mergepace work again. This key gets no work for an hour; after that it gets one more try."

// readFastHeld returns the keys held for runs that ended at once, from the
// database. A failing read keeps what was held (ok false).
func (s *Server) readFastHeld(ctx context.Context, now time.Time) (held map[string]bool, ok bool) {
	r, can := s.Launch.Store.(FastEndKeys)
	if !can {
		return nil, true
	}
	keys, err := r.FastEndedWorkerKeys(ctx, now.Add(-fastEndSince))
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("reading the access keys whose agents end at once", "err", err)
		}
		return nil, false
	}
	held = map[string]bool{}
	for k, at := range keys {
		if now.Before(at.Add(fastEndHold)) {
			held[k] = true
		}
	}
	return held, true
}
