package web

import (
	"context"
	"errors"
	"html"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

func TestOrgStatsStates(t *testing.T) {
	t.Parallel()

	failing := newFakeStats()
	failing.err = errors.New("not reachable")
	few := newFakeStats()
	few.pulls = mergedPulls("acme/app", 3)
	nothing := newFakeStats()
	nothing.pulls = mergedPulls("acme/app", 5)
	lost := newFakeStats()
	lost.pulls = mergedPulls("acme/app", 5)
	lost.days = []store.StatsDay{
		{Repo: "acme/app", Day: day(12), MayBeIncomplete: true, ComputedAt: statsNow.Add(-5 * time.Minute)},
		{Repo: "acme/web", Day: day(12), MayBeIncomplete: true},
	}
	for _, c := range []struct {
		name  string
		f     *fakeStats
		want  []string
		never []string
	}{
		{"no_database", nil, []string{"Wait times and suggestions need a database", "Whoever runs this server sets DATABASE_URL."},
			[]string{"What to change"}},
		{"failed", failing, []string{msgStatsFailed}, []string{"What to change"}},
		{"no_data_yet", newFakeStats(), []string{
			"Wait times start counting now. The first numbers show within 15 minutes of the first pull request from an agent, and suggestions once a repository has 5.",
			"So far the most is 0.",
		}, []string{"Wasted work"}},
		{"few_days", few, []string{
			"Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far the most is 3.",
			"No repository has 5 pull requests from agents yet (the most is 3); the numbers get more useful with more.",
			"Wasted work",
		}, nil},
		{"nothing_to_suggest", nothing, []string{"Nothing to change right now. Mergepace checks again every 15 minutes.",
			// The hint is the Report's sentence (#4935), with Undo on the repository's report (#5050).
			"Mergepace makes a suggested change by itself only when it is never looser and costs nothing, and you can undo it on that repository&#39;s report for 7 days. Each repository's report has all of its suggestions"},
			[]string{"Not enough yet", "Updated ", "Suggestions never change anything"}},
		{"events_lost", lost, []string{"Some events from Thu 12 Nov were lost; its numbers may be low for acme/app and acme/web."}, nil},
		{"normal", twoReposTwoDays(), []string{
			"<strong>Most waiting: the reviewer agent.</strong> 1 h 40 min across 2 repositories, 71% of all waiting.",
			"Waiting in all: 2 h 20 min. Agents worked 2 h on top of that (not counted as waiting).",
			"1 merge broke the tests on main; main's tests failed for 1 h after them.", "Problem", "2 of 2, problems first",
		}, []string{"Nothing to change", "Not enough yet"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app := orgStatsSite(t, c.f)
			st, _ := app.orgStatsFor(context.Background(), nil, []string{"acme/app", "acme/web"})
			o := orgData{Stats: st}
			body := renderOrg(t, app, o)
			for _, w := range c.want {
				if !strings.Contains(body, html.EscapeString(w)) && !strings.Contains(body, w) {
					t.Errorf("missing %q", w)
				}
			}
			for _, w := range c.never {
				if strings.Contains(body, w) {
					t.Errorf("shows %q", w)
				}
			}
		})
	}
}

func TestOrgStatsDetailsBehindDetailsAndNoProjectTag(t *testing.T) {
	t.Parallel()

	app := orgStatsSite(t, newFakeStats())
	sg := orgAdvice(stats.SuggestMainBreaks, 40*time.Minute, 0)
	for i := 1; i <= 15; i++ {
		sg.Numbers = append(sg.Numbers, stats.Number{Label: "Main failed after #" + strconv.Itoa(1500+i), Value: "34 min"})
	}
	o := app.orgStatsOf([]statsAnswer{{Repos: []string{"acme/api"}, State: statsReady, EndedPulls: 6, Suggestions: []statsAdvice{sg}}})
	if len(o.Top) != 1 || len(o.Top[0].Details) != 15 {
		t.Fatalf("top %+v", o.Top)
	}
	body := renderOrg(t, app, orgData{Stats: o})
	if !strings.Contains(body, "Details (15)") {
		t.Errorf("no Details (15):\n%s", body)
	}
	// Every number sits inside the details element, none inline.
	i := strings.Index(body, "<details><summary class=\"hint\">Details (15)")
	j := strings.Index(body, "</details>")
	if i < 0 || j < i || strings.Count(body[i:j], "Main failed after #") != 15 || strings.Count(body, "Main failed after #") != 15 {
		t.Errorf("numbers not all behind Details:\n%s", body)
	}
	if strings.Contains(strings.ToLower(body[:i]), "not in a project") {
		t.Errorf("project tag shown with no project:\n%s", body)
	}
}

func TestOrgStatsTopThreeProblemsFirst(t *testing.T) {
	t.Parallel()

	app := orgStatsSite(t, newFakeStats())
	answer := func(repo string, sg ...statsAdvice) statsAnswer {
		return statsAnswer{Repos: []string{repo}, State: statsReady, EndedPulls: 6, Suggestions: sg}
	}
	done := orgAdvice(stats.SuggestReviewerWait, 9*time.Hour, 0)
	done.Kind = string(stats.KindDone)
	o := app.orgStatsOf([]statsAnswer{
		answer("acme/app", orgAdvice(stats.SuggestTestsWait, 2*time.Hour, 0), orgAdvice(stats.SuggestIdleRuns, 0, 6), done),
		answer("acme/web", orgAdvice(stats.SuggestMergeWait, 3*time.Hour, 0), orgAdvice(stats.SuggestIdleRuns, 0, 8)),
		// main_breaks comes first though its time is the least.
		answer("acme/api", orgAdvice(stats.SuggestMainBreaks, 40*time.Minute, 0)),
	})
	var got []string
	for _, sg := range o.Top {
		got = append(got, sg.Repo+" "+sg.id)
	}
	want := []string{"acme/api main_breaks", "acme/web merge_wait", "acme/app tests_wait"}
	if !slices.Equal(got, want) {
		t.Fatalf("top 3 %v, want %v", got, want)
	}
	// The done suggestion is never a to-do: 5 of the 6 count.
	if o.TopCount != "Top 3 of 5, problems first" {
		t.Errorf("count %q", o.TopCount)
	}
	if top := o.Top[0]; top.Label != "Problem" || top.Tone != toneRed || top.Project != "" ||
		top.RepoLink != "/r/acme/api/report" || !top.Unavailable {
		t.Errorf("main_breaks shown as %+v", top)
	}
	body := renderOrg(t, app, orgData{Stats: o})
	if !strings.Contains(body, stats.NotAvailable) || !strings.Contains(body, "Top 3 of 5, problems first") {
		t.Errorf("page:\n%s", body)
	}

	// The same rule for a project and one of its repositories shows once:
	// the one with more time involved.
	repoOne := orgSuggestion{id: stats.SuggestTestsWait, repos: []string{"acme/app"}, time: time.Hour}
	project := orgSuggestion{id: stats.SuggestTestsWait, repos: []string{"ACME/app", "acme/web"}, time: 3 * time.Hour}
	other := orgSuggestion{id: stats.SuggestTestsWait, repos: []string{"acme/api"}, time: 2 * time.Hour}
	kept := orgDedupe([]orgSuggestion{repoOne, project, other})
	if len(kept) != 2 || kept[0].time != 3*time.Hour || kept[1].time != 2*time.Hour {
		t.Errorf("deduped %+v", kept)
	}
}

// #3267: the organization page's "Runs that did nothing" is the Report's
// count (the agents' rows: runs that did nothing plus starts that never
// checked in, accounts left out), not the runs table's.
func TestOrgStatsRunsThatDidNothingFollowTheAgentRows(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.runs = []store.StatsRun{
		{Repo: "acme/app", Started: statsNow.Add(-3 * time.Hour), Ended: statsNow.Add(-2 * time.Hour)},
	}
	f.days = append(f.days,
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-b", Runs: 4, RunsIdle: 1, RunsSilent: 2},
		store.StatsDay{Repo: "acme/web", Day: day(12), Agent: "builder-c", Runs: 2, RunsIdle: 1},
		store.StatsDay{Repo: "acme/web", Day: day(12), Agent: "someone", Account: true, Runs: 9, RunsIdle: 9},
	)
	app := orgStatsSite(t, f)
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "acme/web"})
	if want := "Runs that did nothing: 4 of 6."; !slices.Contains(o.Stats.Wasted, want) {
		t.Errorf("wasted %v, want %q", o.Stats.Wasted, want)
	}
}

