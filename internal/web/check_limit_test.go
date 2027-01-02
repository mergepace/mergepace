package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/integration"
)

// rateLimitedSite is mergeSite with the GitHub App, whose GitHub refuses every
// check run call for the installation's hourly limit, reset at the
// returned time. calls counts the check run calls that reached it.
func rateLimitedSite(t *testing.T) (app *Server, h *prHost, reset time.Time, calls func() int) {
	t.Helper()
	_, app, h = mergeSite(t)
	settleBackground(t, app) // before what the check uses is set
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.RetryBase = time.Second // a failed try (not a limit) would be due in a second
	reset = time.Now().Add(20 * time.Minute).Truncate(time.Second)
	var n atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/check-runs") {
			n.Add(1)
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"message":"API rate limit exceeded for installation."}`)
			return
		}
		h.serve(w, r)
	}))
	app.GitHub.BaseURL = gh.URL
	return app, h, reset, func() int { return int(n.Load()) }
}

// dueCheck is #42's queued check, and whether it is queued.
func dueCheck(app *Server) (checkJob, bool) {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	j, ok := q.due[checkKey("acme/app", 42)]
	return j, ok
}

// A merge check the code host's rate limit refused waits for the reset,
// at a moment of the minute after it, and that is no failed try; an event
// or a recheck meanwhile doesn't make it ask sooner, and nothing merges
// (#2011).
func TestCheckLoopWaitsForLimitReset(t *testing.T) {
	t.Parallel()

	app, h, reset, calls := rateLimitedSite(t)
	inWindow := func(at time.Time) bool {
		return !at.Before(reset) && at.Before(reset.Add(checkLimitSpread))
	}

	app.queueCheck("acme/app", 42)
	if err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)}); !errors.Is(err, errChecksNotRun) {
		t.Fatalf("a check the limit refused: %v, want it left queued", err)
	}
	j, ok := dueCheck(app)
	if !ok || j.tries != 0 || !inWindow(j.at) {
		t.Fatalf("queued %v, %d tries, at reset%+v: want queued, no failed try, within %v after the reset", ok, j.tries, j.at.Sub(reset), checkLimitSpread)
	}
	if n := calls(); n == 0 {
		t.Fatal("the check never reached the code host")
	}
	if len(merges(h)) != 0 {
		t.Fatalf("merged %v on a check that wasn't posted", merges(h))
	}

	// An event (a push, a review) and a recheck: still after the reset,
	// and nothing asked meanwhile.
	before := calls()
	app.queueCheck("acme/app", 42)
	if j2, ok := dueCheck(app); !ok || !j2.at.Equal(j.at) {
		t.Fatalf("after an event: at reset%+v, want its place after the reset (reset%+v) kept", j2.at.Sub(reset), j.at.Sub(reset))
	}
	if err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)}); !errors.Is(err, errChecksNotRun) {
		t.Fatalf("a recheck during the limit: %v, want the check still waiting", err)
	}
	if n := calls(); n != before {
		t.Fatalf("%d check run calls during the limit, want none", n-before)
	}

	// The worker's own retry (as the queue's tick runs it) waits too, and
	// gives up never: however often the limit refuses it, no try counts.
	for range maxTries + 1 {
		app.checkWorker(context.Background(), checkJob{repo: "acme/app", pr: 42, at: app.Now()})
	}
	if j3, ok := dueCheck(app); !ok || j3.tries != 0 || !inWindow(j3.at) {
		t.Fatalf("after %d refused tries: queued %v, %d tries, at reset%+v", maxTries+1, ok, j3.tries, j3.at.Sub(reset))
	}
	if len(merges(h)) != 0 {
		t.Fatalf("merged %v during the limit", merges(h))
	}
}

// limitedAt: only a limit still in force waits, and a reset far away is
// looked at again after checkLimitMost.
func TestCheckLimitWait(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	limit := func(d time.Duration) error {
		return &integration.Error{RateLimited: true, Until: now.Add(d)}
	}
	for _, c := range []struct {
		name    string
		err     error
		limited bool
		from    time.Duration
	}{
		{"no error", nil, false, 0},
		{"another error", errors.New("the code host answered 502"), false, 0},
		{"a limit already over", limit(-time.Minute), false, 0},
		{"a limit in force", limit(8 * time.Minute), true, 8 * time.Minute},
		{"a reset far away", limit(24 * time.Hour), true, checkLimitMost},
	} {
		at, limited := limitedAt(c.err, now)
		if limited != c.limited {
			t.Errorf("%s: limited %v, want %v", c.name, limited, c.limited)
			continue
		}
		if limited && (at.Before(now.Add(c.from)) || !at.Before(now.Add(c.from+checkLimitSpread))) {
			t.Errorf("%s: goes on at +%v, want within %v after +%v", c.name, at.Sub(now), checkLimitSpread, c.from)
		}
	}
}
