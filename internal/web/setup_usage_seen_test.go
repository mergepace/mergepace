package web

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// reportsOnly hides store.DB's UsageStartsSeen, so usageSeenOf reads every
// report as it did before the count moved into the database.
type reportsOnly struct{ db *store.DB }

func (r reportsOnly) UsageReports(ctx context.Context, repo string, from, to time.Time) ([]store.UsageReport, error) {
	return r.db.UsageReports(ctx, repo, from, to)
}

// The usage row's facts counted in the database are the ones counted from
// every report: in and out of the window, other repositories (and the
// repository's name in another case), reports without a start or a kind,
// snapshots, other senders and ignored reports.
func TestUsageSeenSQLMatchesReports(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	from := now.Add(-usageRunsShown)
	n := 0
	add := func(repo, start, kind, login string, at time.Time) int64 {
		t.Helper()
		n++
		r := usage.Report{Repo: repo, ReportID: fmt.Sprintf("r-%d", n), StartID: start, Kind: kind, Tokens: usage.Tokens{Read: new(int64(n))}}
		id, _, err := db.AddUsageReport(ctx, r, store.UsageMeta{ReceivedAt: at, Login: login})
		if err != nil {
			t.Fatalf("report %d: %v", n, err)
		}
		return id
	}
	in := now.Add(-time.Hour)
	add("acme/app", "s-1", "final", "octo", in)
	add("acme/app", "s-2", "snapshot", "octo", in)
	add("acme/app", "s-2", "final", "hubot", in.Add(time.Minute))
	add("acme/app", "s-3", "snapshot", "", in)                         // the server's token
	add("acme/app", "s-3", "final", "octo", in)                        // the same run, another sender
	add("acme/app", "s-4", "", "octo", in)                             // no kind
	add("acme/app", "", "snapshot", "octo", in)                        // no start: counts nowhere
	add("ACME/App", "s-5", "final", "octo", in)                        // the repository in another case
	add("acme/app", "s-6", "snapshot", "octo", from.Add(-time.Second)) // before the window
	add("acme/app", "s-6", "final", "octo", from)                      // at its start: in
	add("acme/app", "s-7", "snapshot", "octo", now)                    // at its end: out
	add("acme/other", "s-1", "snapshot", "octo", in)                   // another repository
	ignored := add("acme/app", "s-8", "snapshot", "octo", in)          // ignored below
	add("acme/app", "s-9", "final", "octo", in)
	ignoredSnap := add("acme/app", "s-9", "snapshot", "octo", in) // ignored: s-9 stays without a snapshot
	for _, id := range []int64{ignored, ignoredSnap} {
		if _, err := db.IgnoreUsageReport(ctx, "acme/app", id, "octo", now, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ { // more runs, some with snapshots
		start := fmt.Sprintf("s-a%d", i%12)
		kind := "final"
		if i%5 == 0 {
			kind = "snapshot"
		}
		add("acme/app", start, kind, fmt.Sprintf("bot-%d", i%3), in.Add(-time.Duration(i)*5*time.Hour))
	}

	for _, repo := range []string{"acme/app", "Acme/App", "acme/other", "acme/none"} {
		for _, w := range [][2]time.Time{{from, now}, {in, now}, {from.Add(-48 * time.Hour), now.Add(time.Hour)}} {
			got, err := usageSeenOf(ctx, db, repo, w[0], w[1])
			if err != nil {
				t.Fatal(err)
			}
			want, err := usageSeenOf(ctx, reportsOnly{db}, repo, w[0], w[1])
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s %v–%v:\nin the database %v\nfrom the reports %v", repo, w[0], w[1], got, want)
			}
		}
	}
	got, err := usageSeenOf(ctx, db, "acme/app", from, now)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]usageSeen{"s-1": {any: true}, "s-2": {true, true}, "s-3": {true, true}, "s-4": {any: true},
		"s-5": {any: true}, "s-6": {any: true}, "s-9": {any: true}} {
		if got[id] != want {
			t.Errorf("%s: %+v, want %+v", id, got[id], want)
		}
	}
	for _, id := range []string{"", "s-7", "s-8"} {
		if _, ok := got[id]; ok {
			t.Errorf("%q counted: %v", id, got)
		}
	}
}

// The kept read lasts usageSeenFor, a new report drops it, and the cache
// stays within usageSeenMax.
func TestUsageSeenCache(t *testing.T) {
	t.Parallel()
	var c usageSeenCache
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	seen := map[string]usageSeen{"s-1": {any: true}}
	starts := []launcher.Start{{ID: "s-1", Repo: "acme/app", At: now.Add(-time.Hour)}}
	c.put("Acme/App", seen, starts, now)
	if got, gotStarts, ok := c.get("acme/app", now.Add(usageSeenFor-time.Second)); !ok || !maps.Equal(got, seen) || len(gotStarts) != 1 || gotStarts[0].ID != "s-1" {
		t.Fatalf("fresh: %v %v %v", got, gotStarts, ok)
	}
	if _, _, ok := c.get("acme/app", now.Add(usageSeenFor)); ok {
		t.Fatal("kept past usageSeenFor")
	}
	if _, _, ok := c.get("acme/app", now.Add(-time.Second)); ok {
		t.Fatal("kept with the clock gone back")
	}
	c.forget("ACME/app")
	if _, _, ok := c.get("acme/app", now); ok {
		t.Fatal("kept after a new report")
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < usageSeenMax; i++ {
				repo := fmt.Sprintf("o/r-%d-%d", g, i)
				c.put(repo, seen, nil, now)
				c.get(repo, now)
				if i%7 == 0 {
					c.forget(repo)
				}
			}
		}()
	}
	wg.Wait()
	if n := c.lru().Len(); n > usageSeenMax {
		t.Fatalf("%d repositories kept, want at most %d", n, usageSeenMax)
	}
}
