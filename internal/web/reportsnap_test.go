package web

import (
	"context"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
)

// reportSnapSite is acme/app's Report over 7 days with usage rows, a saved
// store and a read of the git-host facts that waits for release.
func reportSnapSite(t *testing.T, st PageSnapStore, read func(ctx context.Context, repo string) (reportFacts, bool)) (string, *Server) {
	t.Helper()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	app.Now = func() time.Time { return statsNow }
	app.Usage = usageRows()
	app.KeepPageSnaps(st)
	app.readReportFactsFn = read
	return base, app
}

// With saved facts and a git host that doesn't answer, the Report answers
// at once with the saved numbers and their age.
func TestReportShowsSavedFactsWhileTheGitHostIsSlow(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	data, err := encodeReportFacts(reportFacts{Roots: map[string]route.BlockerRoot{}, MergeLimit: 2, MergeCI: 12})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "report", data, statsNow.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	base, app := reportSnapSite(t, st, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "are from 15 minutes ago · updating.") {
		t.Errorf("the Report doesn't say how old the saved facts are:\n%s", body)
	}
	if !strings.Contains(body, `id="numbers"`) {
		t.Errorf("the Report has no numbers while the git host is slow")
	}
	close(release)
	app.WaitReportReads()
}

// A copy with nothing saved doesn't wait for the git host either: the facts
// are empty until the read behind the visit ends.
func TestReportFirstVisitDoesNotWaitForTheGitHost(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	base, app := reportSnapSite(t, &MemoryPageSnaps{}, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	if !strings.Contains(body, `id="numbers"`) {
		t.Errorf("the first visit has no numbers:\n%s", body)
	}
	close(release)
	app.WaitReportReads()
}

// A read that went through is saved for the next copy; one the router
// couldn't answer is not, so it never replaces good facts.
func TestReportFactsSavedOnlyWhenRead(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	_, app := reportSnapSite(t, st, func(context.Context, string) (reportFacts, bool) {
		return reportFacts{Roots: map[string]route.BlockerRoot{"#9": {Ref: "#10"}}, MergeLimit: 3}, false
	})
	app.reportFactsFor(nil, "acme/app")
	app.WaitReportReads()
	data, _, found, _ := st.PageSnap(context.Background(), "acme/app", "report")
	if !found {
		t.Fatal("a read that went through wasn't saved")
	}
	d, err := decodeReportFacts(data)
	if err != nil || d.Roots["#9"].Ref != "#10" || d.MergeLimit != 3 {
		t.Errorf("saved %+v, %v", d, err)
	}

	st2 := &MemoryPageSnaps{}
	_, app2 := reportSnapSite(t, st2, func(context.Context, string) (reportFacts, bool) { return reportFacts{}, false })
	app2.reportFactsFor(nil, "acme/app")
	app2.WaitReportReads()
	if _, _, found, _ := st2.PageSnap(context.Background(), "acme/app", "report"); found {
		t.Error("a read the router couldn't answer was saved")
	}
}

// Saved roots answer only the blockers asked for, and none the read didn't
// know (those stay as they are).
func TestReportFactsRootsFor(t *testing.T) {
	t.Parallel()

	f := &reportFacts{Roots: map[string]route.BlockerRoot{"#1": {Ref: "#2"}, "#3": {Gone: true}}}
	got := f.rootsFor(map[string][]string{"#1": nil, "#9": nil})
	if len(got) != 1 || got["#1"].Ref != "#2" {
		t.Errorf("roots %+v", got)
	}
	if got := (&reportFacts{}).rootsFor(map[string][]string{"#1": nil}); len(got) != 0 {
		t.Errorf("empty facts answered %+v", got)
	}
}

// Actions decide from fresh data: the stats the API and the suggestions'
// Apply read still ask the router (statsFacts with no saved facts).
func TestStatsFactsLiveWithoutSavedFacts(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	live := app.statsFacts(context.Background(), []string{"acme/app"})
	if live.BlockerRoots == nil {
		t.Error("statsFacts no longer reads the blocker roots from the router")
	}
	saved := app.statsFactsOf(context.Background(), []string{"acme/app"}, &reportFacts{MergeLimit: 4, MergeCI: 9})
	if saved.MergeLimit != 4 || saved.MergeCIMinutes != 9 {
		t.Errorf("saved facts not used: %+v", saved)
	}
}

// The Report's open-tasks and empty-starts advice comes from saved data: the
// saved facts (open tasks) and the saved events (starts that found no task).
// The git host never answers here, and the Report still shows both as text,
// with no button.
func TestReportShowsOpenTasksAndEmptyStartsAdviceFromSavedData(t *testing.T) {
	t.Parallel()

	var tasks []stats.FlowTask
	for _, n := range []string{"#1", "#2", "#3", "#4", "#5"} {
		tasks = append(tasks, stats.FlowTask{Ref: n, Title: "Split file " + n, Paths: []string{"internal/web/f" + n[1:] + ".go"}, AgentRuns: 1})
	}
	st := &MemoryPageSnaps{}
	data, err := encodeReportFacts(reportFacts{Roots: map[string]route.BlockerRoot{}, OpenTasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "report", data, statsNow.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	base, app := reportSnapSite(t, st, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	prevented := &fakePrevented{fakeReportUsage: usageRows()}
	for range 25 {
		prevented.evs = append(prevented.evs, preventedEvent(time.Hour, events.StartEmpty, "", "rule=merge why=no_free_task"))
	}
	app.Usage = prevented

	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	for _, want := range []string{
		"5 tasks are file splits in internal/web",
		"25 starts to merge a ready pull request found nothing to do",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the Report lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Make one task") {
		t.Errorf("the Report offers a button for the new task:\n%s", body)
	}
	close(release)
	app.WaitReportReads()
}

// Rule 26's advice is plain text, not "not available": nothing is missing.
func TestOpenTasksAdviceIsTextOnly(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	o := app.orgSuggestionOf("acme/app", statsAnswer{}, statsAdvice{ID: stats.SuggestOneFileTasks, Sentence: "5 tasks.", Action: string(stats.ActionMakeTask)})
	if o.Unavailable || o.Href != "" || o.Link != "" || o.Label != "Tasks" {
		t.Errorf("suggestion %+v", o)
	}
}

// statsFacts says the check is required only from saved answers, for one
// repository or several, and never asks the git host.
func TestStatsFactsRequiredFromSavedAnswers(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	ctx := context.Background()
	now := time.Now()
	app.keepRequire("acme/app", requireEntry{state: "yes", at: now, until: now.Add(time.Hour)})
	app.keepRequire("acme/two", requireEntry{state: "yes", at: now, until: now.Add(time.Hour)})
	app.keepRequire("acme/off", requireEntry{state: "no", at: now, until: now.Add(time.Hour)})
	for name, c := range map[string]struct {
		repos          []string
		saved          *reportFacts
		required, unkn bool
	}{
		"required":               {[]string{"acme/app"}, nil, true, false},
		"not required":           {[]string{"acme/off"}, nil, false, false},
		"unknown":                {[]string{"acme/none"}, nil, false, true},
		"all required":           {[]string{"acme/app", "acme/two"}, nil, true, false},
		"one not required":       {[]string{"acme/app", "acme/off"}, nil, false, false},
		"one unknown":            {[]string{"acme/app", "acme/none"}, nil, false, true},
		"unknown but one is off": {[]string{"acme/none", "acme/off"}, nil, false, false},
		"saved facts stand in":   {[]string{"acme/none"}, &reportFacts{Require: "yes"}, true, false},
	} {
		f := app.statsFactsOf(ctx, c.repos, c.saved)
		if f.Required != c.required || f.RequireUnknown != c.unkn {
			t.Errorf("%s: required=%v unknown=%v, want %v %v", name, f.Required, f.RequireUnknown, c.required, c.unkn)
		}
	}
}
