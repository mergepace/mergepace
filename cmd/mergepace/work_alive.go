package main

// A run's sign of life (#1861). While a run goes on, the worker sends
// POST /api/v1/work/alive with the run's own start key once a minute, also
// while its agent doesn't call Mergepace for a long time: a computer that
// went to sleep sends none, and Mergepace gives its task to the next agent
// 15 minutes later. It doesn't make the claim longer. The worker looks at
// the wall clock every few seconds, so a computer that wakes up asks at
// once; when the answer says the task isn't the run's own any more (or a
// person stopped the run), the worker ends the agent before it pushes
// again. An older server that doesn't know the route gets no more signs:
// the run goes on as before.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

const (
	// aliveEvery is how often a run sends its sign of life, by the wall
	// clock (which goes on while the computer sleeps).
	aliveEvery = time.Minute
	// aliveLook is how often the worker looks whether one is due: a
	// computer that woke up sends within it.
	aliveLook = 10 * time.Second
)

// aliveAnswer is what a sign of life was answered.
type aliveAnswer int

const (
	// aliveOK: the run's task is still its own, or the answer wasn't read
	// (the network is down): the next one is sent as usual.
	aliveOK aliveAnswer = iota
	// aliveGone: the task was given to the next agent, or a person stopped
	// the run: the agent ends.
	aliveGone
	// aliveUnknown: the server doesn't know signs of life (an older
	// version): no more are sent.
	aliveUnknown
)

// goneWhy is what ended a run, for aliveGone.
type goneWhy string

const (
	// goneQuiet: its computer went quiet. An older server doesn't say why:
	// that reads as this one.
	goneQuiet goneWhy = "quiet"
	// goneStalled: its agent stopped calling Mergepace.
	goneStalled goneWhy = "stalled"
	// goneStopped: a person stopped it.
	goneStopped goneWhy = "stopped"
)

// sendAlive sends one sign of life with the start key token, and says what
// it was answered; why says, for aliveGone, what ended the run.
func (w *workCmd) sendAlive(ctx context.Context, token string) (ans aliveAnswer, why goneWhy) {
	var got struct {
		Status string `json:"status"`
		Why    string `json:"why"`
	}
	code, err := w.call(ctx, "/api/v1/work/alive", token, map[string]string{}, &got)
	switch {
	case err == nil && got.Status == "given_back":
		if got.Why == lease.EndStalled {
			return aliveGone, goneStalled
		}
		return aliveGone, goneQuiet
	case err == nil:
		return aliveOK, ""
	case code == http.StatusForbidden && strings.HasPrefix(err.Error(), "Stopped by a person"):
		return aliveGone, goneStopped
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusForbidden:
		return aliveUnknown, ""
	}
	return aliveOK, ""
}

// aliveLoop calls send at once (so a computer that goes to sleep in the
// run's first minute is known to be quiet too), then every `every` by the
// wall clock now, looking every look, until ctx ends, send answers
// aliveUnknown, or it answers aliveGone: then gone is called, once, and it
// stops.
func aliveLoop(ctx context.Context, every, look time.Duration, now func() time.Time, send func(context.Context) (aliveAnswer, goneWhy), gone func(goneWhy)) {
	t := time.NewTicker(look)
	defer t.Stop()
	for {
		last := now().Round(0) // wall clock: it counts the time asleep
		switch ans, why := send(ctx); ans {
		case aliveGone:
			gone(why)
			return
		case aliveUnknown:
			return
		}
		for now().Round(0).Sub(last) < every {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}
}

// keepAlive sends the run's signs of life with its start key token while
// the start runs: it returns ctx, which ends when Mergepace answers that the
// run's task isn't its own any more (so its agent ends), and done, which
// stops the signs and says whether that happened.
func (w *workCmd) keepAlive(ctx context.Context, token, agent, repo string) (context.Context, func() (gone bool)) {
	actx, end := context.WithCancel(ctx)
	var wasGone atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		aliveLoop(actx, aliveEvery, aliveLook, time.Now, func(ctx context.Context) (aliveAnswer, goneWhy) { return w.sendAlive(ctx, token) }, func(why goneWhy) {
			if wasGone.CompareAndSwap(false, true) {
				fmt.Fprint(w.out, aliveGoneLine(agent, repo, why))
				end()
			}
		})
	}()
	return actx, func() bool {
		end()
		wg.Wait()
		return wasGone.Load()
	}
}

// aliveGoneLine is what the worker says when it ended an agent whose task
// isn't its own any more. The names come from the server, so they are
// cleaned (serverText).
func aliveGoneLine(agent, repo string, why goneWhy) string {
	switch why {
	case goneStopped:
		return fmt.Sprintf("A person stopped %s on %s, so Mergepace ended the agent. Its claims were given back; the worker goes on with the next task.\n", serverText(agent), serverText(repo))
	case goneStalled:
		return fmt.Sprintf("%s stopped calling Mergepace while it worked on %s, so Mergepace gave its task to the next agent and ended the agent. What it pushed is kept for the next agent; the worker goes on with the next task.\n", serverText(agent), serverText(repo))
	}
	return fmt.Sprintf("This computer went quiet while %s worked on %s, so Mergepace gave its task to the next agent and ended the agent. What it pushed is kept for the next agent; the worker goes on with the next task.\n", serverText(agent), serverText(repo))
}
