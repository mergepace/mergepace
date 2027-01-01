package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// A ready pull request says who merges it. Where people do (Hand out work)
// it waits for the person: it is in Needs you, and Today and Work say so.
func TestReadyPullSaysWhoMergesIt(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	s.Settings = &settings.Store{Base: s.Config}
	for mode, want := range map[string]struct {
		state, next, note, color string
		you                      int
	}{
		settings.ModeFull:    {"Ready to merge", "The agent merges it on its next run, or you can merge it on GitHub now.", "ready to merge", ui.StateNow, 0},
		settings.ModeHandOut: {"Ready for you to merge", "People merge here: merge it on GitHub.", "ready for you to merge", ui.StateStop, 1},
		settings.ModeWatch:   {"Ready to merge", "Mergepace only watches here: merge it on GitHub.", "ready to merge", ui.StateNow, 0},
	} {
		setModeForTest(t, s, overviewRepo, mode)
		seedDecision(s, 12, mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}, mergerule.Decision{Allowed: true}, nil)
		o := s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{pull(12, "c")}), false, nil)
		if len(o.Pulls) != 1 || o.Pulls[0].State != want.state || o.Pulls[0].Next != want.next || len(o.ForYou) != want.you {
			t.Errorf("%s: %+v, %d for you; want %q, %q and %d", mode, o.Pulls, len(o.ForYou), want.state, want.next, want.you)
			continue
		}
		d := liveData{Repo: overviewRepo, Over: o}
		if col, color, note := d.pullPlace(o.Pulls[0]); col != colMerging || color != want.color || note != want.note {
			t.Errorf("%s: on Work %d %s %q, want %s %q", mode, col, color, note, want.color, want.note)
		}
		if want.you == 0 {
			continue
		}
		row := d.pullNeedRow(o.ForYou[0])
		if row.Title != "Merge #12 “c”" || row.Line != "Ready to merge. People merge here." || row.Action == nil || row.Action.Label != "Merge on GitHub ↗" || row.Action.Href != o.Pulls[0].Link {
			t.Errorf("Needs you row: %+v", row)
		}
	}
}

// Red is only for what needs a person: a pull request has one state on
// Today and on Work, and it is red exactly when Needs you lists it.
func TestPullStateIsOneOnTodayAndWork(t *testing.T) {
	t.Parallel()

	d := liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{
		{Number: 1, Phase: stats.PhaseReady}, {Number: 2, Phase: stats.PhaseTests}, {Number: 3, Phase: stats.PhaseReviewAgent},
		{Number: 4, Phase: stats.PhaseTestsFailed}, {Number: 5, Phase: stats.PhaseChangesAsked}, {Number: 6, Phase: stats.PhaseHeld},
		{Number: 7, Phase: stats.PhaseDraft}, {Number: 8, Phase: stats.PhaseReviewPeople, Needs: "needs 1 person"}, {Number: 9, Phase: stats.PhaseTestsFailed}}},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: stuck.FailingNotFixed, Ref: "PR #9"}}}}
	work := map[string]string{}
	for _, c := range buildWorkBoard(workIn{d: d, now: time.Now()}).Columns {
		for _, card := range c.Cards {
			n, _, _ := strings.Cut(card.Note, " · ")
			work[n] = card.State
		}
	}
	// Tests that run move by themselves, so they are green (owner, 2026-12-24).
	want := map[string]string{"#1": ui.StateNow, "#2": ui.StateNow, "#3": ui.StateHold, "#4": ui.StateHold, "#5": ui.StateHold,
		"#6": ui.StateHold, "#7": ui.StateNext, "#8": ui.StateStop, "#9": ui.StateStop}
	for _, p := range d.Over.Pulls {
		n := "#" + strconv.Itoa(p.Number)
		_, state, words := todayline.PlaceOf(d.linePull(p), false)
		if state != want[n] || work[n] != want[n] {
			t.Errorf("%s: %s on Today, %s on Work, want %s", n, state, work[n], want[n])
		}
		if says := words == "Needs you"; says != (state == ui.StateStop) {
			t.Errorf("%s: %q says it needs you: %v, state %s", n, words, says, state)
		}
	}
}

