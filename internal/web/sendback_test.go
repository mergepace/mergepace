package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Send back (#3471): the merge check keeps what fails with Send back on
// each head, the dispatcher reads it into its facts with the round cap and
// the earlier rounds, and the round cap's hold shows in Needs you.

// sendBackBlocks is principleBlocks with its Block-merge principle set to
// Send back.
func sendBackBlocks(when string) []agentrules.Block {
	blocks := principleBlocks()
	blocks[2].WhenFails = when
	return blocks
}

// The check notes the failing Send-back principle for its head, with the
// file and line and never the matched text; Block merge and Warn aren't
// sent back, and a head that passes forgets it.
func TestCheckNotesSendBack(t *testing.T) {
	t.Parallel()
	app, _, _, _, _ := principleSite(t, sendBackBlocks(agentrules.SendBack))
	run42(t, app)
	got := app.sendBackOn(context.Background(), "acme/app", 42, "abc123")
	if len(got) != 1 {
		t.Fatalf("send back %+v, want the one Send-back principle", got)
	}
	p := got[0]
	if p.ID != "repo:p3" || p.Title != "Outside calls through internal/integration" || !strings.Contains(p.Why, "web/app.go") || strings.Contains(p.Why, principleSecret) {
		t.Fatalf("send back %+v, want its id, title and where it failed, without the matched text", p)
	}
	if other := app.sendBackOn(context.Background(), "acme/app", 42, "def456"); len(other) != 0 {
		t.Fatalf("another head: %+v, want none", other)
	}
	// Block merge only: nothing is sent back, and what was kept is gone.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = sendBackBlocks(agentrules.BlockMerge) }); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	run42(t, app)
	if got := app.sendBackOn(context.Background(), "acme/app", 42, "abc123"); len(got) != 0 {
		t.Fatalf("send back %+v under Block merge, want none", got)
	}
}

func sendBackLine(rule agentrules.Rule, outcome principles.Outcome, reviewer bool) principleResult {
	return principleResult{Rule: rule, Reviewer: reviewer,
		Result: principles.Result{Outcome: outcome, Reason: "Code changed without tests", File: "internal/web/foo.go", Line: 12}}
}

func sendBackRule(id, title, when string, from agentrules.From) agentrules.Rule {
	return agentrules.Rule{Title: title, Principle: agentrules.Principle{ID: id, CheckedBy: agentrules.ByRule, WhenFails: when}, From: from}
}

func TestSendBackFails(t *testing.T) {
	t.Parallel()
	repo := agentrules.From{Level: agentrules.LevelRepository, Label: "repository"}
	org := agentrules.From{Level: agentrules.LevelOrganization, Name: "fabrikam", Label: "organization fabrikam"}
	rep := principleReport{Public: true, Lines: []principleResult{
		sendBackLine(sendBackRule("repo:p1", "Tests with code", agentrules.SendBack, repo), principles.Fail, false),
		sendBackLine(sendBackRule("repo:p2", "Blocks only", agentrules.BlockMerge, repo), principles.Fail, false),
		sendBackLine(sendBackRule("repo:p3", "Passes", agentrules.SendBack, repo), principles.Pass, false),
		sendBackLine(sendBackRule("repo:p4", "Waits", agentrules.SendBack, repo), waitingForReview, false),
		sendBackLine(sendBackRule("repo:p5", "Clean code", agentrules.SendBack, repo), principles.Fail, true),
		sendBackLine(sendBackRule("org:p1", "Org secret title", agentrules.SendBack, org), principles.Fail, false),
		// A value that can't be read counts as Send back (fail closed).
		sendBackLine(sendBackRule("repo:p6", "Unknown", "sometimes", repo), principles.Fail, false),
	}}
	got := sendBackFails(rep)
	want := []dispatch.FailedPrinciple{
		{ID: "repo:p1", Title: "Tests with code", Why: "Code changed without tests (internal/web/foo.go:12)"},
		{ID: "repo:p5", Title: "Clean code", Why: "a review fails it"},
		{ID: "org:p1", Level: "organization fabrikam"},
		{ID: "repo:p6", Title: "Unknown", Why: "Code changed without tests (internal/web/foo.go:12)"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
	// A private repository names the organization's principle.
	rep.Public = false
	if got := sendBackFails(rep); got[2].Title != "Org secret title" || got[2].Level != "" {
		t.Errorf("private: %+v, want its title", got[2])
	}
}

// The dispatcher's facts carry each agent pull request's kept send back
// for its current head, with its task, tier and the round cap.
func TestRepoFactsSendBack(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.bodies[1] = "Closes #11"
		h.bodies[2] = "Closes #12"
	})
	rep := principleReport{Lines: []principleResult{sendBackLine(sendBackRule("repo:p1", "Tests with code", agentrules.SendBack, agentrules.From{Level: agentrules.LevelRepository}), principles.Fail, false)}}
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.noteSendBack("acme/app", 1, "h1", rep)
	h.app.noteSendBack("acme/app", 2, "old", rep) // an earlier head of #2
	f := h.facts(t)
	if len(f.SendBack) != 1 {
		t.Fatalf("send back %+v, want #1 only", f.SendBack)
	}
	b := f.SendBack[0]
	if b.PR != 1 || b.Head != "h1" || b.Task != "#11" || b.TaskHeld || b.MaxRounds != settings.DefaultReviewRounds || len(b.Failing) != 1 || b.Failing[0].ID != "repo:p1" {
		t.Fatalf("send back %+v", b)
	}
	// It passes on its head now: nothing to send back.
	h.app.noteSendBack("acme/app", 1, "h1", principleReport{})
	if f := h.facts(t); len(f.SendBack) != 0 {
		t.Fatalf("send back %+v after a pass", f.SendBack)
	}
}

// sendBackStarts serves RecentStarts only.
type sendBackStarts struct {
	LauncherStore
	starts []launcher.Start
	err    error
	since  []time.Time
}

func (s *sendBackStarts) RecentStarts(_ context.Context, _ string, since time.Time) ([]launcher.Start, error) {
	s.since = append(s.since, since)
	return s.starts, s.err
}

// Rounds before the dispatcher's own window are read once, from when the
// oldest pull request was opened; only send-back builders that weren't
// refused their claim count. A read that fails starts nothing.
func TestSendBackRoundsReadEarlier(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	now := h.app.Now()
	db := &sendBackStarts{starts: []launcher.Start{
		{PR: 1, Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges), ReviewID: "principles:a:repo:p1"},
		{PR: 1, Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges), ReviewID: "r1"},                                    // a review's
		{PR: 1, Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges), ReviewID: "principles:b:repo:p1", HeldBy: 7},       // refused
		{PR: 1, Role: launcher.RoleReviewer, Rule: string(dispatch.RuleReview), ReviewID: "principles:c:repo:p1"},                  // not a builder
		{PR: 2, Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges), ReviewID: "principles:d:repo:p1", HeldMain: false}, // another
	}}
	h.app.Launch.Store = db
	list := []dispatch.SendBack{{PR: 1}, {PR: 3}}
	opened := []time.Time{now.Add(-72 * time.Hour), now.Add(-time.Hour)}
	h.app.sendBackRounds(context.Background(), "acme/app", list, opened)
	if len(db.since) != 1 || !db.since[0].Equal(opened[0]) {
		t.Fatalf("read since %v, want once since the oldest opened", db.since)
	}
	if len(list[0].Earlier) != 1 || list[0].Earlier[0] != "principles:a:repo:p1" || list[0].EarlierUnread || list[0].MaxRounds != settings.DefaultReviewRounds {
		t.Fatalf("#1: %+v", list[0])
	}
	if len(list[1].Earlier) != 0 {
		t.Fatalf("#3: %+v", list[1])
	}
	// Opened inside the window: the dispatcher's own starts cover it.
	db.since = nil
	h.app.sendBackRounds(context.Background(), "acme/app", []dispatch.SendBack{{PR: 3}}, opened[1:])
	if len(db.since) != 0 {
		t.Fatalf("read %v, want none", db.since)
	}
	// A failed read: no builder is started (fail closed).
	db.err = errors.New("down")
	list = []dispatch.SendBack{{PR: 1}}
	h.app.sendBackRounds(context.Background(), "acme/app", list, opened[:1])
	if !list[0].EarlierUnread {
		t.Fatalf("#1 %+v, want its rounds unread", list[0])
	}
}

// The round cap's hold is a Needs-you line on Today: the hold's words
// linked to the pull request, then what a person does.
func TestSendBackRoundsInNeedsYou(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	why := dispatch.SendBackRoundsWhy(dispatch.FailedPrinciple{ID: "repo:p1", Title: "Tests with code"}, 3, 0, 812)
	now := time.Now()
	items := stuck.Find(stuck.Facts{Now: now, Repo: "acme/app",
		Held: []stuck.HeldReason{{Why: why, Since: now.Add(-time.Hour), Code: string(dispatch.HeldSendBackRounds), PR: "#812"}}})
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", items)}
	d.Waiting = d.stuckNeedsYou()
	if d.Waiting != 1 {
		t.Fatalf("needs you counts %d, want 1", d.Waiting)
	}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	page := rec.Body.String()
	for _, want := range []string{
		`href="https://github.com/acme/app/pull/812"`,
		"Tests with code failed 3 times on #812.",
		"Look at it: open #812 and its merge rules check",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page misses %q:\n%s", want, page)
		}
	}
}
