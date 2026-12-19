package web

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// With the merge rules check on and no decision kept for a head (after a
// restart), the check is asked to look and the dispatcher works the decision
// out too, once, so a green pull request waiting for a reviewer is counted
// now, not skipped until the check has run (#3611).
func TestRepoFactsAsksTheCheckWhenItRuns(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.App = &ghapp.App{ID: 1} // the merge rules check is on
	h.app.NoStartupChecks = true
	h.set(func() { h.pulls = []string{agentPull(1, "h1", -time.Hour)} })
	f := h.facts(t)
	if h.read("pull") != 1 {
		t.Fatalf("decided %d times, want once: %+v", h.read("pull"), f)
	}
	if !h.app.checkWaiting("acme/app", 1) {
		t.Fatal("no check queued for a pull request without a decision")
	}
}

func TestRepoFactsKeepsAStaleSameHeadAnswerWhenTheCheckRuns(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.App = &ghapp.App{ID: 1} // the merge rules check is on
	h.app.NoStartupChecks = true
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour)}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))  // CI failing: the sweep skips it
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))  // waiting for a reviewer
	h.app.keepAnswer(answer(3, "old", github.ChecksPassing, mergerule.ReviewerAgent, false)) // an older head

	// An hour later, the same-head answers are still used and no check is
	// queued for them; the pull request without one for its head gets one.
	h.app.Now = func() time.Time { return dispatchNow.Add(time.Hour) }
	f, err := h.app.RepoFacts(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if h.app.checkWaiting("acme/app", 1) || h.app.checkWaiting("acme/app", 2) {
		t.Fatal("a check was queued for a pull request whose head already has an answer")
	}
	if !h.app.checkWaiting("acme/app", 3) {
		t.Fatal("no check queued for a pull request whose answer is for an older head")
	}
	if len(f.WaitingReview) != 1 || f.WaitingReview[0].PR != 2 {
		t.Fatalf("waiting review from a same-head answer: %+v", f.WaitingReview)
	}
	// The reads are #1's task (its CI failed, TestRepoFactsCIFailing) and
	// the decision for #3, which has none for its head (#3611); #1 and #2
	// keep their answers.
	if h.read("pull") != 2 {
		t.Fatalf("decided %d times, want 2", h.read("pull"))
	}
}

func TestRepoFactsIgnoresTheAnswerWhileACheckWaits(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.App = &ghapp.App{ID: 1}
	h.app.NoStartupChecks = true
	h.set(func() { h.pulls = []string{agentPull(1, "h1", -time.Hour)} })
	// An approval arrives while a check is running: queueCheck drops the
	// answer, then the running check keeps its older one.
	h.app.queueCheck("acme/app", 1)
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	if f := h.facts(t); len(f.WaitingReview) != 0 {
		t.Fatalf("an answer older than the queued check counts: %+v", f.WaitingReview)
	}
}

