package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// MainEvents reads the kinds that say when main was red, from from on, with
// the last red and green before it, and nothing of other repositories.
func TestMainEvents(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	from := now.AddDate(0, 0, -7)
	at := func(d time.Duration) time.Time { return from.Add(d) }
	if err := db.AddEvents(ctx, []events.Event{
		{At: at(-48 * time.Hour), Repo: "acme/app", Kind: events.MainRed, PR: 1},
		{At: at(-47 * time.Hour), Repo: "acme/app", Kind: events.MainGreen},
		{At: at(-time.Hour), Repo: "Acme/App", Kind: events.MainRed, PR: 2, Detail: "abc"},
		{At: at(-30 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 3}, // before from: left out
		{At: at(time.Hour), Repo: "acme/app", Kind: events.MainGreen},
		{At: at(time.Hour), Repo: "acme/app", Kind: events.CIPassed, PR: 4}, // another kind
		{At: at(2 * time.Hour), Repo: "acme/other", Kind: events.MainRed, PR: 5},
		{At: at(3 * time.Hour), Repo: "acme/app", Kind: events.AutoReverted, PR: 6},
		{At: at(4 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 8, Title: "Add dark mode"},
		{At: now.Add(time.Hour), Repo: "acme/app", Kind: events.MainRed, PR: 7}, // after to
	}, now); err != nil {
		t.Fatal(err)
	}
	evs, err := db.MainEvents(ctx, "ACME/app", from, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		got = append(got, e.Kind+" "+e.At.Sub(from).String())
	}
	want := []string{"main_green -47h0m0s", "main_red -1h0m0s", "main_green 1h0m0s", "auto_reverted 3h0m0s", "pr_merged 4h0m0s"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if evs[1].PR != 2 || evs[1].Detail != "abc" {
		t.Errorf("the red names pull request %d, %q", evs[1].PR, evs[1].Detail)
	}
	if evs[4].Title != "Add dark mode" {
		t.Errorf("the merge's title = %q", evs[4].Title)
	}
}

// SaveMainDays corrects the main numbers of saved days only: the day's other
// numbers, an agent's row, other repositories and days it isn't given stay,
// and no row is made.
func TestSaveMainDays(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	row := func(repo string, d time.Time, agent string) StatsDay {
		return StatsDay{Repo: repo, Day: d, Agent: agent, MainBreaks: 5, MainRedSeconds: 900, MainRedSecondsAfterMerge: 800, TasksTaken: 7, ComputedAt: day}
	}
	for repo, days := range map[string][]StatsDay{
		"acme/app":   {row("acme/app", day, ""), row("acme/app", day, "builder"), row("acme/app", day.AddDate(0, 0, 1), "")},
		"acme/other": {row("acme/other", day, "")},
	} {
		if err := db.SaveStats(ctx, repo, StatsRows{Days: days}); err != nil {
			t.Fatal(err)
		}
	}
	fixed := []StatsDay{{Day: day, MainBreaks: 1, MainRedSeconds: 60, MainRedSecondsAfterMerge: 30}, {Day: day.AddDate(0, 0, -1), MainRedSeconds: 5}}
	broke := StatsBreak{Repo: "acme/app", PR: 3, MergeCommit: "abc", FailingFrom: day.Add(time.Hour), FailingTo: day.Add(2 * time.Hour)}
	for range 2 { // safe to repeat
		if err := db.SaveMainDays(ctx, "ACME/app", fixed, []StatsBreak{broke}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.StatsDays(ctx, []string{"acme/app", "acme/other"}, day.AddDate(0, 0, -3), day.AddDate(0, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	agents, err := db.StatsAgentDays(ctx, []string{"acme/app"}, day, day)
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	for _, d := range append(got, agents...) {
		if d.TasksTaken != 7 {
			t.Errorf("%s %s %q: tasks taken %d, want 7", d.Repo, d.Day.Format(time.DateOnly), d.Agent, d.TasksTaken)
		}
		if d.Repo == "acme/app" && d.Day.Equal(day) && d.Agent == "" {
			changed++
			if d.MainBreaks != 1 || d.MainRedSeconds != 60 || d.MainRedSecondsAfterMerge != 30 {
				t.Errorf("the day wasn't corrected: %+v", d)
			}
		} else if d.MainRedSeconds != 900 && d.Agent == "" {
			t.Errorf("%s %s changed: %+v", d.Repo, d.Day.Format(time.DateOnly), d)
		}
	}
	if len(got) != 3 || changed != 1 {
		t.Errorf("%d days, %d corrected; want 3 and 1", len(got), changed)
	}
	if bs, err := db.StatsBreaks(ctx, []string{"acme/app"}, day, day); err != nil || len(bs) != 1 || bs[0].PR != 3 {
		t.Errorf("breaks %+v, %v", bs, err)
	}
}
