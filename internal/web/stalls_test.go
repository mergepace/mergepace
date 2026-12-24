package web

// The stall rules of "Mergepace runs the team" part 3 (#665): claims of
// silent starts, merge_failed, the ci_not_started hold and "CI is fixed".

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

func stallEvents(app *Server, kind string) []events.Event {
	var out []events.Event
	list := app.Events.Recent("acme/app", events.KeepPerRepo)
	if slices.Contains(events.KeptLongerKinds(), kind) {
		list = app.Events.KeptLonger("acme/app") // the CI hold's own events
	}
	for _, e := range list {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// A refused merge is recorded with the code host's answer, and Stuck now
// shows merge_failed for that head instead of approved_not_merged.
func TestMergeFailedRecordedAndShown(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.mergeErr = http.StatusMethodNotAllowed
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	later := time.Now().Add(time.Hour) // allowed for an hour
	app.Now = func() time.Time { return later }
	got := stallEvents(app, events.MergeFailed)
	if len(got) != 1 || got[0].PR != 42 || got[0].Detail != "abc123 405 Pull Request is not mergeable" {
		t.Fatalf("merge_failed events %+v", got)
	}
	if text := eventText(got[0]); text != "Mergepace couldn't merge #42 at abc123: Pull Request is not mergeable" {
		t.Fatalf("activity %q", text)
	}
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}
	items := app.stuckNow(context.Background(), "acme/app", inFlight, nil)
	if len(items) != 1 || items[0].Kind != stuck.MergeFailed || !strings.Contains(items[0].Why, "answered: Pull Request is not mergeable") {
		t.Fatalf("stuck %+v, want merge_failed with the answer", items)
	}
	// A newer head wasn't tried: approved_not_merged again.
	ans, _, _ := app.keptDecision("acme/app", 42)
	ans.Head = "def456"
	app.keepAnswer(ans)
	if items := app.stuckNow(context.Background(), "acme/app", inFlight, nil); len(items) != 1 || items[0].Kind != stuck.ApprovedNotMerged {
		t.Fatalf("newer head: %+v", items)
	}
}

// The answer kept in the event is one line, cut short.
func TestAnswerLine(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]string{
		"Base branch was modified.\nReview and try the merge again.": "Base branch was modified. Review and try the merge again.",
		"not json":               "not json",
		strings.Repeat("é", 300): strings.Repeat("é", mergeAnswerMax/2) + "…",
	} {
		if got := answerLine(text); got != want {
			t.Errorf("%.20q: %q, want %q", text, got, want)
		}
	}
}

// A start's claim whose pull request was pushed after it, silent for 15
// minutes, ends at the dispatcher's next run, as claim_released with the
// reason start_silent.
func TestRepoFactsReleasesSilentStartClaims(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() { h.pulls = []string{agentPull(5, "h5", -10*time.Minute)} })
	h.leases.OnEvent = h.app.ClaimEvent
	l, err := h.leases.Grant("acme/app", "alex/builder-s-7f3c01a9", "claude/5-x", []string{"x.go"}, 2*time.Hour, dispatchNow.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 5, Detail: "h5"})
	f := h.facts(t)
	if _, ok := h.leases.Get(l.ID, dispatchNow); ok || f.ActiveAgents != 0 {
		t.Fatalf("claim still held (%d agents)", f.ActiveAgents)
	}
	got := stallEvents(h.app, events.ClaimReleased)
	if len(got) != 1 || got[0].Detail != route.SilentStartKind || got[0].Task != "claude/5-x" {
		t.Fatalf("claim_released events %+v", got)
	}
	if text := eventText(got[0]); !strings.Contains(text, "stopped calling Mergepace") {
		t.Fatalf("activity %q", text)
	}
	// A claim not made by a start stays.
	l2, _ := h.leases.Grant("acme/app", "alex/builder", "claude/5-x", []string{"x.go"}, 2*time.Hour, dispatchNow.Add(-time.Hour))
	h.facts(t)
	if _, ok := h.leases.Get(l2.ID, dispatchNow); !ok {
		t.Fatal("a claim not made by a start was released")
	}
}

