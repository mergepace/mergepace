package stuck

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// review_not_started: its words, and its fix with and without the
// dispatcher (#664).
func TestFindReviewNotStarted(t *testing.T) {
	for _, starting := range []bool{true, false} {
		got := Find(Facts{Now: now, Events: recent, LastAsked: now, Starting: starting, PRs: []PR{notStarted(time.Hour)}})
		if len(got) != 1 || got[0].Kind != ReviewNotStarted || got[0].Ref != "PR #12" || !got[0].Since.Equal(at(time.Hour)) ||
			got[0].Why != "Tests passed on PR #12 1 h ago, and no reviewer has been started for it or handed it." {
			t.Fatalf("starting %v: %+v", starting, got)
		}
		if want := reviewNotStartedFix(starting); got[0].Fix != want {
			t.Errorf("starting %v: fix %q, want %q", starting, got[0].Fix, want)
		}
	}
	if !strings.Contains(reviewNotStartedFix(true), "“How many at once?” under Reviewers") || !strings.Contains(reviewNotStartedFix(false), "add a reviewer connection") {
		t.Errorf("fixes: %q / %q", reviewNotStartedFix(true), reviewNotStartedFix(false))
	}
}

// #1494: a head a reviewer Mergepace started already approved gets no
// other start, so it isn't review_not_started: its item says why and what
// to do, and the dispatcher's hold isn't listed again. A hold for a pull
// request not listed still shows, with its fix.
func TestFindStartApproved(t *testing.T) {
	hold := HeldReason{Why: dispatch.StartApprovedWhy(12, false), Since: at(time.Hour), Code: string(dispatch.HeldStartApproved), PR: "#12"}
	for _, p := range []PR{notStarted(time.Hour), waitingReview(time.Hour)} {
		got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
		if len(got) != 1 || got[0].Kind != ReviewWaiting || got[0].Ref != "PR #12" ||
			got[0].Why != "PR #12 was approved by a reviewer Mergepace started; another start would count as the same reviewer. It still needs a reviewer agent's approval (0 so far)." ||
			got[0].Fix != StartApprovedFix {
			t.Fatalf("reviewer on %v: %+v", p.ReviewerOn, got)
		}
	}
	// A hold whose pull request's rule isn't known to need 2: the old fix,
	// with no Rules address (#1778).
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, Held: []HeldReason{hold}})
	if len(got) != 1 || got[0].Kind != Held || got[0].Why != hold.Why || got[0].Fix != StartApprovedFix || got[0].RulesPage() != "" {
		t.Fatalf("hold alone: %+v", got)
	}
	// A hold whose pull request's rule needs 2 (not listed on its own:
	// its tests still run): the three fixes and the Rules address, which
	// the page shows as a link instead.
	p := waitingReview(time.Hour)
	p.Needed, p.Tests = 2, TestsRunning
	got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	var h Item
	for _, it := range got {
		if it.Kind == Held {
			h = it
		}
	}
	want := "Pick another account for a reviewer on the Agents page, or lower the rule to 1 reviewer agent."
	if h.Fix != want+" Open: /r/acme/app/agents?open=connections Rules: /r/acme/app/merging" || h.PageFix() != want || h.RulesPage() != "/r/acme/app/merging" {
		t.Errorf("hold, rule needs 2: %+v (page fix %q, rules %q)", h, h.PageFix(), h.RulesPage())
	}
	if want := "#12 needs 2 reviewer agents, but Mergepace's own starts count as one."; h.Why != want {
		t.Errorf("hold, rule needs 2: why %q, want %q", h.Why, want)
	}
	// The sentence names the rule's count (#2122).
	p.Needed = 3
	got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	h = Item{}
	for _, it := range got {
		if it.Kind == Held {
			h = it
		}
	}
	if want := "#12 needs 3 reviewer agents, but Mergepace's own starts count as one."; h.Why != want {
		t.Errorf("hold, rule needs 3: why %q, want %q", h.Why, want)
	}
	// A hold whose pull request's rule needs 1 (e.g. the start's approval
	// didn't count): the dispatcher's sentence and the old fix, never
	// "lower the rule".
	p.Needed = 1
	got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	h = Item{}
	for _, it := range got {
		if it.Kind == Held {
			h = it
		}
	}
	if h.Why != hold.Why || h.Fix != StartApprovedFix || h.RulesPage() != "" ||
		strings.Contains(h.Why, "lower the rule") || strings.Contains(h.Fix, "lower the rule") {
		t.Errorf("hold, rule needs 1: %+v", h)
	}
}

