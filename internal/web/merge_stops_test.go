package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/lease"
)

// can_merge tells the run asking to stop (#2752) when its claim on a task
// the pull request does ended a moment ago: the task closed, the claim
// taken over by another session, the pull request closed (its branch's
// claim marked) or merged. The answer is then never allowed, and nothing
// more is asked of GitHub than for the same question without the stop. An
// ordinary question, another agent's, another key's claim, or a run that
// took the task again answers as before.
func TestCanMergeStops(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	h.mu.Lock()
	h.body, h.ref = "Fixes #7\nFixes #8", "feat/x"
	h.mu.Unlock()
	leases := app.Router.Leases
	// One fixed clock for the server and the claims: no timed refresh of
	// kept reads (the repository's main) falls between the two questions
	// (#6500), so their GitHub calls are compared exactly.
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Router.Now = app.Now
	grant := func(agent, holder, task string) lease.Lease {
		t.Helper()
		l, err := leases.GrantBy("acme/app", agent, holder, task, []string{"web/**"}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	calls := func() int { h.mu.Lock(); defer h.mu.Unlock(); return h.total }
	ask := func(agent string) map[string]any {
		t.Helper()
		app.forgetMerge("acme/app")
		code, out := post(t, srv.URL+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":42,"agent":"`+agent+`"}`)
		if code != http.StatusOK {
			t.Fatalf("can_merge as %s: %d %v", agent, code, out)
		}
		// Reads the answer started in the background end before the next
		// count, so they aren't taken for the next question's (#6138).
		settleBackground(t, app)
		return out
	}
	// The same question with no stop, and the GitHub calls it makes.
	plain := func() int {
		t.Helper()
		before := calls()
		if out := ask("nobody"); out["stop"] != nil {
			t.Fatalf("no claim: %v", out)
		}
		return calls() - before
	}
	stops := func(agent, want, words string) {
		t.Helper()
		n := plain()
		before := calls()
		out := ask(agent)
		if out["stop"] != want || !strings.Contains(fmt.Sprint(out["stop_reason"]), words) || !strings.Contains(fmt.Sprint(out["stop_reason"]), "release_claim") {
			t.Fatalf("%s: %v, want stop %s", agent, out, want)
		}
		if out["allowed"] != false || out["merge_with"] != nil {
			t.Fatalf("%s: a stopped run may merge: %v", agent, out)
		}
		// Exactly the plain question's calls: the fixed clock leaves no timed
		// refresh to land in either one (#6500).
		if got := calls() - before; got != n {
			t.Errorf("%s: %d GitHub calls, want %d as without the stop", agent, got, n)
		}
	}

	// An ordinary question: no stop.
	grant("b1", "shared", "#7")
	if out := ask("b1"); out["stop"] != nil || out["stop_reason"] != nil {
		t.Fatalf("ordinary: %v", out)
	}
	// Task closed.
	if _, err := leases.ReleaseTaskAs("acme/app", "#7", "done"); err != nil {
		t.Fatal(err)
	}
	stops("b1", lease.EndTaskClosed, "#7 is closed")
	// Another agent, or another key's ended claim: as before.
	other := grant("b2", "token:someone", "#8")
	if _, err := leases.ReleaseTaskAs("acme/app", "#8", "done"); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"b3", other.Agent} {
		if out := ask(agent); out["stop"] != nil {
			t.Errorf("%s: %v, want no stop", agent, out)
		}
	}
	// Taken over by a later run of the same role.
	old := grant("builder-a-s-1111", "shared", "#8")
	if _, err := leases.TakeOverBy([]string{old.ID}, "acme/app", "builder-a-s-2222", "shared", "#8", []string{"web/**"}, time.Hour, 0, now); err != nil {
		t.Fatal(err)
	}
	stops("builder-a-s-1111", lease.EndTakenOver, "took over #8")
	if out := ask("builder-a-s-2222"); out["stop"] != nil {
		t.Errorf("the run that took it over: %v", out)
	}
	// The run took the task again since: it works on.
	grant("b1", "shared", "#7")
	if out := ask("b1"); out["stop"] != nil {
		t.Errorf("claimed again: %v", out)
	}
	// Its pull request closed without merging: the branch's claim stays,
	// marked.
	grant("b4", "shared", "feat/x")
	if _, err := leases.MarkEnded("acme/app", "feat/x", lease.EndPRClosed); err != nil {
		t.Fatal(err)
	}
	stops("b4", lease.EndPRClosed, "closed without merging")

	// A merged pull request: 409 as before, its words saying to stop.
	code, out := post(t, srv.URL+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":43,"agent":"b1"}`)
	if code != http.StatusConflict || out["stop"] != lease.EndPRMerged || !strings.Contains(fmt.Sprint(out["error"]), "already merged") ||
		!strings.Contains(fmt.Sprint(out["error"]), "Stop:") || !strings.Contains(fmt.Sprint(out["stop_reason"]), "#43 was merged") {
		t.Fatalf("merged: %d %v", code, out)
	}
	// An agent with no claim on it, or one handed no review of it, gets
	// the plain 409 with no stop (#3658): it goes on to its next pull request.
	for _, agent := range []string{"nobody", "", "b3"} {
		body := `{"repo":"acme/app","pr":43,"agent":"` + agent + `"}`
		code, out = post(t, srv.URL+"/api/v1/can-merge", "tok", body)
		if code != http.StatusConflict || out["stop"] != nil || out["stop_reason"] != nil || strings.Contains(fmt.Sprint(out["error"]), "Stop:") || !strings.Contains(fmt.Sprint(out["error"]), "already merged") {
			t.Fatalf("merged, asked by %q: %d %v", agent, code, out)
		}
	}
	// A reviewer handed the pull request to review still gets stop.
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 43, Head: "abc1234", Agent: "reviewer-a-s-9999", StartID: "s-9999", At: now}))
	code, out = post(t, srv.URL+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":43,"agent":"reviewer-a-s-9999"}`)
	if code != http.StatusConflict || out["stop"] != lease.EndPRMerged {
		t.Fatalf("merged, asked by its reviewer: %d %v", code, out)
	}
	// One closed without merging says so.
	if out, ok := closedStop("acme/app", 44, &closedError{}); !ok || out["stop"] != lease.EndPRClosed || !strings.Contains(fmt.Sprint(out["stop_reason"]), "#44 was closed without merging") {
		t.Fatalf("closed: %v %v", out, ok)
	}
	if _, ok := closedStop("acme/app", 44, errors.New("boom")); ok {
		t.Fatal("another error answered stop")
	}
}
