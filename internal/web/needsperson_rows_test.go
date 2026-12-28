package web

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

func wordCount(s string) int { return len(strings.Fields(s)) }

// needRowsFixture is a viewer who may do everything, with one of each kind
// of Needs-you item, every one with text that mustn't show outside Details:
// a file path, a glob and an agent login.
func needRowsFixture() map[string]liveData {
	const secret = "internal/secret/path.go"
	now := time.Now()
	base := func() liveData {
		return liveData{Repo: "acme/app", CanAllow: true, CanHandOut: true, Seen: seenView{Repo: "acme/app", Admin: true}}
	}
	item := func(kind, ref, why, fix string) stuckLine {
		return stuckLine{Item: stuck.Item{Kind: kind, Ref: ref, Since: now, Why: why, Fix: fix}, URL: "https://github.com/acme/app/pull/7"}
	}
	f := map[string]liveData{}
	with := func(name string, edit func(*liveData)) {
		d := base()
		edit(&d)
		f[name] = d
	}
	with("unread", func(d *liveData) { d.PullsUnread = true })
	with("agent", func(d *liveData) {
		d.Seen.Waiting = []seenAgent{{Agent: agents.Agent{Name: "builder-x", Login: "octo-login", FirstSeen: now}, Line: "builder-x (first seen now, login octo-login)", Waiting: true}}
	})
	with("agents more", func(d *liveData) { d.Seen.WaitingMore = 4 })
	for _, kind := range []string{stuck.ReviewWaiting, stuck.ChangesNotFixed, stuck.FailingNotFixed, stuck.MergeConflict, stuck.NoAgent, stuck.CIStopped, stuck.NeedsAnswer} {
		with("stuck "+kind, func(d *liveData) {
			d.Stuck = []stuckLine{item(kind, "PR #7", "Why: "+secret+" and octo-login.", "Fix it: "+secret+".")}
		})
	}
	for _, kind := range []string{stuck.AbandonedDraft, stuck.ChangesNotFixed, stuck.ChecksMissing} {
		with("start a builder "+kind, func(d *liveData) {
			d.CanStartBuilder = true
			d.Stuck = []stuckLine{item(kind, "PR #7", "Why: "+secret+" and octo-login.", "Fix it: "+secret+".")}
		})
	}
	with("stuck ci not started", func(d *liveData) {
		d.Stuck = []stuckLine{item(stuck.CINotStarted, "main", "CI never starts on "+secret+".", "Fix CI.")}
	})
	with("stuck question settled", func(d *liveData) {
		l := item(stuck.QuestionSettled, "#9", "Answered by octo-login.", "Remove the label.")
		l.RemoveLabel = "needs-answer"
		d.Stuck = []stuckLine{l}
	})
	with("stuck copy", func(d *liveData) {
		l := item(stuck.FlakyTest, "TestRace", "TestRace failed in "+secret+".", "Copy this task.")
		l.Copy = "Fix TestRace."
		l.URL = ""
		d.Stuck = []stuckLine{l}
	})
	with("stuck no link", func(d *liveData) {
		d.Stuck = []stuckLine{item(stuck.NoMerges, "acme/app", "Nothing merged.", "Look at the rules.")}
	})
	with("stuck no reviewer", func(d *liveData) {
		l := item(stuck.StartBlocked, "acme/app", "2 pull requests wait for a review (oldest 2 h, PR #13): no connection here starts reviewers.", stuck.NoReviewerFix)
		l.Refs, l.URL = []string{"PR #13", "PR #12"}, ""
		d.Stuck = []stuckLine{l}
	})
	with("stuck set aside", func(d *liveData) {
		d.Stuck = []stuckLine{{Item: stuck.Item{Kind: stuck.Held, Since: now, Why: "#40 had 3 review rounds"}, URL: "https://github.com/acme/app/issues/40", SetAside: "#40", Rounds: 3}}
	})
	with("stuck given back", func(d *liveData) {
		d.Stuck = []stuckLine{{Item: stuck.Item{Kind: stuck.Held, Since: now}, URL: "https://github.com/acme/app/issues/55", SetAside: "#55", GivenBack: true, Title: "Flaky test", Reason: "Builders gave it back.", Todo: []string{"It passes in " + secret}}}
	})
	pull := overviewPull{Number: 7, Title: "Change rules", Link: "https://github.com/acme/app/pull/7", People: 2, Needs: "needs 2 people", Facts: "Files: " + secret + " by octo-login.", Opener: "octo-login"}
	with("pull allow", func(d *liveData) { p := pull; p.AllowTask = "#54"; d.Over.ForYou = []overviewPull{p} })
	with("pull no task", func(d *liveData) { p := pull; p.NoTask = true; d.Over.ForYou = []overviewPull{p} })
	with("pull short", func(d *liveData) { p := pull; p.Short, p.Can = true, 1; d.Over.ForYou = []overviewPull{p} })
	with("pull people", func(d *liveData) { d.Over.ForYou = []overviewPull{pull} })
	with("held", func(d *liveData) {
		d.Held = []heldRow{{Ref: "#50", Title: "CI tweak", Link: "https://github.com/acme/app/issues/50", Why: "It reaches " + secret}, {Ref: "#52", Title: "Odd paths", Link: "https://github.com/acme/app/issues/52", Why: "Odd.", Fix: true}}
	})
	with("turn on", func(d *liveData) { d.TurnOn = &turnOnNeed{Mode: settings.ModeFull} })
	with("turn on writer", func(d *liveData) { d.TurnOn = &turnOnNeed{} })
	with("runs as", func(d *liveData) {
		d.RunsAs = &runsAsNeed{Text: "reviewer now runs as octo-login.", Action: "/r/acme/app/today/runs-as-seen"}
	})
	with("api limit", func(d *liveData) {
		d.APILimit = &apiLimitNeed{Text: "GitHub calls: 4,000 of 5,000 used.", Href: "/r/acme/app/report?open=rp5#github-calls"}
	})
	with("test files", func(d *liveData) { d.TestFiles = &testFilesNeed{Patterns: []string{"**/*.spec.js"}, Admin: true} })
	with("test files reader", func(d *liveData) { d.TestFiles = &testFilesNeed{Patterns: []string{"**/*.spec.js"}} })
	with("waive", func(d *liveData) {
		d.Waive = []waiveRow{{PR: 812, Link: "https://github.com/acme/app/pull/812", Head: "abc1234def", Short: "abc1234", Principle: "repo:p2", Title: "Tests with code", Text: "Tests with code failed 3 times on #812."}}
	})
	with("proposal", func(d *liveData) {
		d.Proposals = &proposalsNeed{Admin: true, HandOut: true, Rows: []proposalRow{{ID: 3, Title: "Tighter prompt", What: "Changes " + secret, Why: "octo-login saw it", Text: "text", Looser: true}}}
	})
	with("proposal split", func(d *liveData) {
		d.Proposals = &proposalsNeed{Admin: true, HandOut: true, Rows: []proposalRow{{ID: 4, Split: &splitRow{Task: "#50", TaskURL: "https://github.com/acme/app/issues/50", Rounds: 3, PR: 40, Titles: []string{"One", "Two"}}}}}
	})
	with("proposal reader", func(d *liveData) {
		d.Proposals = &proposalsNeed{Rows: []proposalRow{{ID: 3, Title: "Tighter prompt", What: "Changes it."}}}
	})
	with("reached", func(d *liveData) {
		d.Reached = []reachedRow{{Text: "The day's budget is full for octo-login.", Link: "/r/acme/app/agents"}}
	})
	with("repo ask", func(d *liveData) {
		d.RepoAsk = &repoAskNeed{Rows: []reachedRow{{Text: "Which license?", Link: "/settings?repo=acme/app&open=setup"}}, Action: "/r/acme/app/setup/files", Form: `<form id="repo-ask" method="post" action="/r/acme/app/setup/files"></form>`}
	})
	with("setup need", func(d *liveData) {
		d.Over.SetupNeed = &setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/settings?repo=acme/app&open=setup#setup-tests"}
	})
	with("setup", func(d *liveData) { d.SetupTodo = 2 })
	triage := func(can bool) *triageNeed {
		return &triageNeed{Web: "https://github.com", More: 3, CanLabel: can, CanDismiss: can, Note: map[bool]string{false: triageNeedsWrite}[can],
			Notes: []store.TriageNote{{Repo: "acme/app", Issue: 12, Kind: "bug", Summary: "Crash for octo-login.", Files: []string{secret}}}}
	}
	with("triage", func(d *liveData) { d.Triage = triage(true) })
	with("triage reader", func(d *liveData) { d.Triage = triage(false) })
	return f
}

