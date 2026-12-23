package web

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// "This week vs last week" is the same on the Report and in the digest, its
// numbers worked out from the stored rows of the last 7 days and the 7
// before, and the top suggestions are in the Org page's order, at most 3,
// each with at most one action.
func TestWeeklyReview(t *testing.T) {
	t.Parallel()
	f := twoReposTwoDays()
	// Last week (statsNow is Fri 13 Nov: the 7 days are 7-13, the 7 before 31 Oct-6 Nov).
	opened := day(3)
	f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 3, Opened: opened, Ended: opened.Add(5 * time.Hour), Outcome: stats.OutcomeMerged})
	f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(4), PRsReviewed: 4, PRsChangesAsked: 1, MainRedSeconds: 7200},
		store.StatsDay{Repo: "acme/app", Day: day(-5)}, // counting began before last week
		// Runs that did nothing: counted as the Agents table counts them,
		// those that checked in and did nothing and those that never did.
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-a", Runs: 3, RunsIdle: 1, RunsSilent: 1},
		store.StatsDay{Repo: "acme/app", Day: day(4), Agent: "builder-a", Runs: 2, RunsSilent: 1})
	for i := range f.days {
		f.days[i].MayBeIncomplete = false // every day fully counted
	}
	app := statsPage(t, f)
	link := func(h string) string { return "https://mp.example" + h }
	w, ok := app.weeklyReview(context.Background(), "acme/app", false, link)
	if !ok {
		t.Fatal("the week can't be read")
	}
	got := map[string][2]string{}
	for _, r := range w.Numbers {
		got[r.Label] = [2]string{r.This, r.Last}
	}
	want := map[string][2]string{
		"Pull requests merged":                           {"4", "1"},
		"Time to merge (usual)":                          {"1 h", "5 h"},
		"Pull requests that needed changes after review": {"–", "25%"},
		"Tests failing on main":                          {"1 h", "2 h"},
		"Runs that did nothing":                          {"2", "1"},
		"Tasks dropped":                                  {"2", "0"},
	}
	for label, v := range want {
		if got[label] != v {
			t.Errorf("%s = %v, want %v", label, got[label], v)
		}
	}
	if len(w.Suggestions) > orgTopMax {
		t.Errorf("%d suggestions, want at most %d", len(w.Suggestions), orgTopMax)
	}
	for _, sg := range w.Suggestions {
		if sg.Sentence == "" || (sg.Link != "" && !strings.HasPrefix(sg.Link, "https://")) {
			t.Errorf("suggestion %+v", sg)
		}
	}
	// The Org page's order: the same list, problems first, cut to 3.
	a := sumStats([]string{"acme/app"}, 7, statsNow, readRows(t, f, "acme/app", 7), statsFacts{})
	var todo []orgSuggestion
	for _, sg := range a.Suggestions {
		if sg.Kind != string(stats.KindDone) {
			todo = append(todo, app.orgSuggestionOf("acme/app", a, sg))
		}
	}
	sort.SliceStable(todo, func(i, j int) bool { return orgBefore(todo[i], todo[j]) })
	if len(w.Suggestions) != min(orgTopMax, len(todo)) {
		t.Fatalf("%d suggestions, the Org page's top is %d", len(w.Suggestions), min(orgTopMax, len(todo)))
	}
	for i, sg := range w.Suggestions {
		if sg.Sentence != todo[i].Sentence {
			t.Errorf("suggestion %d = %q, want %q", i+1, sg.Sentence, todo[i].Sentence)
		}
	}
}

