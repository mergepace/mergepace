package web

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// cancelTrainHost is the made-up host with run cancelling: it records
// each ask ("branch head"), answers err, and, when hold is set, waits for
// it to close first (a slow answer).
type cancelTrainHost struct {
	*codehosttest.Fake
	mu    sync.Mutex
	asked []string
	err   error
	hold  chan struct{}
}

func (h *cancelTrainHost) CancelRuns(ctx context.Context, repoID, branch, sha string) (int, error) {
	h.mu.Lock()
	hold, err := h.hold, h.err
	h.asked = append(h.asked, branch+" "+sha)
	h.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if err != nil {
		return 0, err
	}
	return 1, nil
}

func (h *cancelTrainHost) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

// cancelTrainSite is trainSite on a host that can stop runs, set before
// anything runs.
func cancelTrainSite(t *testing.T) (*Server, *trainOpsFake, *memTrains, *cancelTrainHost) {
	t.Helper()
	app, ops, mem, f := trainSite(t)
	h := &cancelTrainHost{Fake: f}
	app.train().host = h
	return app, ops, mem, h
}

// movedOps is trainOpsFake whose base branch moves right after the train
// is built: the second read of it, and every one after, sees another head.
type movedOps struct {
	*trainOpsFake
	mu    sync.Mutex
	reads int
}

func (o *movedOps) baseHead(ctx context.Context, repo, branch string) (string, error) {
	o.mu.Lock()
	o.reads++
	moved := o.reads > 1
	o.mu.Unlock()
	if moved {
		return trainSHA("e15e"), nil
	}
	return o.trainOpsFake.baseHead(ctx, repo, branch)
}

// A train that ends without landing has its CI stopped, on exactly its
// own branch and head: when a pull request leaves it, when it is red (the
// split goes on), and when main moved while it was built. One that landed
// has nothing stopped.
func TestTrainEndedStopsItsCI(t *testing.T) {
	t.Parallel()
	t.Run("a pull request left", func(t *testing.T) {
		t.Parallel()
		app, _, mem, h := cancelTrainSite(t)
		ready(app, 1, 2, 3)
		r := running(t, mem)
		trainPush(t, app, 2)
		settleBackground(t, app)
		if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 out"}) {
			t.Fatalf("ended %v", got)
		}
		if got := h.got(); !slices.Equal(got, []string{r.Branch + " " + r.Head}) {
			t.Errorf("stopped %q, want only the train's own run", got)
		}
	})
	t.Run("red", func(t *testing.T) {
		t.Parallel()
		app, ops, mem, h := cancelTrainSite(t)
		ops.ciState = github.ChecksFailing
		ready(app, 1, 2)
		r := running(t, mem)
		trainCIEvent(t, app, r.Number)
		settleBackground(t, app)
		if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 split"}) {
			t.Fatalf("ended %v", got)
		}
		if got := h.got(); !slices.Equal(got, []string{r.Branch + " " + r.Head}) {
			t.Errorf("stopped %q, want only the red train's run", got)
		}
		// The half testing now is left alone.
		half := running(t, mem)
		if half.Number == r.Number || slices.Contains(h.got(), half.Branch+" "+half.Head) {
			t.Errorf("the half testing now (%+v) was stopped: %q", half, h.got())
		}
	})
	t.Run("main moved while it was built", func(t *testing.T) {
		t.Parallel()
		app, ops, mem, h := cancelTrainSite(t)
		app.train().ops = &movedOps{trainOpsFake: ops}
		ready(app, 1, 2)
		settleBackground(t, app)
		if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 moved"}) {
			t.Fatalf("ended %v", got)
		}
		if got := h.got(); len(got) != 1 || got[0] != "mergepace/train/1 merge-2" {
			t.Errorf("stopped %q, want the moved train's run", got)
		}
	})
	t.Run("landed", func(t *testing.T) {
		t.Parallel()
		app, ops, mem, h := cancelTrainSite(t)
		ops.ciState = github.ChecksPassing
		ready(app, 1, 2)
		r := running(t, mem)
		trainCIEvent(t, app, r.Number)
		settleBackground(t, app)
		if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 2}) {
			t.Fatalf("landed %v", landed)
		}
		if got := h.got(); len(got) != 0 {
			t.Errorf("a landed train's CI was stopped: %q", got)
		}
	})
}

// No permission, an error or a slow answer: the train still ends at once
// and the next one is built as without the stop.
func TestTrainCIStopNeverHoldsUp(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*cancelTrainHost){
		"not allowed": func(h *cancelTrainHost) { h.err = codehost.ErrCancelNotAllowed },
		"error":       func(h *cancelTrainHost) { h.err = errors.New("host down") },
		"slow":        func(h *cancelTrainHost) { h.hold = make(chan struct{}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _, mem, h := cancelTrainSite(t)
			set(h)
			ready(app, 1, 2, 3)
			first := running(t, mem)
			trainPush(t, app, 2)
			ready(app, 1, 3)
			next := running(t, mem)
			if next.Number == first.Number || next.State != store.MergeTrainTesting {
				t.Errorf("no next train while the stop was %s: %+v", name, next)
			}
			if h.hold != nil {
				close(h.hold)
			}
			settleBackground(t, app)
			if got := h.got(); !slices.Equal(got, []string{first.Branch + " " + first.Head}) {
				t.Errorf("stopped %q", got)
			}
		})
	}
}

// The stopped run's end counts for nothing: its CI event, cancelled,
// neither ends, blames nor re-runs anything, and no pull request is left
// out for a builder.
func TestTrainStoppedRunCountsForNothing(t *testing.T) {
	t.Parallel()
	app, ops, mem, h := cancelTrainSite(t)
	ready(app, 1, 2, 3)
	first := running(t, mem)
	trainPush(t, app, 2)
	ready(app, 1, 3)
	next := running(t, mem)
	settleBackground(t, app)
	if len(h.got()) != 1 {
		t.Fatalf("stopped %q", h.got())
	}
	var p webhookPayload
	body := `{"action":"completed","repository":{"full_name":"acme/app"},"workflow_run":{"head_branch":"` + first.Branch + `","head_sha":"` + trainSHA("7") + `","status":"completed","conclusion":"cancelled"}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	app.noteMergeQueue(context.Background(), "workflow_run", &p)
	settleBackground(t, app)
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 out"}) {
		t.Errorf("ended %v after the stopped run's event", got)
	}
	if now := running(t, mem); now.Number != next.Number || now.State != store.MergeTrainTesting || now.RetryCheck != "" {
		t.Errorf("the next train changed: %+v", now)
	}
	if left, _ := mem.MergeTrainLeftOut(context.Background(), "acme/app", app.Now().Add(-trainLeftFor)); len(left) != 0 {
		t.Errorf("left out for a builder: %+v", left)
	}
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Errorf("merged %v", landed)
	}
}