// ci_not_started holds new work for 6 hours (the dispatcher's CIHold),
// "CI is fixed" ends it, and after 6 hours ci_hold_ended is recorded once.
func TestRepoFactsCIHold(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() { h.pulls = []string{agentPull(5, "h5", -3*time.Hour)} })
	h.app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	queued := func(since time.Time) {
		a := answer(5, "h5", github.ChecksPending, mergerule.AgentMerges, false)
		a.ciQueued, a.Checked = since, dispatchNow
		h.app.keepAnswer(a)
	}
	queued(dispatchNow.Add(-2 * time.Hour))
	f := h.facts(t)
	if !strings.HasPrefix(f.CIHold, "CI hasn't started for 1 pull request for 2 h") {
		t.Fatalf("hold %q", f.CIHold)
	}
	// Someone says CI is fixed: no hold.
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-time.Minute), Repo: "acme/app", Kind: events.CIFixed, Agent: "alex"})
	queued(dispatchNow.Add(-2 * time.Hour))
	if f := h.facts(t); f.CIHold != "" {
		t.Fatalf("after CI is fixed: hold %q", f.CIHold)
	}

	// Waiting 7 hours (no press since): the hold lapsed; recorded once.
	h2 := newDispatchHost(t)
	h2.set(func() { h2.pulls = []string{agentPull(5, "h5", -8*time.Hour)} })
	h2.app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	a := answer(5, "h5", github.ChecksPending, mergerule.AgentMerges, false)
	a.ciQueued, a.Checked = dispatchNow.Add(-7*time.Hour), dispatchNow
	h2.app.keepAnswer(a)
	for range 2 {
		if f := h2.facts(t); f.CIHold != "" {
			t.Fatalf("after 7 h: hold %q", f.CIHold)
		}
	}
	if got := stallEvents(h2.app, events.CIHoldEnded); len(got) != 1 || got[0].Detail != dispatchNow.Add(-7*time.Hour).Format(time.RFC3339) {
		t.Fatalf("ci_hold_ended events %+v", got)
	}
}