// A week that wasn't counted fully (a day lost events, or counting began
// mid-week) shows "not counted fully" and never a change figure (#2775); a
// lost day keeps its numbers, marked (#2925).
func TestWeeklyReviewPartialWeek(t *testing.T) {
	t.Parallel()
	complete := func(f *fakeStats) {
		f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(-5)})
		for i := range f.days {
			f.days[i].MayBeIncomplete = false
		}
	}
	read := func(t *testing.T, f *fakeStats) []stats.WeekRow {
		t.Helper()
		w, ok := statsPage(t, f).weeklyReview(context.Background(), "acme/app", false, func(h string) string { return h })
		if !ok {
			t.Fatal("the week can't be read")
		}
		return w.Numbers
	}
	t.Run("lost day this week", func(t *testing.T) {
		t.Parallel()
		f := twoReposTwoDays() // day 12 lost events
		complete(f)
		f.days[1].MayBeIncomplete = true
		for _, r := range read(t, f) {
			if !strings.HasSuffix(r.This, stats.WeekMayBeLow) && r.This != "–" || r.Change == "" && r.Label == "Pull requests merged" || r.Last == stats.WeekNotCounted || strings.HasSuffix(r.Last, stats.WeekMayBeLow) {
				t.Errorf("%s: %+v", r.Label, r)
			}
		}
	})
	t.Run("counting began mid last week", func(t *testing.T) {
		t.Parallel()
		f := twoReposTwoDays()
		f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(4)}) // first counted day, after 31 Oct
		for i := range f.days {
			f.days[i].MayBeIncomplete = false
		}
		for _, r := range read(t, f) {
			if r.Last != stats.WeekNotCounted || r.Change != "" || r.This == stats.WeekNotCounted {
				t.Errorf("%s: %+v", r.Label, r)
			}
		}
	})
	t.Run("counted fully", func(t *testing.T) {
		t.Parallel()
		f := twoReposTwoDays()
		complete(f)
		for _, r := range read(t, f) {
			if r.This == stats.WeekNotCounted || r.Last == stats.WeekNotCounted {
				t.Errorf("%s: %+v", r.Label, r)
			}
		}
	})
}

// With fewer than 5 pull requests from agents the numbers show and the
// suggestions say what is needed; with none at all it says so.
func TestWeeklyReviewNotEnough(t *testing.T) {
	t.Parallel()
	f := newFakeStats()
	app := statsPage(t, f)
	w, ok := app.weeklyReview(context.Background(), "acme/app", false, func(h string) string { return h })
	if !ok || len(w.Numbers) != 0 || w.Note != stats.WeekNoData() {
		t.Fatalf("no data: %+v %v", w, ok)
	}
	f.pulls = []store.StatsPull{{Repo: "acme/app", PR: 1, Opened: statsNow.Add(-3 * time.Hour), Ended: statsNow.Add(-time.Hour), Outcome: stats.OutcomeMerged}}
	w, ok = app.weeklyReview(context.Background(), "acme/app", false, func(h string) string { return h })
	if !ok || len(w.Numbers) != 9 || len(w.Suggestions) != 0 || !strings.Contains(w.Note, "at least 5 pull requests from agents") {
		t.Fatalf("few pull requests: %+v %v", w, ok)
	}
	f.err = io.ErrUnexpectedEOF
	if _, ok := app.weeklyReview(context.Background(), "acme/app", false, func(h string) string { return h }); ok {
		t.Error("an unreadable week is shown as if it were read")
	}
}

// "This week vs last week" has the row "Tokens per merged pull request" only
// when asked (people who may see usage, or the digest sent on), says "not
// known" for a week no run reported, and has no row when usage can't be
// read.
func TestWeeklyReviewTokensPerMerged(t *testing.T) {
	t.Parallel()
	row := func(f *fakeReportUsage, withUsage bool) (stats.WeekRow, bool) {
		app := statsPage(t, f.fakeStats)
		app.Usage = f
		w, ok := app.weeklyReview(context.Background(), "acme/app", withUsage, func(h string) string { return h })
		if !ok {
			t.Fatal("the week can't be read")
		}
		for _, r := range w.Numbers {
			if r.Label == stats.WeekTokensLabel {
				return r, true
			}
		}
		return stats.WeekRow{}, false
	}
	// The Usage section's number: only the merged pull requests whose runs
	// all reported (10, 12, 14 of 10, 12, 14, 16), not all tokens divided by
	// the merged ones (#3221).
	f := usageRows()
	r, ok := row(f, true)
	if !ok || r.This != "about 300k (from 3 of 4 merged) (may be low)" {
		t.Errorf("row = %+v, %v, want about 300k from 3 of 4 merged", r, ok)
	}
	if r, ok := row(usageRows(), false); ok {
		t.Errorf("row %+v without usage allowed", r)
	}
	bad := usageRows()
	bad.uerr = errors.New("db down")
	if r, ok := row(bad, true); ok {
		t.Errorf("row %+v when usage can't be read", r)
	}
	// No merged pull request whose runs all reported: not known, never 0.
	none := usageRows()
	none.upulls = []store.UsagePull{{PR: 10}, {PR: 12}}
	if r, _ := row(none, true); r.This != "not known (from 0 of 4 merged) (may be low)" {
		t.Errorf("row = %+v, want not known (from 0 of 4 merged)", r)
	}
}
