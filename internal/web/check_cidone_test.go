package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// A "completed" CI event whose check still reads CI as running (GitHub
// shows the finished run a moment after its event) is decided again after
// ciDoneRecheck, not after ciWaitRecheck; without such an event the check
// keeps the longer wait, and the follow-ups end ciWaitRecheck after the
// event (#4).
func TestCheckWaitingAfterCIFinishedIsDecidedAgainSoon(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.NoStartupChecks = true
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	last := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.posted) == 0 {
			return ""
		}
		return h.posted[len(h.posted)-1]
	}
	queued := func() bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, ok := q.due[checkKey("acme/app", 42)]
		clear(q.due)
		return ok
	}
	setCI := func(state string) {
		h.mu.Lock()
		h.statuses = `{"state":"` + state + `","total_count":1}`
		h.mu.Unlock()
	}
	completed := func() {
		var ev checkEvent
		if err := json.Unmarshal([]byte(`{"head_sha":"abc","pull_requests":[{"number":42}]}`), &ev); err != nil {
			t.Fatal(err)
		}
		app.queueChecks("check_run", "completed", "acme/app", 0, nil, &ev, nil, nil, "")
	}

	// CI is running: the check waits for it.
	setCI("pending")
	app.queueCICheck("acme/app", 42)
	queued()
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting for CI to finish") {
		t.Fatalf("CI running: posted %q", last())
	}

	// No completed event yet: the usual wait.
	now = now.Add(ciDoneRecheck)
	app.recheckCIWaits()
	if queued() {
		t.Fatal("decided again after ciDoneRecheck with no completed event")
	}

	// CI says it finished, but the check's read still sees it running.
	completed()
	if !queued() {
		t.Fatal("the completed event queued no check")
	}
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting for CI to finish") {
		t.Fatalf("read before GitHub caught up: posted %q", last())
	}
	setCI("success") // GitHub catches up; no event comes
	now = now.Add(ciDoneRecheck - time.Second)
	app.recheckCIWaits()
	if queued() {
		t.Fatal("decided again before ciDoneRecheck")
	}
	now = now.Add(time.Second)
	app.recheckCIWaits()
	if !queued() {
		t.Fatalf("not decided again %v after CI finished", ciDoneRecheck)
	}
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || strings.Contains(last(), "Waiting for CI") {
		t.Fatalf("after GitHub caught up: posted %q", last())
	}
	// No longer waiting: nothing more.
	now = now.Add(time.Hour)
	app.recheckCIWaits()
	if queued() {
		t.Fatal("queued again once CI no longer waited for")
	}
}

// The short follow-up lasts only ciWaitRecheck after CI said it finished:
// a check still waiting after that is back on the usual wait.
func TestCIDoneQuietEnds(t *testing.T) {
	t.Parallel()
	app := &Server{}
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.noteCIDone("acme/app", 7)
	q := app.queue()
	l := postedCheck{repo: "acme/app", pr: 7, ciSince: now.Add(-time.Minute)}
	k := checkKey("acme/app", 7)
	q.mu.Lock()
	defer q.mu.Unlock()
	if got := q.ciWaitQuietLocked(k, l, now.Add(time.Minute)); got != ciDoneRecheck {
		t.Fatalf("just after: %v, want %v", got, ciDoneRecheck)
	}
	if got := q.ciWaitQuietLocked(k, l, now.Add(ciWaitRecheck)); got != ciWaitRecheck {
		t.Fatalf("after ciWaitRecheck: %v, want %v", got, ciWaitRecheck)
	}
	notWaiting := postedCheck{repo: "acme/app", pr: 7}
	if got := q.ciWaitQuietLocked(k, notWaiting, now.Add(time.Minute)); got != sweepBackstop {
		t.Fatalf("not waiting for CI: %v, want %v", got, sweepBackstop)
	}
	if got := q.ciWaitQuietLocked(checkKey("acme/app", 8), l, now.Add(time.Minute)); got != ciWaitRecheck {
		t.Fatalf("another pull request: %v, want %v", got, ciWaitRecheck)
	}
}
