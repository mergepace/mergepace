package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// #3646: the route snapshot's pull requests whose task was done elsewhere
// show in stuck as task_done_elsewhere.
func TestStuckTaskDoneElsewhere(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	opened := time.Now().Add(-time.Hour)
	st := route.Status{DoneElsewhere: []route.DoneElsewhere{{PR: 2688, Issue: 155, By: 2682, Opened: opened}}}
	items := app.stuckNow(context.Background(), "acme/app", st, nil)
	if len(items) != 1 || items[0].Kind != stuck.TaskDoneElsewhere || items[0].Ref != "PR #2688" ||
		items[0].Fix != "#2688's task #155 was done by #2682. Close it, or push again if it adds something." {
		t.Fatalf("items %+v, want task_done_elsewhere for PR #2688", items)
	}
	if items := app.stuckNow(context.Background(), "acme/app", route.Status{}, nil); len(items) != 0 {
		t.Fatalf("items %+v, want none", items)
	}
}

// #4323: Stuck doesn't say a head needs a reviewer while a run of another
// launcher reviews the head a run of one launcher approved; it says so
// again once that run ended.
func TestStuckSecondLauncherReviewingHead(t *testing.T) {
	t.Parallel()

	for _, ended := range []bool{false, true} {
		h := newDispatchHost(t)
		app := h.app
		app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIPassed, PR: 1, Detail: "test", At: dispatchNow.Add(-3 * time.Hour)})
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 1, Agent: "octo/reviewer-s-000000a1", Detail: "h1", At: dispatchNow.Add(-10 * time.Minute)})
		app.Launch.Store = secondReviewerStore(1, "h1", dispatchNow.Add(-5*time.Minute), ended)
		p, ok := conflictStuck(t, app, app.Events.KeptLonger("acme/app"))
		if !ok || p.Needs != stuck.NeedsReviewer {
			t.Fatalf("ended %v: %+v (listed %v)", ended, p, ok)
		}
		if p.StartApproved != ended || !p.ReviewerOn {
			t.Errorf("ended %v: start approved %v, reviewer on %v", ended, p.StartApproved, p.ReviewerOn)
		}
		p.TestsSince = dispatchNow.Add(-3 * time.Hour) // the item waits an hour before it is listed
		items := stuck.Find(stuck.Facts{Now: dispatchNow, Repo: "acme/app", PRs: []stuck.PR{p}, MainTests: stuck.TestsPassing, Starting: true})
		said := false
		for _, it := range items {
			said = said || strings.Contains(it.Why, "another start would count as the same reviewer")
		}
		if said == !ended {
			t.Errorf("ended %v: items %+v", ended, items)
		}
	}
}

// #4492: an allowed pull request whose task waits for an answer to a
// question shows on Stuck as held for that question, whoever merges it,
// and never as one the agent or a person has to merge. When whether it
// waits can't be read, Stuck says so (fail closed), as can_merge does.
func TestStuckQuestionHold(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, _, set := askingSite(t, false)
	app.Events.Add(events.Event{At: time.Now().Add(-time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 42, Detail: "success"})
	ans, err := app.decideMerge(ctx, "acme/app", 42)
	if err != nil || !ans.Allowed {
		t.Fatalf("decision: %+v %v, want allowed", ans, err)
	}
	app.keepAnswer(ans)
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}
	item := func() stuck.Item {
		t.Helper()
		items := app.stuckNow(ctx, "acme/app", inFlight, nil)
		if len(items) != 1 || items[0].Kind != stuck.ApprovedNotMerged {
			t.Fatalf("items: %+v, want approved_not_merged", items)
		}
		return items[0]
	}
	if it := item(); strings.Contains(it.Why, "held back") {
		t.Fatalf("nothing asked: %+v, want no hold", it)
	}
	set([]string{"#7"}, nil)
	it := item()
	if !strings.Contains(it.Why, "held back") || !strings.Contains(it.Why, "Waits for the question on #7") ||
		strings.Contains(it.Why, "has to") || strings.Contains(it.Why, "could be merged") || !strings.Contains(it.Fix, "#7") {
		t.Fatalf("question: %+v", it)
	}
	app, _, set = askingSite(t, false)
	app.Events.Add(events.Event{At: time.Now().Add(-time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 42, Detail: "success"})
	ans, err = app.decideMerge(ctx, "acme/app", 42)
	if err != nil || !ans.Allowed {
		t.Fatalf("decision: %+v %v, want allowed", ans, err)
	}
	app.keepAnswer(ans)
	set(nil, errors.New("no access to issues"))
	if it := item(); !strings.Contains(it.Why, "can't read right now whether #7 waits") || strings.Contains(it.Why, "could be merged") {
		t.Fatalf("unreadable: %+v", it)
	}
}

// #4359: an open issue a merged pull request closed shows once in Needs you
// and in the stuck list as "Close #N: #M already fixed it".
func TestStuckNowIssueDoneElsewhere(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	q := route.Queue{IssuesDoneElsewhere: []route.IssueDoneElsewhere{{Issue: 4324, By: 4341, Merged: time.Now().Add(-2 * time.Hour)}}}
	items := app.stuckNow(context.Background(), "acme/app", route.Status{}, &q)
	if len(items) != 1 || items[0].Kind != stuck.IssueDoneElsewhere || items[0].Fix != "Close #4324: #4341 already fixed it." {
		t.Fatalf("stuck: %+v, want one issue_done_elsewhere", items)
	}
	if items := app.stuckNow(context.Background(), "acme/app", route.Status{}, &route.Queue{}); len(items) != 0 {
		t.Fatalf("closed or reopened: %+v, want none", items)
	}
}

// A stuck item with a task to copy (a flaky test) shows the task in a box
// with a Copy button, not inside the sentence.
func TestStuckNowCopyBox(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	task := "Flaky test: TestRace. Find why it is not reliable and fix that."
	d := liveData{Repo: "acme/app", Stuck: []stuckLine{
		{Item: stuck.Item{Kind: stuck.FlakyTest, Ref: "TestRace", Since: time.Now(), Why: "The test TestRace failed, then passed on the same commit.", Fix: `Copy this task and give it to an agent: "` + task + `"`, Copy: task}},
	}}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	page := rec.Body.String()
	for _, want := range []string{
		"Copy this task and give it to an agent:",
		`<textarea readonly rows="3" id="copy-stuck-0-` + needslist.ID("acme/app") + `" aria-label="Task to copy">` + task + `</textarea>`,
		`<button type="button" class="ui-act" data-copy="copy-stuck-0-` + needslist.ID("acme/app") + `">Copy</button>`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("no %q on the page:\n%s", want, page)
		}
	}
	if strings.Count(page, task) != 1 {
		t.Errorf("the task shows %d times, want once (in the box)", strings.Count(page, task))
	}
}

// An answered question on an issue with no task label shows the "no task
// label" wording in Stuck now, not "so it is handed out again" (#5325).
func TestStuckNowAnsweredQuestionNotTask(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	app.Router.Now = func() time.Time { return at.Add(48 * time.Hour) }
	app.Router.TaskSources = []route.TaskSource{notTaskAskedSrc{}}
	var got []stuck.Item
	for _, it := range app.stuckNow(context.Background(), "acme/app", route.Status{}, &route.Queue{}) {
		if it.Kind == stuck.QuestionSettled {
			got = append(got, it)
		}
	}
	if len(got) != 1 || got[0].Ref != "#7" || strings.Contains(got[0].Fix, "handed out") || !strings.HasPrefix(got[0].Fix, "Remove ") {
		t.Fatalf("got %+v, want one question_settled for #7 with the no-task-label wording", got)
	}
}