// startsCountAsOne is the board's Why and fix for
// a start_approved hold whose rule needs 2 or more (#2122), and nothing
// for a rule needing 1 or another hold.
func TestStartsCountAsOneWords(t *testing.T) {
	t.Parallel()
	hold := HeldReason{Code: string(dispatch.HeldStartApproved), PR: "#12"}
	why, fix, ok := startsCountAsOne(hold, 2, "acme/app", false)
	if !ok || why != "#12 needs 2 reviewer agents, but Mergepace's own starts count as one." ||
		fix != "Pick another account for a reviewer on the Agents page, or lower the rule to 1 reviewer agent. Open: /r/acme/app/agents?open=connections Rules: /r/acme/app/merging" {
		t.Errorf("needs 2: %q %q %v", why, fix, ok)
	}
	if _, _, ok := startsCountAsOne(hold, 1, "acme/app", false); ok {
		t.Error("needs 1: the needs-2 words")
	}
	if _, _, ok := startsCountAsOne(HeldReason{Code: string(dispatch.HeldMostAgents), PR: "#12"}, 2, "acme/app", false); ok {
		t.Error("another hold: the needs-2 words")
	}
}

// #1778: a pull request whose rule needs 2 reviewer agents, approved by a
// reviewer Mergepace started, says that Mergepace's own starts count as
// one and gives the three fixes with the Rules page's address (the page
// leaves the address off: its Rules tab is one click away). One start
// still counts as one reviewer: it isn't counted as more.
func TestFindStartApprovedNeedsTwo(t *testing.T) {
	t.Parallel()
	hold := HeldReason{Why: dispatch.StartApprovedWhy(12, false), Since: at(time.Hour), Code: string(dispatch.HeldStartApproved), PR: "#12"}
	p := waitingReview(time.Hour)
	p.Needed, p.Approvals = 2, 1
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	if len(got) != 1 || got[0].Kind != ReviewWaiting || got[0].Ref != "PR #12" {
		t.Fatalf("items = %+v, want one review_waiting item for PR #12", got)
	}
	if want := "PR #12 needs 2 reviewer agents, but Mergepace's own starts count as one, and one of them already approved it (1 so far)."; got[0].Why != want {
		t.Errorf("why %q, want %q", got[0].Why, want)
	}
	if want := StartsCountAsOneFix + " Open: /r/acme/app/agents?open=connections Rules: /r/acme/app/merging"; got[0].Fix != want {
		t.Errorf("fix %q, want %q", got[0].Fix, want)
	}
	if fix := got[0].PageFix(); fix != StartsCountAsOneFix {
		t.Errorf("page fix %q, want %q", fix, StartsCountAsOneFix)
	}
	// Without the repository, no address.
	got = Find(Facts{Now: now, Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	if len(got) != 1 || got[0].Fix != StartsCountAsOneFix {
		t.Errorf("no repository: %+v", got)
	}
}

// #2736: a pull request approved without the Approve line after its
// builder answered, once the reviewer started to post it didn't: its
// changes_not_fixed item says what's really wrong and what a person does,
// never "Start a builder", and the hold isn't listed a second time.
func TestFindApprovedWithoutLine(t *testing.T) {
	t.Parallel()
	why := dispatch.ApprovedNoLineWhy(2730, "f6c720e")
	p := PR{Number: 2730, HeadPushed: at(3 * time.Hour), TestsSince: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + time.Minute), Tests: TestsPassing, Needs: NeedsNothing, MergeAllowed: true, AllowedSince: at(time.Hour)}
	got := Find(Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldApprovedNoLine), PR: "#2730", Task: "#856"}}})
	if len(got) != 1 {
		t.Fatalf("items %+v, want only the pull request's own", got)
	}
	i := got[0]
	if i.Kind != ChangesNotFixed || i.Ref != "PR #2730" || i.Why != why || i.Fix != "If #2730 can merge, post that line on it yourself; if not, ask for changes again." {
		t.Errorf("item %+v", i)
	}
	if !strings.HasPrefix(i.Why, "The request for changes on #2730 stays until a reviewer posts `Review on f6c720e: Approve`") || strings.Contains(i.Fix, "Start a builder") {
		t.Errorf("item %+v doesn't say what's wrong, or says to start a builder", i)
	}
	// Without that hold, the item is as before.
	got = Find(Facts{Now: now, Repo: "acme/app", PRs: []PR{p}})
	if len(got) != 1 || got[0].Fix != fixes[ChangesNotFixed] {
		t.Errorf("without the hold: %+v", got)
	}
}

