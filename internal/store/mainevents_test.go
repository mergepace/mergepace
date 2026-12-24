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
	want := []string{"main_green -47h0m0s", "main_red -1h0m0s", "main_green 1h0m0s", "auto_reverted 3h0m0s"}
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
}