func TestOrgStatsLeavesOutRepositoriesNotSeen(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	// A repository the person can't see, with the biggest waits and a
	// broken main.
	f.days = append(f.days, store.StatsDay{Repo: "other/secret", Day: day(12), MainBreaks: 3,
		Parts: map[string]store.StatsDayPart{stats.PartMerge: {Seconds: 90000, Starts: 9, Longest: 20000}}})
	f.pulls = append(f.pulls, mergedPulls("other/secret", 6)...)
	f.breaks = append(f.breaks, store.StatsBreak{Repo: "other/secret", PR: 7, FailingFrom: day(12), FailingTo: day(12).Add(5 * time.Hour)})
	app := orgStatsSite(t, f)
	ctx := keptIDsOnly(context.Background())
	o := app.orgPage(ctx, []string{"acme/app", "acme/web"})
	if slices.Contains(f.asked, "other/secret") {
		t.Fatalf("read the stats of a repository the person can't see: %v", f.asked)
	}
	for _, sg := range o.Stats.Top {
		if sg.Repo != "acme/app" && sg.Repo != "acme/web" {
			t.Errorf("suggestion of %s", sg.Repo)
		}
	}
	if o.Stats.SinkTitle != "Most waiting: the reviewer agent." || !strings.Contains(o.Stats.SinkText, "2 repositories") {
		t.Errorf("sink %q %q", o.Stats.SinkTitle, o.Stats.SinkText)
	}
	if !slices.Contains(o.Stats.Wasted, "1 merge broke the tests on main; main's tests failed for 1 h after them.") {
		t.Errorf("wasted %v", o.Stats.Wasted)
	}
	// The group's totals are its own repositories' only (#245): other/secret's
	// 25 h approved and waiting to be merged isn't in them.
	if len(o.Groups) != 1 {
		t.Fatalf("groups: %+v", o.Groups)
	}
	if got := o.Groups[0].Summary; !strings.HasSuffix(got, " · 2 h 20 min of waiting in total · biggest wait: pull requests waiting for the reviewer agent · 2 suggestions") {
		t.Errorf("group totals %q", got)
	}
}

