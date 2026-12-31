package stats

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// FlakyWindow is how far back flaky events count (the Report's "last 7
// days"), and MaxFlakyRows the most tests listed, the most often first.
const (
	FlakyWindow  = 7 * 24 * time.Hour
	MaxFlakyRows = 10
)

// FlakyTest is one test (or, when the code host named no tests, one CI job:
// JobOnly) that failed and then passed on the same commit in the window.
type FlakyTest struct {
	Name    string
	JobOnly bool
	// Commits is how many commits it failed and then passed on; Main and
	// PRs split them into main's and pull requests'.
	Commits, Main, PRs int
	// Held is the time agents' new work was held because of the commits
	// of main it broke (see Flaky).
	Held time.Duration
}

// FlakySummary is the flaky tests of one repository over FlakyWindow.
type FlakySummary struct {
	// Tests are the most often flaky first, at most MaxFlakyRows.
	Tests []FlakyTest
	// Total is how many tests were flaky (Tests may be cut).
	Total int
	// Main and PRs are the runs that broke: commits of main and commits of
	// pull requests, each counted once however many tests failed on it.
	Main, PRs int
	// Held is the minutes of held work in all, each commit counted once.
	Held time.Duration
}

// Flaky reads the flaky events in evs (the repository's kept-longer
// events, any order) for the FlakyWindow before now.
//
// Held work comes only from a red main: for a flaky failure on main, it is
// the time from that commit's main_red event to the next main_green or
// main_fixed (to now when main is still red). Pull request runs add none.
func Flaky(evs []events.Event, now time.Time) FlakySummary {
	sorted := slices.Clone(evs)
	slices.SortStableFunc(sorted, func(a, b events.Event) int { return a.At.Compare(b.At) })

	// held is how long each commit of main held work, by its 12 characters.
	held := map[string]time.Duration{}
	for i, e := range sorted {
		if e.Kind != events.MainRed || e.Detail == "" {
			continue
		}
		end := now
		for _, n := range sorted[i+1:] {
			if n.Kind == events.MainGreen || n.Kind == events.MainFixed {
				end = n.At
				break
			}
		}
		if d := end.Sub(e.At); d > 0 {
			if _, ok := held[short(e.Detail)]; !ok {
				held[short(e.Detail)] = d
			}
		}
	}

	type unit struct {
		FlakyTest
		first   time.Time
		commits map[string]bool
	}
	by := map[string]*unit{}
	var order []string
	seen := map[string]bool{} // commits counted in the totals
	var out FlakySummary
	for _, e := range sorted {
		if e.Kind != events.Flaky || e.At.IsZero() || e.At.After(now) || now.Sub(e.At) > FlakyWindow {
			continue
		}
		commit, job, tests := events.ParseFlaky(e.Detail)
		if commit == "" {
			continue
		}
		onMain := e.PR == 0
		if !seen[commit] {
			seen[commit] = true
			if onMain {
				out.Main++
				out.Held += held[commit]
			} else {
				out.PRs++
			}
		}
		names, jobOnly := tests, false
		if len(names) == 0 {
			names, jobOnly = []string{job}, true
		}
		for _, n := range names {
			if n == "" {
				continue
			}
			key := boolKey(jobOnly) + n
			u := by[key]
			if u == nil {
				u = &unit{FlakyTest: FlakyTest{Name: n, JobOnly: jobOnly}, first: e.At, commits: map[string]bool{}}
				by[key] = u
				order = append(order, key)
			}
			if u.commits[commit] {
				continue
			}
			u.commits[commit] = true
			u.Commits++
			if onMain {
				u.Main++
				u.Held += held[commit]
			} else {
				u.PRs++
			}
		}
	}
	for _, k := range order {
		out.Tests = append(out.Tests, by[k].FlakyTest)
	}
	slices.SortStableFunc(out.Tests, func(a, b FlakyTest) int {
		return cmp.Or(cmp.Compare(b.Commits, a.Commits), cmp.Compare(b.Held, a.Held))
	})
	out.Total = len(out.Tests)
	if len(out.Tests) > MaxFlakyRows {
		out.Tests = out.Tests[:MaxFlakyRows]
	}
	return out
}

func short(commit string) string {
	commit = strings.TrimSpace(commit)
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

func boolKey(b bool) string {
	if b {
		return "job\x00"
	}
	return "test\x00"
}

// DocFlakyTests is the flaky tests part of Mergepace's stats guide.
const DocFlakyTests = "docs/stats.md#flaky-tests"

// flakyMin is the fewest commits the flakiest test failed and passed on
// before rule 17 is shown.
const flakyMin = 3

// Rule 17: the test (or job, matched by job only) that failed and then
// passed on the most commits in the period, when that is 3 or more. A
// person decides, so it is KindAsk; it points to the guide.
func flakyTest(in SuggestInput) (Suggestion, bool) {
	var top *FlakyTest
	for i := range in.Flaky {
		t := &in.Flaky[i]
		if top == nil || t.Commits > top.Commits || t.Commits == top.Commits && t.Held > top.Held {
			top = t
		}
	}
	if top == nil || top.Commits < flakyMin {
		return Suggestion{}, false
	}
	what, label := "Test", "Test"
	if top.JobOnly {
		what, label = "CI job", "CI job (matched by job only)"
	}
	s := Suggestion{
		ID: SuggestFlakyTest,
		Numbers: []Number{
			{label, top.Name},
			{"Commits it failed on, then passed", strconv.Itoa(top.Commits)},
			{"On main", strconv.Itoa(top.Main)},
			{"On pull requests", strconv.Itoa(top.PRs)},
			{"Merging held", Duration(top.Held)},
		},
		Why:          "Shown when the test (or CI job) that failed and then passed on the same commit most often has done so on 3 or more commits.",
		DocLink:      DocFlakyTests,
		TimeInvolved: top.Held,
		Count:        top.Commits,
	}
	s.Sentence = what + " " + top.Name + " failed " + strconv.Itoa(top.Commits) + " times and passed on re-run: fix it"
	if top.Held > 0 {
		s.Sentence += ", it held up merging for " + Duration(top.Held) + " this week"
	}
	s.Sentence += "."
	return s, true
}