// Every Needs-you item is one row: a title, one line of twelve words or
// fewer, a pill and one button that does the fix; no file path, glob or
// login outside the folded Details (#5580).
func TestNeedRowsOneButtonEach(t *testing.T) {
	t.Parallel()
	for name, d := range needRowsFixture() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := d.NeedRows()
			if len(rows) == 0 {
				t.Fatal("no row")
			}
			for _, r := range rows {
				if r.Title == "" || r.Pill == nil || r.Action == nil {
					t.Errorf("row %q has no title, pill or button: %+v", r.Title, r)
				}
				// The number a line starts with is no word of its sentence.
				if line := string(r.LineHTML); wordCount(regexp.MustCompile(`^#\d+ · `).ReplaceAllString(r.Line, ""))+wordCount(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(line, "")) > 12 {
					t.Errorf("row %q: line %q%q is over 12 words", r.Title, r.Line, line)
				}
			}
			if n := strings.Count(renderPart(t, "rows", rows), `<details class="working-details">`); n > len(rows) {
				t.Errorf("%d folded Details for %d rows", n, len(rows))
			}
			out := renderPart(t, "rows", rows)
			outside := regexp.MustCompile(`(?s)<details.*?</details>`).ReplaceAllString(out, "")
			outside = regexp.MustCompile(`(?s)<textarea.*?</textarea>`).ReplaceAllString(outside, "")
			outside = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(outside, " ") // what a person reads, not the fields a button posts
			for _, bad := range []string{"internal/secret/path.go", "**/*.spec.js", "octo-login"} {
				if strings.Contains(outside, bad) {
					t.Errorf("%q shows outside Details:\n%s", bad, outside)
				}
			}
		})
	}
}

