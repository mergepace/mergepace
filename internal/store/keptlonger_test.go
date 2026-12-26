package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Merge decisions wait for one repository's KeptLonger read, so a flood of
// one kind must not make it sort them all: it returns at most the cap, the
// newest, and the plan stops each kind's index read at the cap.
func TestKeptLongerCapsAFlood(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	most := events.KeepLongerMost + events.KeepCIHoldMost
	if err := db.AddEvents(ctx, []events.Event{
		{At: now.Add(-90 * 24 * time.Hour), Repo: "acme/app", Kind: events.ServerVersionChanged, Detail: "abc"},
		{At: now.Add(-24*time.Hour - 30*time.Minute), Repo: "acme/app", Kind: events.TaskClosed, Task: "#1"},
		{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.CIHoldStarted},
		{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 9, Title: "a title"},
		{At: now.Add(-time.Minute), Repo: "acme/other", Kind: events.PRMerged, PR: 3},
		{At: now.Add(-25 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 2},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, pr)
		SELECT $1::timestamptz - i * interval '1 second', 'acme/app', $2, 7 FROM generate_series(3600, 3600 + $3::int) i`,
		now, events.FixerStarted, 2*most); err != nil {
		t.Fatal(err)
	}
	got, err := db.Events().KeptLonger(ctx, "Acme/App", now)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for i, e := range got {
		count[e.Kind]++
		if i > 0 && e.At.After(got[i-1].At) {
			t.Fatalf("not newest first at %d", i)
		}
	}
	// The merge shares the cap with the flood; the others have their own.
	if count[events.PRMerged] != 1 || count[events.FixerStarted] != most-1 || count[events.ServerVersionChanged] != 1 ||
		count[events.TaskClosed] != 1 || count[events.CIHoldStarted] != 1 {
		t.Fatalf("kinds read: %v, want the merge, %d of the flood and one of each other", count, most-1)
	}
	if got[0].PR != 9 || got[0].Title != "a title" {
		t.Fatalf("newest: %+v, want the merge of #9", got[0])
	}
}