// An agent's pull request whose CI failed on its head is listed for a
// builder to fix, with its task and whether that task is held; a draft, a
// person's pull request, a failure on an older head, a pending CI and a
// stopped CI (cancelled, stale or waiting for a person) aren't.
func TestRepoFactsCIFailing(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.people = true
	h.set(func() {
		h.pulls = []string{
			agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour), agentPull(7, "h7", -time.Hour),
			`{"number":6,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h6","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
		}
		h.bodies[1] = "Closes #11"
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "old", github.ChecksFailing, mergerule.ReviewerAgent, false)) // an older head
	h.app.keepAnswer(answer(3, "h3", github.ChecksPending, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(6, "h6", github.ChecksFailing, mergerule.ReviewerAgent, false)) // a person's
	h.app.keepAnswer(answer(7, "h7", github.ChecksStopped, mergerule.ReviewerAgent, false)) // stopped: run again, not fixed
	f := h.facts(t)
	if len(f.CIFailing) != 1 {
		t.Fatalf("CI failing: %+v", f.CIFailing)
	}
	if c := f.CIFailing[0]; c.PR != 1 || c.Head != "h1" || c.Task != "#11" || c.TaskHeld {
		t.Fatalf("#1: %+v", c)
	}
	// The repository's "fewest agents" setting reaches the dispatcher.
	if f.MinAgents != routerCfg(t, h.app.Router, "acme/app").Pace.MinAgents || f.MinAgents < 1 {
		t.Fatalf("min agents: %d", f.MinAgents)
	}
	// So does "Most agents at once" (#1465), for the coded hold at it.
	if f.MaxAgents != routerCfg(t, h.app.Router, "acme/app").Pace.MaxAgents || f.MaxAgents < 1 {
		t.Fatalf("max agents: %d", f.MaxAgents)
	}
	// The task is read once per head, not on every run (with only #1, whose
	// decision is kept for its head, nothing else reads the pull request).
	h = newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
	h.facts(t)
	h.facts(t)
	if got := h.read("pull"); got != 1 {
		t.Fatalf("task read %d times in two runs, want once", got)
	}
}

// #910: a kept "failing" decision can be minutes old. Its CI is read again
// just before a fixer would start: no fixer while a run on the head is
// queued or in progress (a re-run of the failed one), or once CI is no
// longer failing, or when the read fails; one while it still fails. A
// task already held starts no fixer, so its CI isn't read again.
func TestRepoFactsCIFailingReadAgain(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		ci    string // the head's check run now ("" running, "-" the read fails)
		run   string // its newest Actions run ("" none)
		start bool
	}{
		{"still failing", "failure", "completed", true},
		{"re-run queued", "failure", "queued", false},
		{"re-run in progress", "failure", "in_progress", false},
		{"check run again", "", "in_progress", false},
		{"passed since", "success", "completed", false},
		{"can't read", "-", "", false},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			if c.ci == "-" {
				h.failing["ci"] = true
			} else {
				h.ci["h1"] = c.ci
			}
			if c.run != "" {
				h.runs["h1"] = c.run
			}
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("%s: CI failing %+v, want a fixer: %v", c.name, f.CIFailing, c.start)
		}
		if c.ci == "failure" && h.read("runs") == 0 {
			t.Fatalf("%s: the head's runs weren't read", c.name)
		}
	}

	// Held: listed as before, with no read again.
	h := newDispatchHost(t)
	h.people = true
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
		h.runs["h1"] = "in_progress"
	})
	if _, err := h.app.Router.Claim(context.Background(), "acme/app", "octo/builder-1", "#11", []string{"z.go"}); err != nil {
		t.Fatal(err)
	}
	h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
	f := h.facts(t)
	if len(f.CIFailing) != 1 || !f.CIFailing[0].TaskHeld || h.read("ci") != 0 {
		t.Fatalf("held: %+v, CI read %d times", f.CIFailing, h.read("ci"))
	}

	// Only the head a fixer would be started for is read: the first that
	// still fails ends the reading, and the others stay listed.
	h = failingHeads(t, dispatchCIRereads+2)
	f = h.facts(t)
	if len(f.CIFailing) != dispatchCIRereads+2 || h.read("ci") != 2 {
		// One head read, its check runs once (the clean-up test reuses them,
		// #1228), and its job attempts once, to name the failing jobs and
		// tests for its fixer (#6640).
		t.Fatalf("all still failing: %d listed, %d CI reads; want %d, 2", len(f.CIFailing), h.read("ci"), dispatchCIRereads+2)
	}
}

// #1132: CI that failed only in a clean-up step starts no fixer; one with a
// real failed step still does.
func TestRepoFactsCIFailingCleanupOnly(t *testing.T) {
	t.Parallel()

	const checks = `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`
	const runs = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	for _, c := range []struct {
		name, step string
		start      bool
	}{
		{"clean-up step only", "Post Run actions/setup-go", false},
		{"real step failed", "Run go test", true},
		// A step the workflow names "Post ..." itself is a real step.
		{"own post step failed", "Post coverage", true},
	} {
		h := newDispatchHost(t)
		h.people = true
		jobs := fmt.Sprintf(`{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Run actions/setup-go","status":"completed","conclusion":"success"},{"name":"Run go build","status":"completed","conclusion":"success"},{"name":%q,"status":"completed","conclusion":"failure"}]}]}`, c.step)
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1/check-runs"] = checks
			h.extra["runs/h1"] = runs
			h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = jobs
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("%s: CI failing %+v, want a fixer: %v", c.name, f.CIFailing, c.start)
		}
		// #1296: the head's runs are read once for the re-read
		// (HeadRuns, which CleanupOnly reuses) and once by
		// EarlyFailures, which keeps its own per-head answer.
		if got := h.read("runs"); got != 2 {
			t.Fatalf("%s: read the head's runs %d times, want 2", c.name, got)
		}
		// #1228: Stuck now shows the clean-up-only row from what the
		// dispatcher read, with a link to the checks.
		if got := h.app.cleanupHead("acme/app", 1, "h1"); (got == cleanupStep) == c.start {
			t.Fatalf("%s: remembered as %q", c.name, got)
		}
		p := stuckPR(h)
		wantURL := ""
		if !c.start {
			wantURL = "https://github.com/acme/app/pull/1/checks"
		}
		if p.CleanupOnly == c.start || p.ChecksURL != wantURL {
			t.Fatalf("%s: Stuck sees clean-up only %v, checks %q; want %v, %q", c.name, p.CleanupOnly, p.ChecksURL, !c.start, wantURL)
		}
		// A new head isn't the one remembered.
		if h.app.cleanupHead("acme/app", 1, "h2") != needsNothing {
			t.Fatalf("%s: another head counted as clean-up only", c.name)
		}
		// #1504: the read is noted for the head it was of, so "Tests
		// failed" stops waiting.
		if !h.app.ciReadSince("acme/app", 1, "h1", time.Time{}) || h.app.ciReadSince("acme/app", 1, "h2", time.Time{}) {
			t.Fatalf("%s: CI read not noted for h1 only", c.name)
		}
	}
}

// #1339: CI whose job never got a runner (no runner name, no steps) starts
// no fixer and shows on the Stuck page as CI that didn't run; a job that
// ran steps, or a runner name, still starts one. Unreadable jobs fail
// closed.
func TestRepoFactsCIFailingNoRunner(t *testing.T) {
	t.Parallel()

	const checks = `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`
	const runs = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	for _, c := range []struct {
		name, jobs string
		start      bool
	}{
		{"no runner, no steps", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","runner_name":null,"steps":[]}]}`, false},
		{"no steps key", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure"}]}`, false},
		{"runner but no steps", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","runner_name":"r1","steps":[]}]}`, true},
		{"a step ran", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Run go test","status":"completed","conclusion":"failure"}]}]}`, true},
		{"not readable", `{"total_count":2,"jobs":[{"status":"completed","conclusion":"failure"}]}`, true},
	} {
		h := failingHeadHost(t, checks, runs, c.jobs)
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("%s: CI failing %+v, want a fixer: %v", c.name, f.CIFailing, c.start)
		}
		p := stuckPR(h)
		if p.NoRunner == c.start {
			t.Fatalf("%s: Stuck sees no runner %v, want %v", c.name, p.NoRunner, !c.start)
		}
	}
}

// #1755: the dispatcher reads a failing head's CI again as merge decisions
// do: a newer "success" status from the pull request's author, an agent or
// whoever made an earlier commit (#2326, from the decision's list) doesn't
// hide a failure from the fixer; one from the CI itself does.
func TestRepoFactsCIFailingStatusFromAgent(t *testing.T) {
	t.Parallel()
	const green = `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":15368,"slug":"github-actions"}}]}`
	for _, c := range []struct {
		by    string
		start bool
	}{
		{"alex", true},           // the pull request's author
		{"dana", true},           // the head's author (#1841)
		{"erin", true},           // the head's committer (#1841)
		{"fay", true},            // an earlier commit's author (#2326)
		{"other-ci[bot]", false}, // the CI that failed, now green
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1"] = `{"author":{"login":"dana"},"committer":{"login":"erin"}}`
			h.extra["/repos/acme/app/commits/h1/check-runs"] = green
			h.extra["/repos/acme/app/commits/h1/status"] = `{"state":"success","total_count":1}`
			h.extra["/repos/acme/app/commits/h1/statuses"] = fmt.Sprintf(`[{"context":"other-ci","state":"success","created_at":%q,"creator":{"login":%q}},
				{"context":"other-ci","state":"failure","created_at":%q,"creator":{"login":"other-ci[bot]"}}]`, dts(-time.Minute), c.by, dts(-time.Hour))
		})
		ans := answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false)
		ans.people = []string{"dana", "erin", "fay"} // who made the pull request's commits
		h.app.keepAnswer(ans)
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("success from %s: CI failing %+v, want a fixer: %v", c.by, f.CIFailing, c.start)
		}
	}
}