// Pull requests that wait for a reviewer nothing starts are one row, whose
// buttons do something about it: add an agent, or ask for fewer reviews.
func TestNeedRowNoReviewer(t *testing.T) {
	t.Parallel()
	rows := needRowsFixture()["stuck no reviewer"].NeedRows()
	if len(rows) != 1 || rows[0].Title != "Let a reviewer start" || rows[0].Action.Label != "Add an agent" || rows[0].Action.Href != "/r/acme/app/agents?open=addagent" ||
		len(rows[0].Also) != 1 || rows[0].Also[0].Label != "Open Merging" || rows[0].Also[0].Href != "/r/acme/app/merging" {
		t.Fatalf("rows %+v", rows)
	}
	if f := rows[0].Fold; f == nil || f.Summary != "2 pull requests waiting" || !strings.Contains(string(f.Extra), "PR #13") || !strings.Contains(string(f.Extra), "PR #12") {
		t.Errorf("the pull requests aren't listed: %+v", f)
	}
	// One held back by a launcher that is broken or paused is fixed on Agents.
	d := needRowsFixture()["stuck no reviewer"]
	d.Stuck[0].Fix = "Fix or add a connection for reviewers on the Agents page."
	if r := d.NeedRows()[0]; r.Title != "Let a reviewer start" || r.Action.Label != "Open Agents" {
		t.Fatalf("a broken connection: %+v", r)
	}
}

// Turn on asks on the page it is on; who isn't an admin is told who can.
func TestNeedRowsTurnOn(t *testing.T) {
	t.Parallel()
	admin := needRowsFixture()["turn on"].NeedRows()
	inOrder(t, renderPart(t, "rows", admin), "Turn Mergepace on", "Agents get no tasks until you turn it on.",
		`hx-post="/r/acme/app/mode" hx-target="#live" hx-swap="innerHTML"`, `<input type="hidden" name="mode" value="full">`, ">Turn on</button>")
	writer := renderPart(t, "rows", needRowsFixture()["turn on writer"].NeedRows())
	inOrder(t, writer, "Agents get no tasks until an admin turns it on.", `href="/r/acme/app/merging?open=who">Open Merging</a>`)
	if strings.Contains(writer, "<form") {
		t.Errorf("a button for someone who may not press it:\n%s", writer)
	}
}

// The first button of the list is the filled one; no other is. The
// split that goes ahead by itself stays outlined.
func TestNeedRowsOneFilledButton(t *testing.T) {
	t.Parallel()
	d := needRowsFixture()["pull allow"]
	d.Held = []heldRow{{Ref: "#50", Title: "CI tweak", Link: "https://github.com/acme/app/issues/50", Why: "Why."}}
	d.TurnOn = &turnOnNeed{Mode: settings.ModeHandOut}
	out := renderPart(t, "rows", d.NeedRows())
	if n := strings.Count(out, "primary"); n != 1 || !strings.Contains(out, `class="primary">Allow</button>`) {
		t.Errorf("%d filled buttons, want only the first (Allow):\n%s", n, out)
	}
	s := needRowsFixture()["proposal split"]
	s.Proposals.Rows[0].Split.Agreed = true
	if out := renderPart(t, "rows", s.NeedRows()); strings.Contains(out, "primary") {
		t.Errorf("a split that goes ahead by itself has a filled button:\n%s", out)
	}
}

// Every post of a Needs-you row answers in the live part and carries the
// Agents-seen card's open mark, from the row's one Include.
func TestNeedRowsPostsAnswerInLivePart(t *testing.T) {
	t.Parallel()
	d := needRowsFixture()["held"]
	out := renderPart(t, "rows", d.NeedRows())
	wantAll(t, out, `hx-target="#live" hx-swap="innerHTML" hx-sync="this:drop" hx-include="`+seenInclude+`"`)
}

// memHidden is a NeedsHiddenStore in memory; fail makes every call fail.

// A pull request held because its task's planner record can't be read says
// so and what Allow does; one that changes agent rules or CI keeps the usual
// words.
func TestNeedsPersonRowPlannerUnread(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", CanAllow: true}
	p := overviewPull{Number: 7, Title: "Fix", Link: "https://example.test/7", AllowTask: "#54", Facts: "f"}
	usual := d.pullRow(p)
	if usual.Line != "It changes agent rules or CI: allow it or close it." {
		t.Fatalf("usual line %q", usual.Line)
	}
	p.PlannerUnread = true
	r := d.pullRow(p)
	if !strings.Contains(r.Line, "planner record couldn't be read") || strings.Contains(r.Line, "agent rules or CI") {
		t.Fatalf("line %q", r.Line)
	}
	if r.Action == nil || r.Action.Label != "Allow" || len(r.Details) < 2 || !strings.Contains(r.Details[len(r.Details)-1], "Allow #54") {
		t.Fatalf("row %+v", r)
	}
}