// The 6 hours count from when the hold began, not from the item's Since,
// which moves when the oldest waiting head changes (a fixer's push).
func TestRepoFactsCIHoldSinceMoves(t *testing.T) {
	t.Parallel()

	newHost := func() (*dispatchHost, func(time.Time)) {
		h := newDispatchHost(t)
		h.set(func() { h.pulls = []string{agentPull(5, "h5", -8*time.Hour)} })
		h.app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
		return h, func(since time.Time) {
			a := answer(5, "h5", github.ChecksPending, mergerule.AgentMerges, false)
			a.ciQueued, a.Checked = since, dispatchNow
			h.app.keepAnswer(a)
		}
	}

	// Before the limit: the hold began 5 h 50 min ago; a newer head with CI
	// queued 1 h moves Since, but 20 minutes later the hold has lasted its
	// 6 hours and ends.
	h, queued := newHost()
	h.app.Now = func() time.Time { return dispatchNow.Add(-20 * time.Minute) }
	queued(dispatchNow.Add(-6*time.Hour - 10*time.Minute))
	if f := h.facts(t); f.CIHold == "" {
		t.Fatal("5 h 50 min: not holding")
	}
	started := dispatchNow.Add(-6*time.Hour - 10*time.Minute).Format(time.RFC3339)
	if got := stallEvents(h.app, events.CIHoldStarted); len(got) != 1 || got[0].Detail != started {
		t.Fatalf("ci_hold_started events %+v", got)
	}
	h.app.Now = func() time.Time { return dispatchNow }
	queued(dispatchNow.Add(-time.Hour))
	if f := h.facts(t); f.CIHold != "" {
		t.Fatalf("6 h after the hold began, Since moved: hold %q", f.CIHold)
	}
	if got := stallEvents(h.app, events.CIHoldEnded); len(got) != 1 || got[0].Detail != started {
		t.Fatalf("ci_hold_ended events %+v", got)
	}
	if got := stallEvents(h.app, events.CIHoldStarted); len(got) != 1 {
		t.Fatalf("ci_hold_started recorded again: %+v", got)
	}

	// After the limit: ci_hold_ended stands, so a newer head with CI queued
	// 40 minutes doesn't hold again, and nothing more is recorded.
	h, queued = newHost()
	queued(dispatchNow.Add(-7 * time.Hour))
	h.facts(t)
	queued(dispatchNow.Add(-40 * time.Minute))
	for range 2 {
		if f := h.facts(t); f.CIHold != "" {
			t.Fatalf("after ci_hold_ended, Since moved: hold %q", f.CIHold)
		}
	}
	if got := stallEvents(h.app, events.CIHoldEnded); len(got) != 1 {
		t.Fatalf("ci_hold_ended events %+v", got)
	}
	// CI moves (a run passes): a new hold can begin, counted from then.
	// CI work queued before then counts from then: 40 min later it holds.
	h.app.Events.Add(events.Event{At: dispatchNow.Add(time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 9, Detail: "ci"})
	h.app.Now = func() time.Time { return dispatchNow.Add(41 * time.Minute) }
	if f := h.facts(t); f.CIHold == "" {
		t.Fatal("after CI moved and 40 min queued again: not holding")
	}
	if got := stallEvents(h.app, events.CIHoldCleared); len(got) != 1 || got[0].Detail != events.CIPassed {
		t.Fatalf("ci_hold_cleared events %+v", got)
	}
}

// The hold's events outlast the busy kinds: claims, pushes and merge
// checks go on during a hold, and once KeepPerRepo of them have come in,
// the hold must neither start again nor run past its 6 hours, and Setup
// still lists the problem.
func TestRepoFactsCIHoldOutlastsBusyEvents(t *testing.T) {
	t.Parallel()

	newHost := func() (*dispatchHost, func(time.Time)) {
		h := newDispatchHost(t)
		h.set(func() { h.pulls = []string{agentPull(5, "h5", -8*time.Hour)} })
		h.app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
		return h, func(since time.Time) {
			a := answer(5, "h5", github.ChecksPending, mergerule.AgentMerges, false)
			a.ciQueued, a.Checked = since, dispatchNow
			h.app.keepAnswer(a)
		}
	}
	fill := func(h *dispatchHost, at time.Time) {
		for i := range events.KeepPerRepo {
			h.app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b", Task: fmt.Sprintf("#%d", 100+i)})
		}
	}
	started := dispatchNow.Add(-7 * time.Hour).Format(time.RFC3339)

	// Before the limit: the hold began 5 h ago; the busy kinds push its
	// start out of Recent and a newer head moves Since to 40 min. 7 h after
	// it began, it has ended, counted from its real start.
	h, queued := newHost()
	h.app.Now = func() time.Time { return dispatchNow.Add(-2 * time.Hour) }
	queued(dispatchNow.Add(-7 * time.Hour))
	if f := h.facts(t); f.CIHold == "" {
		t.Fatal("5 h: not holding")
	}
	fill(h, dispatchNow.Add(-time.Hour))
	h.app.Now = func() time.Time { return dispatchNow }
	queued(dispatchNow.Add(-40 * time.Minute))
	if f := h.facts(t); f.CIHold != "" {
		t.Fatalf("7 h after the hold began, its start out of Recent: hold %q", f.CIHold)
	}
	if got := stallEvents(h.app, events.CIHoldStarted); len(got) != 1 || got[0].Detail != started {
		t.Fatalf("ci_hold_started events %+v", got)
	}
	if got := stallEvents(h.app, events.CIHoldEnded); len(got) != 1 || got[0].Detail != started {
		t.Fatalf("ci_hold_ended events %+v", got)
	}

	// After the limit: ci_hold_ended is out of Recent too; a newer head with
	// CI queued 40 min doesn't hold again, and Setup still lists it.
	h, queued = newHost()
	queued(dispatchNow.Add(-7 * time.Hour))
	h.facts(t)
	fill(h, dispatchNow)
	queued(dispatchNow.Add(-40 * time.Minute))
	for range 2 {
		if f := h.facts(t); f.CIHold != "" {
			t.Fatalf("after ci_hold_ended left Recent: hold %q", f.CIHold)
		}
	}
	if got := stallEvents(h.app, events.CIHoldEnded); len(got) != 1 {
		t.Fatalf("ci_hold_ended events %+v", got)
	}
	if got := (setupcheck.LogEvents{Log: h.app.Events}).CIStuck("acme/app"); got.Format(time.RFC3339) != started {
		t.Fatalf("Setup: CI stuck since %v, want %s", got, started)
	}
}

// "CI is fixed" needs a person with write access, from this site.
func TestCIFixedButton(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	clock := &firstClock{}
	app.Now = clock.now
	press := func(bearer string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/ci-fixed", nil)
		req.Header.Set("Origin", srv.URL)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := press("tok"); code != http.StatusForbidden {
		t.Fatalf("with an access key: %d", code)
	}
	h.mu.Lock()
	h.octo = "read" // the signed-in person's access
	h.mu.Unlock()
	if code := press(""); code != http.StatusForbidden || len(stallEvents(app, events.CIFixed)) != 0 {
		t.Fatalf("read access: %d", code)
	}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	clock.add(time.Minute) // a refusal is kept for a minute (#1643)
	if code := press(""); code != http.StatusSeeOther {
		t.Fatalf("write access: %d", code)
	}
	if got := stallEvents(app, events.CIFixed); len(got) != 1 || got[0].Agent == "" {
		t.Fatalf("ci_fixed events %+v", got)
	}
}