// #1365: CI where only checks from other apps failed (a website preview),
// none of them required on the base branch, starts no fixer and is kept
// for the Stuck page with the app's name. A failed GitHub Actions check, a
// required check, a failing commit status, an app GitHub doesn't name, or
// required checks that can't be read still start one (fail closed).
func TestRepoFactsCIFailingOtherApp(t *testing.T) {
	t.Parallel()

	const preview = `{"name":"Cloudflare Pages","status":"completed","conclusion":"failure","app":{"id":7,"slug":"cloudflare-workers-and-pages","name":"Cloudflare Pages"}}`
	const tests = `{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions","name":"GitHub Actions"}}`
	const passed = `{"name":"test","status":"completed","conclusion":"success","app":{"id":15368,"slug":"github-actions","name":"GitHub Actions"}}`
	const noRules, unprotected = `[]`, `{"name":"main","protected":false}`
	const unreadable = `not JSON` // an answer that can't be read
	runs := func(list ...string) string {
		return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(list), strings.Join(list, ","))
	}
	for _, c := range []struct {
		name, checks, status, rules, branch string
		start                               bool
	}{
		{name: "preview only", checks: runs(passed, preview), rules: noRules, branch: unprotected},
		{name: "protected, preview not required", checks: runs(passed, preview), rules: noRules,
			branch: `{"name":"main","protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","contexts":["test"],"checks":[{"context":"test","app_id":15368}]}}}`},
		{name: "Actions failed too", checks: runs(tests, preview), rules: noRules, branch: unprotected, start: true},
		{name: "required by a ruleset", checks: runs(passed, preview), branch: unprotected, start: true,
			rules: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Cloudflare Pages"}]}}]`},
		{name: "required by branch protection", checks: runs(passed, preview), rules: noRules, start: true,
			branch: `{"name":"main","protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"everyone","contexts":["Cloudflare Pages"],"checks":[]}}}`},
		{name: "protection not shown", checks: runs(passed, preview), rules: noRules, branch: `{"name":"main","protected":true}`, start: true},
		{name: "rules unreadable", checks: runs(passed, preview), rules: unreadable, branch: unprotected, start: true},
		{name: "branch unreadable", checks: runs(passed, preview), rules: noRules, branch: unreadable, start: true},
		{name: "a commit status failed", checks: runs(passed, preview), status: `{"state":"failure","total_count":1}`, rules: noRules, branch: unprotected, start: true},
		{name: "app not named", checks: runs(passed, `{"name":"lint","status":"completed","conclusion":"failure","app":{"id":9}}`), rules: noRules, branch: unprotected, start: true},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1/check-runs"] = c.checks
			if c.status != "" {
				h.extra["/repos/acme/app/commits/h1/status"] = c.status
				// The strict read (#1755) reads each status, not the
				// combined state.
				h.extra["/repos/acme/app/commits/h1/statuses"] = `[{"context":"other-ci","state":"failure","creator":{"login":"other-ci[bot]"}}]`
			}
			if c.rules != "" {
				h.extra["/repos/acme/app/rules/branches/main"] = c.rules
			}
			if c.branch != "" {
				h.extra["/repos/acme/app/branches/main"] = c.branch
			}
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MergeCheck, PR: 1, Detail: "failure", At: dispatchNow.Add(-time.Hour)})
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("%s: CI failing %+v, want a fixer: %v", c.name, f.CIFailing, c.start)
		}
		wantApp, wantKind := "", needsNothing
		if !c.start {
			wantApp, wantKind = "Cloudflare Pages", otherApp
		}
		if got := h.app.cleanupHead("acme/app", 1, "h1"); got != wantKind {
			t.Fatalf("%s: remembered as %q, want %q", c.name, got, wantKind)
		}
		if got := h.app.otherAppHead("acme/app", 1, "h1"); got != wantApp {
			t.Fatalf("%s: other app %q, want %q", c.name, got, wantApp)
		}
		// Another head isn't the one remembered.
		if h.app.otherAppHead("acme/app", 1, "h2") != "" {
			t.Fatalf("%s: another head counted", c.name)
		}
		// The Stuck page says which app's check failed, not that no
		// fixer came (#1376).
		var why []string
		for _, it := range h.app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil) {
			if it.Ref == "PR #1" {
				why = append(why, it.Kind+": "+it.Why)
			}
		}
		other := len(why) == 1 && strings.HasPrefix(why[0], stuck.CIStopped+": A check from Cloudflare Pages failed on PR #1")
		if other == c.start {
			t.Fatalf("%s: stuck for #1: %q, want the other app's row: %v", c.name, why, !c.start)
		}
	}
}

