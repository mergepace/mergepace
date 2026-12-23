package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/wording"
)

// Every title of the design's table (docs/design/messages, "Check on a
// pull request"), with the status and conclusion each case had before the
// words changed: only the words change. Each message also passes the
// design's checks (message.Problems): at most 60 characters a title, no
// engineer words outside the fold, a next step, short sentences.
func TestCheckTitlesFollowTheDesign(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	starts, _ := checkSite(t, "", "")
	starts.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l1": {ID: "l1", Repo: "acme/app", Role: launcher.RoleReviewer},
	}}
	paused, _ := checkSite(t, "", "")
	if _, err := paused.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	until, _ := checkSite(t, "", "")
	// Its own clock, at noon: with the real one the pause ends the next day
	// from 22:00 UTC on, and the title then names the day.
	settleBackground(t, until)
	noon := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until.Now = func() time.Time { return noon }
	untilAt := noon.Add(2 * time.Hour)
	if _, err := until.setPause("acme/app", "octo", untilAt, mayPause); err != nil {
		t.Fatal(err)
	}
	notFinishedApp, _ := checkSite(t, "", "")
	notFinishedApp.noteCI("acme/app", 42, "abc123", cleanupMark{kind: notFinished})

	outcome := func(kind string, n int) mergerule.Decision {
		d := mergerule.Decision{Name: "Everything else", Outcome: mergerule.Outcome{Kind: kind}}
		switch kind {
		case mergerule.People:
			d.Outcome.People = n
		case mergerule.ReviewerAgent:
			d.Outcome.Reviewers = n
		}
		return d
	}
	allowed := func(kind string, n int) mergerule.Decision {
		d := outcome(kind, n)
		d.Allowed = true
		return d
	}
	never := outcome(mergerule.Never, 0)
	base := func(d mergerule.Decision, ci string) mergeAnswer {
		return mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: ci, Decision: d, hasFacts: true}
	}
	waitsCI := func(ci string) mergeAnswer {
		a := base(never, ci)
		a.WaitsForCI = true
		return a
	}
	braked := func(w checkmsg.Hold) mergeAnswer {
		a := base(allowed(mergerule.AgentMerges, 0), github.ChecksPassing)
		a.Allowed, a.brake, a.hold = false, "a hold's saved title", w
		return a
	}
	pausedBrake := func(s *Server) mergeAnswer {
		a := braked(checkmsg.MainRed(`"ci" failed`, "14:05 UTC", false))
		s.pausedTitle(&a)
		return a
	}
	draft := base(outcome(mergerule.ReviewerAgent, 0), github.ChecksPassing)
	draft.Draft = true
	twoReviewers := base(outcome(mergerule.ReviewerAgent, 2), github.ChecksPassing)
	twoReviewers.facts.Reviewers = []string{"reviewer-a"}
	twoPeople := base(outcome(mergerule.People, 2), github.ChecksPassing)
	twoPeople.facts.Approvals = 1
	principle := func(rep principleReport) func(*checkDraft, *mergeAnswer) {
		return func(d *checkDraft, a *mergeAnswer) { applyPrinciples(d, a, rep) }
	}
	block := principleResult{Rule: agentrules.Rule{Title: "Tests come with code", Principle: agentrules.Principle{CheckedBy: agentrules.ByRule, WhenFails: agentrules.SendBack}},
		Result: principles.Result{Outcome: principles.Fail, Reason: "no test file"}}
	review := principleResult{Rule: agentrules.Rule{Title: "Tests come with code", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}},
		Result: principles.Result{Outcome: waitingForReview}}
	watch := func(d *checkDraft, a *mergeAnswer) { checkmsg.Watch(&d.Check, a.Allowed && a.brake == "") }

	for _, c := range []struct {
		name               string
		app                *Server
		ans                mergeAnswer
		then               func(*checkDraft, *mergeAnswer)
		title              string
		status, conclusion string
		next               string // a part of Next, when the case is about it
	}{
		{"agent merges, people merge it", app, base(allowed(mergerule.AgentMerges, 0), github.ChecksPassing), nil, "Ready to merge", "completed", "success", "A person with write access merges it."},
		{"reviewer agent approved", app, base(allowed(mergerule.ReviewerAgent, 0), github.ChecksPassing), nil, "Ready to merge", "completed", "success", ""},
		{"tests running", app, waitsCI(github.ChecksPending), nil, "Waiting: tests are running", "in_progress", "", ""},
		{"no tests yet", app, waitsCI(github.ChecksNone), nil, "Waiting: tests haven't started", "in_progress", "", ""},
		{"tests failed", app, waitsCI(github.ChecksFailing), nil, "Blocked: tests failed", "completed", "failure", ""},
		{"tests didn't finish", notFinishedApp, waitsCI(github.ChecksFailing), nil, "Blocked: tests didn't finish", "completed", "failure", ""},
		{"tests stopped", app, waitsCI(github.ChecksStopped), nil, "Blocked: tests were stopped", "completed", "failure", ""},
		{"draft", app, draft, nil, "Waiting: it's still a draft", "in_progress", "", ""},
		{"a reviewer agent, one can start", starts, base(outcome(mergerule.ReviewerAgent, 0), github.ChecksPassing), nil, "Waiting: a reviewer agent must approve", "in_progress", "", "Mergepace starts a reviewer agent"},
		{"a reviewer agent, none can start", app, base(outcome(mergerule.ReviewerAgent, 0), github.ChecksPassing), nil, "Needs a person: start a reviewer", "in_progress", "", "A person starts a reviewer agent"},
		{"2 reviewer agents", starts, twoReviewers, nil, "Waiting: reviewer agents, 1 of 2 approved", "in_progress", "", ""},
		{"1 person", app, base(outcome(mergerule.People, 1), github.ChecksPassing), nil, "Needs a person: approve it", "in_progress", "", "A person with write access approves it."},
		{"2 people", app, twoPeople, nil, "Needs a person: 1 of 2 approved", "in_progress", "", ""},
		{"nobody merges it", app, base(never, github.ChecksPassing), nil, "Blocked: your rules say nobody merges this", "completed", "failure", ""},
		{"main moved", app, braked(checkmsg.FreshBase(false, "main", "folder internal/web", false)), nil, "Waiting: tests must run with the latest main", "in_progress", "", "Update the branch"},
		{"another first", app, braked(checkmsg.FreshFirst(12, "folder internal/web")), nil, "Waiting: #12 merges first", "in_progress", "", ""},
		{"in a merge train", app, braked(checkmsg.Train(3, "main", true)), nil, "Waiting: being tested together with 3 others", "in_progress", "", ""},
		{"main broken", app, braked(checkmsg.MainRed(`"ci" failed`, "14:05 UTC", false)), nil, "Waiting: main is broken since 14:05 UTC", "in_progress", "", ""},
		{"paused, no end", paused, pausedBrake(paused), nil, "Needs a person: merging is paused", "in_progress", "", "An admin resumes merging."},
		{"paused until", until, pausedBrake(until), nil, "Waiting: merging is paused until " + wording.Time(until.Now(), untilAt), "in_progress", "", ""},
		{"main unread", app, braked(checkmsg.MainUnread), nil, "Can't tell: main's tests couldn't be read", "in_progress", "", ""},
		{"which first unread", app, braked(checkmsg.FreshUnread), nil, "Can't tell: which one merges first", "in_progress", "", ""},
		{"settings unread", app, braked(checkmsg.SettingsUnread), nil, "Can't tell: the settings couldn't be read", "in_progress", "", ""},
		{"principle fails", app, base(allowed(mergerule.AgentMerges, 0), github.ChecksPassing), principle(principleReport{Lines: []principleResult{block}}), "Blocked: fails “Tests come with code”", "completed", "failure", ""},
		{"principle waits for review", app, base(allowed(mergerule.AgentMerges, 0), github.ChecksPassing), principle(principleReport{Lines: []principleResult{review}}), "Waiting: a review of “Tests come with code”", "in_progress", "", ""},
		{"watching, would merge", app, base(allowed(mergerule.AgentMerges, 0), github.ChecksPassing), watch, "Watching only: it would merge", "completed", "neutral", ""},
		{"watching, would wait", app, waitsCI(github.ChecksPending), watch, "Watching only: it would wait", "completed", "neutral", ""},
	} {
		ans := c.ans
		d := c.app.checkDraftOf(ans, c.app.checkHeld(ans))
		if c.then != nil {
			c.then(&d, &ans)
		}
		run := c.app.renderCheck(d, ans.Repo, ans.PR)
		if run.Output.Title != c.title || run.Status != c.status || run.Conclusion != c.conclusion {
			t.Errorf("%s: %q %s %q, want %q %s %q", c.name, run.Output.Title, run.Status, run.Conclusion, c.title, c.status, c.conclusion)
		}
		if !strings.Contains(d.Message.Next, c.next) {
			t.Errorf("%s: next %q, want %q", c.name, d.Message.Next, c.next)
		}
		if p := message.Problems(message.Entry{Name: c.name, Message: d.Message, Places: []message.Place{message.PlaceCheck}}); len(p) > 0 {
			t.Errorf("%s: %q breaks the design: %v", c.name, message.Check(d.Message).Body, p)
		}
	}

	for _, c := range []struct {
		err   error
		title string
	}{
		{github.ErrTooManyReviews, "Can't tell: too many reviews to read"},
		{errTooManyClaims, "Can't tell: who built it"},
		{errNoDatabase, "Can't tell: Mergepace's database is down"},
		{errClosed, "Can't tell: whether this can merge"},
	} {
		d := undecidedDraft(&undecidedError{head: "abc123", err: c.err})
		if d.Message.Title() != c.title || d.Status != "completed" || d.Conclusion != "failure" {
			t.Errorf("%v: %q %s %q", c.err, d.Message.Title(), d.Status, d.Conclusion)
		}
		if p := message.Problems(message.Entry{Name: c.title, Message: d.Message, Places: []message.Place{message.PlaceCheck}}); len(p) > 0 {
			t.Errorf("%s breaks the design: %v", c.title, p)
		}
	}
}

