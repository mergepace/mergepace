package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// undoAgentMergeSite is undoMergeSite with pull request 7 merged as the
// audit entry merge says, and before it the can_merge answers given (each
// "yes" or "not_yet" from octo/builder-1, a minute apart, the last one a
// minute before the merge).
func undoAgentMergeSite(t *testing.T, perm string, merge events.Merge, mergedBy string, answers ...string) (string, *Server, *undoGitHub, *http.Client) {
	t.Helper()
	srv, app, g, c := undoMergeSite(t, perm, "")
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	for i, a := range answers {
		app.Events.Add(events.Event{At: at.Add(time.Duration(i-len(answers)) * time.Minute), Repo: "acme/app", Kind: events.CanMerge, PR: 7, Agent: "octo/builder-1", Detail: a})
	}
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.MergeRecorded, PR: 7, Agent: mergedBy, Detail: events.MergeDetail(merge)})
	return srv.URL, app, g, c
}

func agentMergeAudit(rule string) events.Merge {
	return events.Merge{Head: "abc1234", By: events.MergedByAgent(), ApprovalsKnown: true, Rule: rule}
}

// A merge an agent made with Mergepace's yes is undone like one Mergepace
// made: the same question, access and steps, and the page and the revert
// name the agent.
func TestUndoAgentMergeWithYes(t *testing.T) {
	t.Parallel()
	site, app, g, c := undoAgentMergeSite(t, "write", agentMergeAudit("Docs"), "", "not_yet", "yes")
	page := getUndoMerge(t, c, site)
	for _, want := range []string{"#7</a>? Mergepace asks GitHub to open a pull request that reverts it.", `class="danger">Undo this merge</button>`, "Merged by the agent octo/builder-1", "with Mergepace's yes under rule Docs."} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page doesn't say %q:\n%s", want, page)
		}
	}
	code, loc, body := pressUndo(t, c, site, site)
	if code != http.StatusSeeOther || loc != "/r/acme/app/undo/7" {
		t.Fatalf("press: %d %q\n%s", code, loc, body)
	}
	_, reverts := g.snapshot()
	if len(reverts) != 1 {
		t.Fatalf("reverts %v", reverts)
	}
	text, _ := reverts[0]["body"].(string)
	if !strings.Contains(text, "Undoes #7, merged by the agent octo/builder-1. octo asked for it") || !strings.Contains(text, "Merged by the agent octo/builder-1 on Thu 26 Nov, 10:00 UTC under \"Docs\".") {
		t.Fatalf("revert body %q", text)
	}
	if got := undoneEvents(app); len(got) != 1 || got[0].Detail != "51" {
		t.Fatalf("merge_undone events %+v", got)
	}
	if page = getUndoMerge(t, c, site); !strings.Contains(page, "#51</a> reverts it") || !strings.Contains(page, "Merged by the agent octo/builder-1.") {
		t.Fatalf("after the press the page doesn't name the revert and who merged:\n%s", page)
	}
}

// An agent's merge without a yes Mergepace still keeps, or without Mergepace's
// yes at all, is refused with nothing written; a person's merge says in one
// sentence to undo it on the code host, with a link there.
func TestUndoAgentMergeRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		merge    events.Merge
		mergedBy string
		answers  []string
		says     string
	}{
		{name: "yes not kept", merge: agentMergeAudit("Docs"), says: "An agent merged #7, and Mergepace no longer keeps the yes it gave, so it can't be undone here. To undo it, revert it on GitHub."},
		{name: "last answer not yet", merge: agentMergeAudit("Docs"), answers: []string{"yes", "not_yet"}, says: "no longer keeps the yes it gave"},
		{name: "outside the rules", merge: agentMergeAudit(outsideRulesByOther), answers: []string{"yes"}, says: "An agent merged #7 without Mergepace's yes, so it can't be undone here."},
		{name: "rule not known", merge: agentMergeAudit(""), answers: []string{"yes"}, says: "An agent merged #7 without Mergepace's yes"},
		{name: "a person", merge: events.Merge{Head: "abc1234", By: events.MergedByPerson(), Rule: outsideRulesByPerson}, mergedBy: "mona", says: "mona merged #7 on GitHub without Mergepace's yes, so undo it there: open #7 and revert it."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app, g, browser := undoAgentMergeSite(t, "admin", c.merge, c.mergedBy, c.answers...)
			page := getUndoMerge(t, browser, site)
			if !strings.Contains(page, c.says) || strings.Contains(page, `class="danger">Undo this merge</button>`) || !strings.Contains(page, "/acme/app/pull/7") {
				t.Fatalf("the page doesn't say %q with a link to #7 and no button:\n%s", c.says, page)
			}
			code, _, body := pressUndo(t, browser, site, site)
			if code != http.StatusConflict || !strings.Contains(body, c.says) {
				t.Fatalf("press: %d, want %d saying %q:\n%s", code, http.StatusConflict, c.says, body)
			}
			if writes, _ := g.snapshot(); len(writes) != 0 {
				t.Fatalf("wrote %q", writes)
			}
			if got := undoneEvents(app); len(got) != 0 {
				t.Fatalf("recorded %+v", got)
			}
		})
	}
}

// Other places that offer Undo this merge (notifications) offer it for an
// agent's merge with Mergepace's yes too, and not without it.
func TestUndoAgentMergeOfferedElsewhere(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		answers []string
		offered bool
	}{{[]string{"yes"}, true}, {nil, false}} {
		_, app, _, _ := undoAgentMergeSite(t, "admin", agentMergeAudit("Docs"), "", c.answers...)
		if v := app.undoFacts("acme/app", 7); (v.Refused == "") != c.offered {
			t.Fatalf("answers %v: offered %v, want %v (%q)", c.answers, v.Refused == "", c.offered, v.Refused)
		}
	}
}

// After an undo, the page links to the task the undone change closed, as
// its saved pr_merged event names it, and says people open it again there;
// where the event names no task, the page says nothing about one.
func TestUndoMergeLinksClosedTask(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, task string
	}{{"names a task", "#12"}, {"names none", ""}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app, _, browser := undoAgentMergeSite(t, "write", agentMergeAudit("Docs"), "", "yes")
			app.Events.Add(events.Event{At: time.Date(2026, 11, 26, 10, 0, 1, 0, time.UTC), Repo: "acme/app", Kind: events.PRMerged, PR: 7, Task: c.task, Detail: "agent octo/builder-1"})
			before := getUndoMerge(t, browser, site)
			if strings.Contains(before, "open it again there") {
				t.Fatalf("before the undo the page talks of the task:\n%s", before)
			}
			if code, _, body := pressUndo(t, browser, site, site); code != http.StatusSeeOther {
				t.Fatalf("press: %d\n%s", code, body)
			}
			page := getUndoMerge(t, browser, site)
			link := `/acme/app/issues/12" rel="noopener noreferrer">#12</a>: if the work still needs doing, open it again there.`
			if c.task == "" {
				if strings.Contains(page, "open it again there") || strings.Contains(page, "closed <a") {
					t.Fatalf("with no task named the page talks of one:\n%s", page)
				}
				return
			}
			if !strings.Contains(page, "#7 closed <a href=") || !strings.Contains(page, link) {
				t.Fatalf("the page doesn't say %q:\n%s", link, page)
			}
		})
	}
}