// #2739: a pull request whose requested changes wait for something other
// than a builder: its changes_not_fixed item says that hold's words and
// fix, never "Start a builder", and the hold isn't listed a second time.
// The builder answered and nothing was approved (changes_answered); a
// person's review stands after an approval (review_stands); a reviewer
// Mergepace started approved it under a rule needing 2 reviewer agents
// (start_approved, in its 2-reviewer words).
func TestFindChangesWaitingForOthers(t *testing.T) {
	t.Parallel()
	answeredWhy := "#2730's builder answered the review without pushing a change: it waits for a second review of the same commit, not for a builder."
	for _, c := range []struct {
		name    string
		code    dispatch.HoldCode
		why     string
		needed  int
		wantWhy string
		wantFix string
	}{
		{"answered", dispatch.HeldChangesAnswered, answeredWhy, 1, answeredWhy,
			"It waits for a second review of the same commit: review #2730 yourself, or wait for a reviewer."},
		{"review stands", dispatch.HeldReviewStands, dispatch.ReviewStandsWhy(2730), 1, dispatch.ReviewStandsWhy(2730),
			"Ask whoever asked for changes on #2730 to review it again; if it still needs changes, fix it yourself."},
		{"start approved, 2 reviewer agents", dispatch.HeldStartApproved, dispatch.StartApprovedWhy(2730, false), 2, "#2730 needs 2 reviewer agents, but Mergepace's own starts count as one.",
			"Pick another account for a reviewer on the Agents page, or lower the rule to 1 reviewer agent. Open: /r/acme/app/agents?open=connections Rules: /r/acme/app/merging"},
	} {
		needs := NeedsNothing
		if c.needed >= 2 {
			needs = NeedsReviewer
		}
		p := PR{Number: 2730, HeadPushed: at(3 * time.Hour), TestsSince: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + time.Minute), Tests: TestsPassing, Needs: needs, Needed: c.needed}
		got := Find(Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
			Held: []HeldReason{{Why: c.why, Since: at(time.Hour), Code: string(c.code), PR: "#2730", Task: "#856"}}})
		if len(got) != 1 {
			t.Fatalf("%s: items %+v, want only the pull request's own", c.name, got)
		}
		if i := got[0]; i.Kind != ChangesNotFixed || i.Ref != "PR #2730" || i.Why != c.wantWhy || i.Fix != c.wantFix || strings.Contains(i.Fix, "Start a builder") {
			t.Errorf("%s: item %+v, want why %q, fix %q", c.name, i, c.wantWhy, c.wantFix)
		}
	}
	// A hold for another pull request changes nothing here.
	p := PR{Number: 2730, HeadPushed: at(3 * time.Hour), TestsSince: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + time.Minute), Tests: TestsPassing}
	got := Find(Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
		Held: []HeldReason{{Why: answeredWhy, Since: at(time.Hour), Code: string(dispatch.HeldChangesAnswered), PR: "#9"}}})
	for _, i := range got {
		if i.Ref == "PR #2730" && i.Fix != fixes[ChangesNotFixed] {
			t.Errorf("another pull request's hold: %+v", i)
		}
	}
}

