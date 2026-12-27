package web

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// firedAfter is a frame timer that has already run out: the frame's wait for
// a slow read is over at once, so no test depends on the wall clock.
func firedAfter(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	c <- time.Time{}
	return c
}

// A held list: every read of the person's repositories waits for release.
type heldList struct {
	release chan struct{}
	calls   atomic.Int32
	repos   []string
	entered chan struct{} // optional: signalled (buffered, once is enough) on each call
}

func (h *heldList) list(ctx context.Context, _ *http.Request) ([]string, error) {
	h.calls.Add(1)
	if h.entered != nil {
		select {
		case h.entered <- struct{}{}:
		default:
		}
	}
	select {
	case <-h.release:
		return h.repos, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// #3639: with a last list kept, a cold load writes the whole frame without
// waiting for the code host, and shows that list.
func TestPageFrameColdLoadDoesNotWaitOnHost(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app"}}).list)
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK { // keeps the list
		t.Fatalf("warming: %d", code)
	}
	held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}, entered: make(chan struct{}, 1)}
	defer close(held.release)
	app.setListRepos(held.list)
	app.frameAfterFn = firedAfter
	app.mu.Lock()
	for _, e := range app.repoLists {
		e.repos = []string{"acme/app", "acme/kept-list"}
		e.at = app.Now()
	}
	app.mu.Unlock()

	code, b := get(t, c, srv.URL+"/r/acme/app/agents")
	if code != http.StatusOK {
		t.Fatalf("cold load: %d", code)
	}
	if !strings.Contains(b, "acme/kept-list") {
		t.Errorf("the frame didn't draw from the last list")
	}
	// The refresh starts in the background, so the response can come back
	// before it has begun: wait for it to start (a failure, never a
	// measured time, if it never does).
	select {
	case <-held.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("no background refresh started")
	}
	if held.calls.Load() != 1 {
		t.Errorf("refreshes started = %d, want 1 in the background", held.calls.Load())
	}
}

// The frame's Setup numbers: with nothing kept and a read under way the frame
// shows nothing; with a last read it shows that. Never waits, and never
// starts a second read while one runs.
func TestPageFrameSetupAnswersFromWhatIsKept(t *testing.T) {
	t.Parallel()

	_, app, _, _ := signedInMergeSite(t)
	app.frameAfterFn = firedAfter
	open := make(chan struct{})
	app.mu.Lock()
	app.frameSetups = map[string]*frameSetup{"acme/app": {reading: open}}
	app.mu.Unlock()

	if st, known := app.frameSetupState(context.Background(), "acme/app"); known || st != (setupState{}) {
		t.Fatalf("nothing kept: %+v, known %v", st, known)
	}
	app.mu.Lock()
	app.frameSetups["acme/app"].st = setupState{Todo: 3}
	app.frameSetups["acme/app"].known = true
	app.mu.Unlock()
	if st, known := app.frameSetupState(context.Background(), "acme/app"); !known || st.Todo != 3 {
		t.Fatalf("kept: %+v, known %v", st, known)
	}
	app.mu.Lock()
	same := app.frameSetups["acme/app"].reading == open
	app.mu.Unlock()
	if !same {
		t.Error("a second read started while one was under way")
	}
}

// #3639: opening a repository the person can no longer see is refused
// although it is still in their last list.
func TestPageFrameLastListNeverOpensARepository(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app"}}).list)
	get(t, c, srv.URL+"/r/acme/app/agents")
	app.frameAfterFn = firedAfter
	app.mu.Lock()
	for _, e := range app.repoLists {
		e.repos = append(e.repos, "acme/gone")
		e.at = app.Now()
	}
	app.mu.Unlock()
	code, b := get(t, c, srv.URL+"/r/acme/gone/agents")
	if code == http.StatusOK {
		// The live check hadn't answered when the frame was drawn
		// (#281): the frame and the checking line only, then a refusal.
		if !strings.Contains(b, "Checking you can still open this repository") || strings.Contains(b, `id="team`) {
			t.Fatalf("acme/gone while checking:\n%s", b)
		}
		settleBackground(t, app)
		code, b = get(t, c, srv.URL+"/r/acme/gone/agents")
	}
	if code != http.StatusNotFound || !strings.Contains(b, "open acme/gone on GitHub") {
		t.Fatalf("acme/gone: %d\n%s", code, b)
	}
}