// The check's text is why, Next, the facts, then the fold for engineers
// with the rule, its level and the commit, then the links: in that order.
func TestCheckTextOrder(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	withPublicURL(t, app)
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123def456", CI: github.ChecksPassing, hasFacts: true,
		Decision: mergerule.Decision{Name: "Everything else", Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
			Why: "No rule matches, so the default applies. Reviewer agent approves. It can't be merged yet."},
		checklist: []prchecks.Item{{Line: prchecks.Docs, Text: "no docs file"}}}
	sum := app.checkRun(ans).Output.Summary
	order := []string{
		"The rule “Everything else” needs a reviewer agent's approval.",
		"**Next:** ",
		"- ✓ Tests passed\n- ! Approvals: 0 of 1\n- ! Reminder: no docs file",
		"<details><summary>For engineers</summary>",
		"Rule: “Everything else”, from this repository. Commit `abc123d`.",
		"Decided: No rule matches",
		"</details>",
		"[Why it waits](https://merge.example/r/acme/app/pr/42) · [See the rules](https://merge.example/r/acme/app/rules?pr=42)",
	}
	at := 0
	for _, part := range order {
		i := strings.Index(sum[at:], part)
		if i < 0 {
			t.Fatalf("%q missing or out of order in:\n%s", part, sum)
		}
		at += i + len(part)
	}
	if !strings.HasPrefix(sum, order[0]) || !strings.HasSuffix(sum, order[len(order)-1]) {
		t.Fatalf("text doesn't start with why and end with the links:\n%s", sum)
	}
}