// #2881: a head a reviewer Mergepace started already approved says so,
// with what to do, even when the dispatcher's last run gave no
// start_approved hold for it: never "Start the reviewer". A head no started
// reviewer approved still says to start one.
func TestFindStartApprovedWithoutHold(t *testing.T) {
	t.Parallel()
	p := waitingReview(time.Hour)
	p.Needed, p.Approvals, p.ReviewerOn, p.StartApproved = 2, 1, true, true
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
	if len(got) != 1 || got[0].Kind != ReviewWaiting || got[0].PageFix() != StartsCountAsOneFix {
		t.Fatalf("needs 2: %+v", got)
	}
	p.Needed = 1
	p.Approvals = 0
	got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
	if len(got) != 1 || got[0].Kind != ReviewWaiting || got[0].Fix != StartApprovedFix {
		t.Fatalf("needs 1: %+v", got)
	}
	p.Needed, p.Approvals, p.StartApproved = 2, 1, false
	got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
	if len(got) != 1 || got[0].Kind != ReviewWaiting || got[0].Fix != fixes[ReviewWaiting] {
		t.Fatalf("no started reviewer approved it: %+v", got)
	}
}

// #2904: for a pull request a person's account opened, the code host won't
// let that person approve it, so the fix never says "approve it yourself":
// it leads with a reviewer key on the Agents page (linked). A bot's or an
// unknown author keeps today's words.
func TestFindStartApprovedPersonAuthor(t *testing.T) {
	t.Parallel()
	hold := HeldReason{Why: dispatch.StartApprovedWhy(12, true), Since: at(time.Hour), Code: string(dispatch.HeldStartApproved), PR: "#12"}
	for _, person := range []bool{true, false} {
		// A rule needing 2, from the hold and from the pull request alone.
		p := waitingReview(time.Hour)
		p.Needed, p.Approvals, p.AuthorPerson = 2, 1, person
		for name, f := range map[string]Facts{
			"hold":    {Held: []HeldReason{hold}},
			"no hold": {},
		} {
			q := p
			q.StartApproved = name == "no hold"
			f.Now, f.Repo, f.Events, f.LastAsked, f.Starting, f.PRs = now, "acme/app", recent, now, true, []PR{q}
			got := Find(f)
			if len(got) != 1 {
				t.Fatalf("person %v, %s: %+v", person, name, got)
			}
			if want := StartsCountAsOneFixFor(person); got[0].PageFix() != want {
				t.Errorf("person %v, %s: page fix %q, want %q", person, name, got[0].PageFix(), want)
			}
			if !strings.Contains(got[0].Fix, " Open: /r/acme/app/agents?open=connections") || got[0].AgentsPage() != "/r/acme/app/agents?open=connections" {
				t.Errorf("person %v, %s: fix %q, agents page %q", person, name, got[0].Fix, got[0].AgentsPage())
			}
			if got[0].RulesPage() != "/r/acme/app/merging" || strings.Contains(got[0].PageFix(), "yourself") {
				t.Errorf("person %v, %s: fix %q", person, name, got[0].Fix)
			}
		}
		// A rule needing 1: the item and the hold's own item.
		p.Needed, p.Approvals, p.StartApproved = 1, 0, true
		got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
		if len(got) != 1 || got[0].PageFix() != StartApprovedFixFor(person) || strings.Contains(got[0].PageFix(), "yourself") {
			t.Errorf("person %v, needs 1: %+v", person, got)
		}
	}
	if got := StartApprovedFixPerson; strings.Contains(got, "yourself") || !strings.HasPrefix(got, "Pick another account for a reviewer on the Agents page") {
		t.Errorf("person fix %q", got)
	}
	if got := StartsCountAsOneFixPerson; !strings.HasPrefix(got, "Pick another account for a reviewer on the Agents page") || !strings.HasSuffix(got, "or lower the rule to 1 reviewer agent.") {
		t.Errorf("person fix %q", got)
	}
	// A held pull request with no known author gets the same words (#3536).
	p := waitingReview(time.Hour)
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
	for _, it := range got {
		if strings.Contains(it.Fix, "yourself") {
			t.Errorf("unknown author: %+v", it)
		}
	}
}

// #2904: a start_approved hold under requested changes also leaves out
// "approve it yourself" for a person's pull request.
func TestFindStartApprovedChangesPersonAuthor(t *testing.T) {
	t.Parallel()
	hold := HeldReason{Why: dispatch.StartApprovedWhy(12, true), Since: at(time.Hour), Code: string(dispatch.HeldStartApproved), PR: "#12"}
	for _, person := range []bool{true, false} {
		p := PR{Number: 12, HeadPushed: at(6 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + time.Minute), Tests: TestsPassing, Needs: NeedsReviewer, Needed: 1, AuthorPerson: person}
		got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}, Held: []HeldReason{hold}})
		if len(got) != 1 || got[0].Kind != ChangesNotFixed || got[0].PageFix() != StartApprovedFixFor(person) {
			t.Errorf("person %v: %+v", person, got)
		}
	}
}