// #1733: tests still running where the repository's own CI finished and
// only another app's check (not required) still runs are kept for the
// Stuck page, which shows them once that has lasted CIStoppedAfter. Own CI
// still running shows nothing, a head found that way isn't read again, one
// with nothing found is read again only after dispatchPendingReread, and a
// new head clears it.
func TestRepoFactsOtherAppPending(t *testing.T) {
	t.Parallel()

	const preview = `{"name":"Cloudflare Pages","status":"in_progress","app":{"id":7,"slug":"cloudflare-workers-and-pages","name":"Cloudflare Pages"}}`
	running := `{"name":"test","status":"in_progress","app":{"id":15368,"slug":"github-actions","name":"GitHub Actions"}}`
	passed := func(ago time.Duration) string {
		return fmt.Sprintf(`{"name":"test","status":"completed","conclusion":"success","completed_at":"%s","app":{"id":15368,"slug":"github-actions","name":"GitHub Actions"}}`, dts(-ago))
	}
	runs := func(list ...string) string {
		return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(list), strings.Join(list, ","))
	}
	setup := func(t *testing.T, head, checks string) *dispatchHost {
		t.Helper()
		h := newDispatchHost(t)
		h.set(func() {
			h.pulls = []string{agentPull(1, head, -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/"+head+"/check-runs"] = checks
			h.extra["/repos/acme/app/rules/branches/main"] = `[]`
			h.extra["/repos/acme/app/branches/main"] = `{"name":"main","protected":false}`
		})
		h.app.keepAnswer(answer(1, head, github.ChecksPending, mergerule.ReviewerAgent, false))
		return h
	}
	stuckFor := func(h *dispatchHost) []string {
		var why []string
		for _, it := range h.app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil) {
			if it.Ref == "PR #1" {
				why = append(why, it.Kind+": "+it.Why+" | "+it.Fix)
			}
		}
		return why
	}
	const want = stuck.CIStopped + ": A check from Cloudflare Pages on PR #1 has been running for 31 min and hasn't finished; Mergepace waits for it." +
		" | Open the pull request's Checks tab and run it again in Cloudflare Pages, or remove it from the repository. Checks: "

	t.Run("shown after 30 min", func(t *testing.T) {
		t.Parallel()
		h := setup(t, "h1", runs(passed(31*time.Minute), preview))
		h.facts(t)
		if apps, since := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "Cloudflare Pages" || !since.Equal(dispatchNow.Add(-31*time.Minute)) {
			t.Fatalf("kept %q since %v", apps, since)
		}
		if why := stuckFor(h); len(why) != 1 || !strings.HasPrefix(why[0], want) || !strings.HasSuffix(why[0], "/acme/app/pull/1/checks") {
			t.Fatalf("stuck for #1: %q, want %q…", why, want)
		}
		// Nothing more is read for it: the next run keeps what it read.
		h.set(func() { h.extra["/repos/acme/app/commits/h1/check-runs"] = runs(running) })
		h.facts(t)
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "Cloudflare Pages" {
			t.Fatalf("read again: kept %q", apps)
		}
		// A new head: not what was kept, so nothing shows for it.
		h.app.keepAnswer(answer(1, "h2", github.ChecksPending, mergerule.ReviewerAgent, false))
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h2"); apps != "" {
			t.Fatalf("new head: kept %q", apps)
		}
		if why := stuckFor(h); len(why) != 0 {
			t.Fatalf("new head, stuck for #1: %q", why)
		}
	})
	t.Run("not yet at 29 min", func(t *testing.T) {
		t.Parallel()
		h := setup(t, "h1", runs(passed(29*time.Minute), preview))
		h.facts(t)
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "Cloudflare Pages" {
			t.Fatalf("kept %q", apps)
		}
		if why := stuckFor(h); len(why) != 0 {
			t.Fatalf("stuck for #1: %q, want nothing", why)
		}
	})
	t.Run("own CI still running", func(t *testing.T) {
		t.Parallel()
		h := setup(t, "h1", runs(running, preview))
		h.facts(t)
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "" {
			t.Fatalf("kept %q", apps)
		}
		if got := h.app.cleanupHead("acme/app", 1, "h1"); got != needsNothing {
			t.Fatalf("remembered as %q, want nothing a failure needs", got)
		}
		if why := stuckFor(h); len(why) != 0 {
			t.Fatalf("stuck for #1: %q, want nothing", why)
		}
		// Own CI finishes: read again only after dispatchPendingReread.
		h.set(func() { h.extra["/repos/acme/app/commits/h1/check-runs"] = runs(passed(40*time.Minute), preview) })
		h.facts(t)
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "" {
			t.Fatalf("read again too soon: kept %q", apps)
		}
		later := dispatchNow.Add(dispatchPendingReread)
		h.app.Now = func() time.Time { return later }
		h.facts(t)
		if apps, _ := h.app.otherAppPendingHead("acme/app", 1, "h1"); apps != "Cloudflare Pages" {
			t.Fatalf("read again later: kept %q", apps)
		}
	})
}