// An approval names the reviewer's role only: the check is public, so the
// reviewer's session name, start ID and key maker stay off it. can_merge's
// why keeps them.
func TestCheckLeavesOutWhoApproved(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	who := "Approved by reviewer-a@l-9f3c-s-7f3c01 (through an access key made by octo). "
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksPassing,
		Decision: mergerule.Decision{Name: "Everything else", Allowed: true, Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
			Why: "No rule matches, so the default applies. Reviewer agent approves. " + who + "It can be merged now.", Approved: who}}
	run := app.checkRun(ans)
	for _, bad := range []string{"reviewer-a", "l-9f3c", "s-7f3c01", "access key", "octo"} {
		if strings.Contains(run.Output.Title+run.Output.Summary, bad) {
			t.Errorf("the check names %q:\n%s", bad, run.Output.Summary)
		}
	}
	if !strings.HasPrefix(run.Output.Summary, "A reviewer agent approved it and tests passed.") || !strings.Contains(run.Output.Summary, "Decided: No rule matches, so the default applies. Reviewer agent approves. It can be merged now.") {
		t.Errorf("summary %q", run.Output.Summary)
	}
	if !strings.Contains(ans.Why, who) {
		t.Errorf("can_merge's why lost who approved: %q", ans.Why)
	}
}

// Who merges a ready pull request is Mergepace's own merge decision
// (mergesItself), never a second guess: an agent's pull request with no
// task claimed through Mergepace is merged by a person, and a builder's
// pull request on a branch of its own whose task its author claimed
// (#3331) is merged by Mergepace.
func TestCheckSaysWhoMerges(t *testing.T) {
	t.Parallel()

	const person, itself = "A person with write access merges it.", "Nothing to do. Mergepace merges it."
	claimed, _ := approvedSite(t, true)
	unclaimed, _ := unclaimedSite(t, true)
	builder, _ := builderSite(t, 7)
	off, _ := approvedSite(t, false)
	for _, c := range []struct {
		name    string
		app     *Server
		byAgent bool
		next    string
	}{
		{"an agent's, its task claimed", claimed, true, itself},
		{"an agent's, no task claimed", unclaimed, true, person},
		{"its author claimed the task", builder, false, itself},
		{"merging off", off, true, person},
	} {
		ans, err := c.app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil || !ans.Allowed || ans.byAgent != c.byAgent {
			t.Fatalf("%s: allowed %v, byAgent %v, %v (%s)", c.name, ans.Allowed, ans.byAgent, err, ans.Why)
		}
		if got, want := c.app.mergesItself(context.Background(), ans), c.next == itself; got != want {
			t.Errorf("%s: mergesItself %v, want %v", c.name, got, want)
		}
		if d := c.app.checkDraftOf(ans, false); d.Message.Next != c.next {
			t.Errorf("%s: next %q, want %q", c.name, d.Message.Next, c.next)
		}
	}
	// History that can't be read says a person merges it (fail closed).
	claimed.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, errors.New("down") }
	builderAns := ownClaimAnswer()
	builder.TaskClaims = claimed.TaskClaims
	if d := builder.checkDraftOf(builderAns, false); d.Message.Next != person {
		t.Errorf("history down: next %q", d.Message.Next)
	}
}