// #3077: a head whose reviewers ended without a verdict that counts shows
// as review_not_counted with the hold's words and what to do, in place of
// the waiting item for the same pull request.
func TestFindReviewNotCounted(t *testing.T) {
	t.Parallel()
	why := dispatch.ReviewNotCountedWhy(2953, "7459363aaaa", time.Time{})
	p := PR{Number: 2953, HeadPushed: at(5 * time.Hour), TestsSince: at(5 * time.Hour), Tests: TestsPassing, Needs: NeedsReviewer, Needed: 1, ReviewerOn: true}
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldReviewNotCounted), PR: "#2953"}}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("items %+v, want only review_not_counted", got)
	}
	i := got[0]
	if i.Kind != ReviewNotCounted || i.Ref != "PR #2953" || i.Why != why || !strings.Contains(i.Fix, "#2953") || !strings.Contains(i.Fix, "push a change") {
		t.Errorf("item %+v, want review_not_counted for PR #2953 with its why and a fix", i)
	}
	// No hold (a new head, or a verdict): the item is gone.
	f.Held = nil
	for _, i := range Find(f) {
		if i.Kind == ReviewNotCounted {
			t.Errorf("item %+v without a hold", i)
		}
	}
}

// #2949: a head whose reviewer approvals were refused for the account rule
// says so and gives the fix that works, not "Start the reviewer". Without
// a refusal the text is unchanged.
func TestFindApprovalRefused(t *testing.T) {
	t.Parallel()
	for _, reviewerOn := range []bool{true, false} {
		p := waitingReview(time.Hour)
		p.ReviewerOn = reviewerOn
		p.ApprovalRefused = true
		// #3216: refused at the hand-out, nobody reviewed: no review claimed.
		got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
		if len(got) != 1 || got[0].Kind != ReviewWaiting ||
			got[0].Why != "Reviewer runs can't approve PR #12 here: they sign in as the builders' account." ||
			!strings.HasPrefix(got[0].Fix, "Approve it yourself on the code host, or fix the reviewer setup on the Agents page.") {
			t.Fatalf("reviewer on %v, not reviewed: %+v", reviewerOn, got)
		}
		p.ApprovalReviewed = true
		got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
		if len(got) != 1 || got[0].Kind != ReviewWaiting ||
			got[0].Why != "Reviewer runs found nothing blocking on PR #12, but their approvals can't count here: they sign in as the builders' account." ||
			!strings.HasPrefix(got[0].Fix, "Approve it yourself on the code host, or fix the reviewer setup on the Agents page.") {
			t.Fatalf("reviewer on %v: %+v", reviewerOn, got)
		}
		p.AuthorPerson = true
		got = Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
		if len(got) != 1 || strings.Contains(got[0].Fix, "yourself") {
			t.Fatalf("a person's pull request says to approve it yourself: %+v", got)
		}
	}
	// #3144: refused while Forge didn't answer: wait, nothing to fix.
	u := waitingReview(time.Hour)
	u.ApprovalRefused, u.ApprovalUnanswered = true, true
	if got := Find(Facts{Now: now, Host: "Forge", Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{u}}); len(got) != 1 ||
		!strings.Contains(got[0].Why, "Forge's API limit was low") || !strings.HasPrefix(got[0].Fix, "Wait") || strings.Contains(got[0].Fix, "reviewer setup") {
		t.Fatalf("unanswered refusal says wait: %+v", got)
	}
	p := waitingReview(time.Hour)
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, PRs: []PR{p}})
	if len(got) != 1 || strings.Contains(got[0].Why, "approvals can't count") {
		t.Fatalf("no refusal changes the text: %+v", got)
	}
}

