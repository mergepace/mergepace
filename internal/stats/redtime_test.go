package stats

import (
	"reflect"
	"testing"
	"time"
)

// A 7-day Report listed breaks of up to 15 days (#478).
func TestBreaksInThePeriod(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	from := now.AddDate(0, 0, -7)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	got := BreaksIn([]SavedBreak{
		{Repo: "acme/app", Pull: 1, From: ago(15 * 24)},                   // no end, and main passed since
		{Repo: "acme/app", Pull: 2, From: ago(9 * 24), To: ago(8 * 24)},   // over before the period
		{Repo: "acme/app", Pull: 3, From: ago(8 * 24), To: ago(7*24 - 2)}, // 2 hours inside it
		{Repo: "Acme/App", Pull: 4, From: ago(30), To: ago(29)},           // inside it
		{Repo: "acme/app", Pull: 5, From: ago(3)},                         // still failing
		{Repo: "acme/other", Pull: 6, From: ago(15 * 24)},                 // still failing, for all of the period
	}, from, now)
	want := []MainBreak{
		{Pull: 3, Failed: 2 * time.Hour}, {Pull: 4, Failed: time.Hour}, {Pull: 5, Failed: 3 * time.Hour},
		{Pull: 6, Failed: 7 * 24 * time.Hour},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}