// A paused repository has its paused card; "Nothing needs you" never stands beside
// it. What needs the person still shows.
func TestPausedIsNotAllClear(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Settings = &settings.Store{Base: app.Config}
	now := time.Now()
	clear := overviewStatus(overviewIn{Repo: "acme/app"})
	c := noFollow()
	page := func() string {
		seedLive(app, "acme/app", true, now, liveData{Repo: "acme/app", Top: &clear}, false)
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return body
	}
	has(t, page(), "Nothing needs you")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: now} }); err != nil {
		t.Fatal(err)
	}
	body := page()
	lacks(t, body, "Nothing needs you", "Nothing needs you.<")
	has(t, body, "<h1>Today</h1>")
}

// A review nobody can start doesn't promise a reviewer.
func TestReviewWithNoReviewerSaysSo(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	pass := mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}
	next := func() overviewPull {
		seedDecision(s, 13, pass, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}, nil)
		return s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{pull(13, "d")}), false, nil).Pulls[0]
	}
	if p := next(); p.Next != "Tests passed. A reviewer agent reads it next." || p.NextHref != "" {
		t.Errorf("not known yet: %q (%s)", p.Next, p.NextHref)
	}
	s.plans.Note(overviewRepo, agentplan.Make(agentplan.Facts{RulesAskReviewer: true, Waiting: []agentplan.Review{{Reviewers: 1}}}), overviewNow)
	if p := next(); p.Next != "No reviewer is connected, so nobody reviews it yet." || p.NextHref != "/r/acme/app/agents?open=addagent&role=reviewer" || p.NextLinkText != "Connect a reviewer" {
		t.Errorf("none connected: %q (%s %s)", p.Next, p.NextLinkText, p.NextHref)
	}
}

// Once setup is done, a check names itself and leads to its fix, and an
// empty task list isn't a step left.
func TestSetupNeedAfterSetupIsDone(t *testing.T) {
	t.Parallel()

	empty := requiredDone()
	empty[1] = row(setupcheck.KeyTaskLabel, setupcheck.Problem, "Give agents something to do")
	empty[1].Problem = setupcheck.ProblemNoLabelledIssues
	_, _, app := doneApp(t, "admin", empty, true, true)
	if st := app.setupStateFor(context.Background(), "acme/app"); !st.Done || st.Todo != 0 || st.Req != 0 || st.Need != nil {
		t.Errorf("an empty list: %+v, want nothing to do", st)
	}

	_, _, app = doneApp(t, "admin", requiredDone(), true, true)
	now := app.Now()
	p := agentplan.Make(agentplan.Facts{PaceTarget: 1, FreeTasks: 2})
	app.plans.Note("acme/app", p, now.Add(-agentplan.GapFor-time.Minute))
	app.plans.Note("acme/app", p, now)
	st := app.setupStateFor(context.Background(), "acme/app")
	want := setupNeed{Text: "The repository needs a builder and none is connected", Action: "Connect an agent", Href: "/r/acme/app/agents?open=addagent", Agents: true}
	if st.Req != 1 || st.Need == nil || *st.Need != want {
		t.Errorf("no builder: %+v, need %+v, want %+v", st, st.Need, want)
	}
}

// A Setup check to look at doesn't say everything stops.
func TestSetupNeedDoesNotSayAllStops(t *testing.T) {
	t.Parallel()

	d := liveData{Repo: "acme/app", Over: overview{SetupNeed: &setupNeed{Text: "GitHub can't reach Mergepace", Action: "Fix it", Href: "/r/acme/app/setup?open=setup#setup-events"}}}
	for _, r := range d.NeedRows() {
		if strings.Contains(fmt.Sprint(r.Line), "can't go on") {
			t.Errorf("%q says everything stops: %q", r.Title, r.Line)
		}
	}
}