// #245: each repository's "Biggest wait" is its own biggest waiting part
// with its time, and the column shows on the page; repositories with no
// stored numbers show "—".
func TestOrgBiggestWaitCell(t *testing.T) {
	t.Parallel()

	app := orgStatsSite(t, twoReposTwoDays())
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "acme/web", "acme/new"})
	got := map[string]string{}
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			got[r.Name] = r.BiggestWait
		}
	}
	want := map[string]string{"acme/app": "Reviewer agent, 1 h 10 min", "acme/web": "Reviewer agent, 30 min", "acme/new": "—"}
	if !maps.Equal(got, want) {
		t.Errorf("biggest wait %v, want %v", got, want)
	}
	body := renderOrg(t, app, o)
	if strings.Contains(body, "By project") || strings.Contains(body, "Not in a project") {
		t.Error("with no project the page still says By project or Not in a project")
	}
	for _, w := range []string{"<th scope=\"col\">Biggest wait</th>", "Reviewer agent, 1 h 10 min", "aria-label=\"Repositories\""} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if (orgRepoStats{has: true, biggest: &statsPart{Name: "Approved, waiting to be merged", Seconds: 9000}}).cell() != "Approved, waiting to be merged, 2 h 30 min" {
		t.Error("a part not named \"Waiting for …\" keeps its name")
	}
}

// #5717: a repository's time to merge on All repositories is the saved
// one, which leaves stopped hours out, the number Today shows: a pull
// request open 20 hours that was stopped for 19 counts as 1 hour, not the
// 20 hours of the history analysis; a repository with no saved numbers
// shows "—".
func TestOrgTimeToMergeLeavesStoppedHoursOut(t *testing.T) {
	t.Parallel()

	f := newFakeStats()
	var ttm stats.Histogram
	ttm.Add(time.Hour) // 20 hours open, 19 of them stopped
	f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), Merged: 1, TimeToMerge: ttm, ComputedAt: statsNow.Add(-5 * time.Minute)}}
	f.pulls = mergedPulls("acme/app", 1)
	app := orgStatsSite(t, f)
	o := app.orgPage(keptIDsOnly(context.Background()), []string{"acme/app", "acme/new"})
	got := map[string]string{}
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			got[r.Name] = r.TimeToMerge
		}
	}
	want := map[string]string{"acme/app": stats.Duration(time.Hour), "acme/new": "—"}
	if !maps.Equal(got, want) {
		t.Errorf("time to merge %v, want %v", got, want)
	}
}

// #5801: the numbers line says long waits in days and names what waited.
func TestOrgGroupStatsPlainWords(t *testing.T) {
	t.Parallel()

	rows := []orgRow{{stats: orgRepoStats{has: true, waiting: 140 * 24 * 3600, parts: []statsPart{
		{Part: stats.PartAgent, Name: "Waiting for an agent", Seconds: 100 * 24 * 3600},
		{Part: stats.PartTests, Name: "Waiting for tests", Seconds: 40 * 24 * 3600},
	}}}}
	head, _ := orgGroupStats(rows)
	if want := " · 140 days of waiting in total · biggest wait: tasks waiting for an agent"; head != want {
		t.Errorf("head %q, want %q", head, want)
	}
	if got := orgWaitTotal(47 * time.Hour); got != "47 h" {
		t.Errorf("under 48 h stays in hours: %q", got)
	}
	if got := orgWaitTotal(49 * time.Hour); got != "2 days" {
		t.Errorf("49 h is %q", got)
	}
}
