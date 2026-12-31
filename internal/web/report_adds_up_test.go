package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// "What each agent did" adds up to "Agents merged N changes": each agent's
// pull requests are counted from the ones behind that number, and what was
// saved under a reviewer that never took a task is the last row.
func TestReportAgentsAddUp(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.pulls = nil
	for i, agent := range []string{"builder-a", "builder-a", "builder-a", "reviewer-a", "reviewer-a", ""} {
		opened := statsNow.Add(-time.Duration(30+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 10 + i, Agent: agent, Opened: opened, Ended: opened.Add(time.Hour), Outcome: stats.OutcomeMerged})
	}
	f.days = append(f.days,
		// The saved rows disagree: #15 is counted under two names.
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-a", TasksTaken: 4, PRs: 4, Merged: 4, Runs: 4},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "reviewer-a", PRs: 2, Merged: 2, Reviews: 5, ReviewerRuns: 5, Runs: 5})
	body := statsReport(t, f, true, 7)
	for _, want := range []string{"Agents merged 6 changes", "What each agent did, pull requests merged: builder-a 3, Agent not known 3"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in the page", want)
		}
	}
}

// Most of the time isn't known (the check didn't run): the page names no
// biggest wait and no average change, which would be shares of a few
// minutes, and says why.
func TestReportSaysMostlyUnknown(t *testing.T) {
	t.Parallel()

	page := func(unknown int64) string {
		f := twoReposTwoDays()
		f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), Parts: map[string]store.StatsDayPart{
			stats.PartAgent:   {Seconds: 2055, Starts: 7},
			stats.PartUnknown: {Seconds: unknown, Starts: 12},
		}}}
		for i := range f.pulls {
			f.pulls[i].Repo = "acme/app"
		}
		return statsReport(t, f, true, 7)
	}
	const why = "Not known for most of the time"
	if body := page(75810); strings.Contains(body, "The biggest wait, open changes included:") || strings.Contains(body, "Average change:") || !strings.Contains(body, why) {
		t.Error("a biggest wait or an average change is named from the 3% that is known")
	}
	if body := page(60); !strings.Contains(body, "The biggest wait, open changes included: an agent, 100% of all waiting.") || !strings.Contains(body, "Average change:") || strings.Contains(body, why) {
		t.Error("nearly all is known: the biggest wait and the average change are missing")
	}
}