// #1135: a pull request that changes no files shows as no_changes with the
// hold's words and the fix, in place of the failing item a builder would
// be started for.
func TestFindNoChanges(t *testing.T) {
	t.Parallel()
	why := dispatch.NoChangesWhy(1128)
	p := PR{Number: 1128, HeadPushed: at(5 * time.Hour), TestsSince: at(5 * time.Hour), Tests: TestsFailing}
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldNoChanges), PR: "#1128"}}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("items %+v, want only no_changes", got)
	}
	if i := got[0]; i.Kind != NoChanges || i.Ref != "PR #1128" || i.Why != why || i.Fix != NoChangesFix || !strings.Contains(i.Fix, "Close this pull request") {
		t.Errorf("item %+v, want no_changes for PR #1128 with its why and fix", i)
	}
	// No hold (a new head changes files): the item is gone.
	f.Held = nil
	for _, i := range Find(f) {
		if i.Kind == NoChanges {
			t.Errorf("item %+v without a hold", i)
		}
	}
}

// #3471: a pull request sent back for a failing principle "Most review
// rounds" times shows as send_back_rounds with the hold's words and what
// a person does, never "start a builder".
func TestFindSendBackRounds(t *testing.T) {
	t.Parallel()
	why := dispatch.SendBackRoundsWhy(dispatch.FailedPrinciple{ID: "repo:p1", Title: "Tests with code"}, 3, 0, 812)
	f := Facts{Now: now, Repo: "acme/app",
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldSendBackRounds), PR: "#812", Task: "#40"}}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("items %+v, want only send_back_rounds", got)
	}
	i := got[0]
	if i.Kind != SendBackRounds || i.Ref != "PR #812" || i.Why != "Tests with code failed 3 times on #812." ||
		!strings.HasPrefix(i.Fix, "Look at it") || !strings.Contains(i.Fix, "#812") || strings.Contains(i.Fix, "Start a builder") {
		t.Errorf("item %+v, want send_back_rounds for PR #812 with its why and what to do", i)
	}
	// A newer head that passes: no hold, no item.
	f.Held = nil
	if got := Find(f); len(got) != 0 {
		t.Errorf("items %+v without a hold", got)
	}
}

// An approved pull request held back because its branch couldn't be
// brought up to date shows as approved_not_merged with that hold (#4285).
func TestFindApprovedBehindMain(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{{
		Number: 31, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HoldSince: at(4 * time.Hour),
		HoldWhy: "The base branch moved under it and Mergepace couldn't merge it into the branch.", HoldFix: "A builder is started to merge the base branch into it.",
	}}}
	items := Find(f)
	if len(items) != 1 || items[0].Kind != ApprovedNotMerged || !strings.Contains(items[0].Why, "couldn't merge it into the branch") {
		t.Fatalf("items = %+v", items)
	}
}

// An Asked carries its options and the recommended one as plain text, and
// they don't change the item shown for the question today.
func TestAskedCarriesOptions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	a := Asked{Ref: "#9", Since: now.Add(-NeedsAnswerAfter - time.Hour), Line: "Needs a person: which?",
		Options: []string{"<b>keep</b>", "drop"}, Recommended: 2}
	items := askedItems(Facts{Now: now, QuestionLabel: "needs-answer", Asked: []Asked{a}})
	if len(items) != 1 || items[0].Kind != NeedsAnswer || !strings.Contains(items[0].Why, a.Line) || strings.Contains(items[0].Why, "keep") {
		t.Fatalf("got %+v", items)
	}
	if a.Options[0] != "<b>keep</b>" || a.Recommended != 2 {
		t.Errorf("options changed: %+v", a)
	}
}

