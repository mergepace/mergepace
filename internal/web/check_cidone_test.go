package web

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// A "completed" CI event whose check still reads CI as running (GitHub
// shows the finished run a moment after its event) is decided again after
// ciDoneRecheck, not after ciWaitRecheck; without such an event the check
// keeps the longer wait, and the follow-ups end ciDoneFor after the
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
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting: tests are running") {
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
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting: tests are running") {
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

// The short follow-up lasts only ciDoneFor after CI said it finished:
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
	if got := q.ciWaitQuietLocked(k, l, now.Add(ciDoneFor-time.Second)); got != ciDoneRecheck {
		t.Fatalf("just before ciDoneFor: %v, want %v", got, ciDoneRecheck)
	}
	if got := q.ciWaitQuietLocked(k, l, now.Add(ciDoneFor)); got != ciWaitRecheck {
		t.Fatalf("after ciDoneFor: %v, want %v", got, ciWaitRecheck)
	}
	notWaiting := postedCheck{repo: "acme/app", pr: 7}
	if got := q.ciWaitQuietLocked(k, notWaiting, now.Add(time.Minute)); got != sweepBackstop {
		t.Fatalf("not waiting for CI: %v, want %v", got, sweepBackstop)
	}
	if got := q.ciWaitQuietLocked(checkKey("acme/app", 8), l, now.Add(time.Minute)); got != ciWaitRecheck {
		t.Fatalf("another pull request: %v, want %v", got, ciWaitRecheck)
	}
}

// A check waiting for CI whose "CI finished" event was lost across a
// restart is decided again within ciWaitRecheck of its last check: the new
// copy's start skips it (its saved check is fresh), and recheckCIWaits
// queues it from the saved check, once (#4). A saved check not waiting for
// CI keeps the sweep's longer pace.
func TestSavedCheckWaitingForCIIsDecidedAgainAfterARestart(t *testing.T) {
	t.Parallel()

	db := newFakeSweepFacts()
	open := map[string]int{"acme/a": 2}
	t0 := time.Date(2026, 12, 19, 10, 10, 0, 0, time.UTC)
	now := t0
	clock := func() time.Time { return now }

	// The first copy: #1 waits for CI, #2 is decided; both saved.
	first, _, _ := sweepFixture(t, open)
	first.Now = clock
	first.KeepSweepFacts(db)
	decidedHere(first, "acme/a", 2, "s2", "in_progress", now)
	q := first.queue()
	q.mu.Lock()
	q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, head: "s1", key: "s1|in_progress||ci", status: "in_progress", at: now, decided: now, ciSince: now}
	q.noteCheckLocked("acme/a", 1)
	q.mu.Unlock()
	if err := first.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.pull("acme/a", 1); !ok || !p.CISince.Equal(t0) {
		t.Fatalf("saved #1: %+v %v, want it waiting for CI since %v", p, ok, t0)
	}

	// CI finishes at t0+1m; its event is lost in a restart at t0+3m.
	now = t0.Add(3 * time.Minute)
	second, taken, _ := sweepFixture(t, open)
	second.Now = clock
	second.KeepSweepFacts(db)
	if got := startupQueued(t, second, taken, "acme/a"); len(got) != 0 {
		t.Fatalf("the new copy's start queued %v, want none: both saved checks are fresh", got)
	}
	now = t0.Add(ciWaitRecheck - time.Second)
	second.recheckCIWaits()
	if got := taken(); len(got) != 0 {
		t.Fatalf("queued %v before ciWaitRecheck, want none", got)
	}
	now = t0.Add(ciWaitRecheck)
	second.recheckCIWaits()
	if got := taken(); !slices.Equal(got, []int{1}) {
		t.Fatalf("queued %v %v after the last check, want [1]", got, ciWaitRecheck)
	}
	// Once: the sweep takes it from there.
	now = now.Add(ciWaitScan)
	second.recheckCIWaits()
	if got := taken(); len(got) != 0 {
		t.Fatalf("queued %v again, want none", got)
	}
}
