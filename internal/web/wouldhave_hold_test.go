package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// Watch only, a pull request whose tests are running: nothing is recorded
// as held, since it only waits for its tests. When they pass within
// checkSameFor, the check on the code host is posted again though its title
// stays "it would wait", and what still holds it (the approval) is
// recorded, in the check's own words.
func TestWatchOnlyWaitingForTestsIsNoHold(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	h.mu.Lock()
	h.comments = `[]` // nobody approved it
	h.noRuns = true   // its tests have not reported yet
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if evs := kindEvents(app, events.WouldHave); len(evs) != 0 {
		t.Fatalf("tests still running, recorded %+v", evs)
	}
	before := len(posted(h))
	if before == 0 {
		t.Fatal("no check posted while the tests run")
	}

	h.mu.Lock()
	h.noRuns = false // they pass
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if p := posted(h); len(p) != before+1 {
		t.Fatalf("the check wasn't posted again when the tests passed: %v", p)
	}
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 1 || !strings.HasPrefix(evs[0].Detail, "held #42: the rule “") || !strings.HasSuffix(evs[0].Detail, "approval") {
		t.Fatalf("would-have events %+v", evs)
	}

	// Decided again with nothing changed: neither posted nor recorded.
	app.forgetMerge("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if p := posted(h); len(p) != before+1 || len(kindEvents(app, events.WouldHave)) != 1 {
		t.Fatalf("the same decision was posted or recorded again: %v", p)
	}
}

// A pull request's row is its last hold before the merge. A hold that ended
// (the rules allowed the pull request) is not "merged anyway"; one that
// came back is.
func TestWouldHaveLastHoldCounts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
	would := func(h, pr int, detail string) events.Event {
		return events.Event{At: at(h), Kind: events.WouldHave, PR: pr, Detail: detail}
	}
	merged := func(h, pr int) events.Event {
		return events.Event{At: at(h), Kind: events.PRMerged, PR: pr, Detail: "person fix merged_by:person"}
	}
	v := buildWouldHave(newestFirst(
		// The reason changed: tests failed, then an approval was missing.
		would(-30, 1, "held #1: tests failed on the latest commit"),
		would(-29, 1, "held #1: the rule “Risky files” needs a person's approval"),
		merged(-28, 1),
		// Held, then allowed, then merged.
		would(-27, 2, "held #2: tests failed on the latest commit"),
		would(-26, 2, "allowed #2"),
		merged(-25, 2),
		// Allowed, then held again by a new commit, then merged.
		would(-24, 3, "allowed #3"),
		would(-23, 3, "held #3: tests failed on the latest commit"),
		merged(-22, 3),
		// Decided after the merge: what the merge went past was the first.
		would(-21, 4, "held #4: tests failed on the latest commit"),
		merged(-20, 4),
		would(-19, 4, "held #4: something else"),
	), settings.ModeWatch, now, 7)
	want := []struct{ text, then string }{
		{"Would have held #4: tests failed on the latest commit", "a person merged it anyway"},
		{"Would have held #3: tests failed on the latest commit", "a person merged it anyway"},
		{"Would have held #1: the rule “Risky files” needs a person's approval", "a person merged it anyway"},
	}
	if len(v.Rows) != len(want) {
		t.Fatalf("rows %+v", v.Rows)
	}
	for i, w := range want {
		if v.Rows[i].Text != w.text || v.Rows[i].Then != w.then {
			t.Errorf("row %d: %q; %q, want %q; %q", i, v.Rows[i].Text, v.Rows[i].Then, w.text, w.then)
		}
	}
}