// A refused approval that couldn't be checked names the host from Facts.Host.
func TestApprovalUnansweredNamesHost(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{"Forge": "Forge's API limit", "": "the code host's API limit"} {
		p := PR{Number: 12, HeadPushed: at(3 * time.Hour), TestsSince: at(2 * time.Hour), Tests: TestsPassing, Needs: NeedsReviewer, Needed: 1, ApprovalRefused: true, ApprovalUnanswered: true}
		f := Facts{Now: now, Host: host, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
		var found bool
		for _, it := range Find(f) {
			if it.Kind == ReviewWaiting && strings.Contains(it.Why, want) && strings.Contains(it.Fix, hostWords(host)+" answers") {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: no review_waiting item naming %q: %+v", host, want, Find(f))
		}
	}
}

// #5612: while paused, the item for new work (which stands for no_agent and
// no_merges) and changes_not_fixed say the pause is why and point to Resume,
// never to launchers or "Start a builder".
func TestFindWhilePausedNoAgentNoMergesChanges(t *testing.T) {
	t.Parallel()
	changes := PR{Number: 7, HeadPushed: at(5 * time.Hour), ChangesAsked: at(4 * time.Hour), Tests: TestsPassing, TestsSince: at(5 * time.Hour)}
	for _, paused := range []string{PauseAll, PauseStarts} {
		got := Find(Facts{Now: now, Host: "Forge", Repo: "acme/app", Starting: true, Paused: paused,
			Tasks: []Task{{Ref: "#1", Ready: true}}, LastAsked: at(NoAgentAfter + tick), WatchedSince: at(30 * time.Hour),
			Events: []events.Event{{At: at(NoMergesAfter + tick), Repo: "o/r", Kind: events.PRMerged, PR: 1}},
			PRs:    []PR{changes}})
		seen := map[string]bool{}
		for _, it := range got {
			seen[it.Kind] = true
			words := strings.TrimSuffix(pausedWords(paused), ".")
			if !strings.Contains(it.Fix, resumeFix(paused)) || !strings.Contains(strings.ToLower(it.Why), words) {
				t.Errorf("%s: %s: why %q, fix %q: want the pause and Resume", paused, it.Kind, it.Why, it.Fix)
			}
			for _, bad := range []string{"builders are scheduled", "Start a builder", "launcher", "work isn't landing"} {
				if strings.Contains(it.Fix, bad) {
					t.Errorf("%s: %s fix mentions %q: %q", paused, it.Kind, bad, it.Fix)
				}
			}
		}
		if len(got) != 2 || !seen[PausedWork] || !seen[ChangesNotFixed] {
			t.Errorf("%s: %+v, want one item for new work and one for #7", paused, got)
		}
	}
}

// Two or more held behind one holder make one item; one alone, a different
// holder, or no holder stay as they were.
func TestApprovedBehindOneHolderGroup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: now, PRs: []PR{
		heldPR(11, "#5797", 60*time.Minute, now),
		heldPR(12, "#5797", 85*time.Minute, now),
		heldPR(13, "#5797", 40*time.Minute, now),
		heldPR(14, "#6000", 50*time.Minute, now),
		{Number: 15, MergeAllowed: true, AllowedSince: now.Add(-70 * time.Minute), HeadPushed: now.Add(-2 * time.Hour),
			HoldWhy: "Main moved.", HoldFix: "Update it.", HoldSince: now.Add(-70 * time.Minute)},
	}}
	got := approvedItems(Find(f))
	if len(got) != 3 {
		t.Fatalf("items %+v, want the group, #14 and #15", got)
	}
	var g Item
	for _, it := range got {
		if len(it.Refs) > 0 {
			g = it
		}
	}
	if g.Ref != "PR #12" || strings.Join(g.Refs, ",") != "PR #12,PR #11,PR #13" || !g.Since.Equal(now.Add(-85*time.Minute)) {
		t.Fatalf("group %+v", g)
	}
	if want := "3 approved pull requests wait behind #5797 (oldest 1 h 25 min)."; g.Why != want {
		t.Fatalf("why %q, want %q", g.Why, want)
	}
	if g.Fix != "Merge #5797 first." {
		t.Fatalf("fix %q", g.Fix)
	}
	for _, it := range got {
		if len(it.Refs) == 0 && it.Ref != "PR #14" && it.Ref != "PR #15" {
			t.Fatalf("unexpected item %+v", it)
		}
	}
	// Order follows the oldest member: #12's group (85 min) comes first.
	if got[0].Ref != "PR #12" {
		t.Fatalf("order %+v", got)
	}
}

// One held behind a holder is the same item as before.
func TestApprovedBehindOneAloneUnchanged(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	with, without := heldPR(11, "#5797", time.Hour, now), heldPR(11, "#5797", time.Hour, now)
	without.HeldBehind = ""
	a := approvedItems(Find(Facts{Now: now, PRs: []PR{with}}))
	b := approvedItems(Find(Facts{Now: now, PRs: []PR{without}}))
	if len(a) != 1 || len(b) != 1 || a[0].Why != b[0].Why || a[0].Ref != b[0].Ref || len(a[0].Refs) != 0 {
		t.Fatalf("with %+v, without %+v", a, b)
	}
}
