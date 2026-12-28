package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// #1212: once new_orgs_per_day organizations were first taken on today
// (UTC), a repository of an organization not seen before is refused with
// the beta-full words; known organizations (a freed row counts) never are;
// yesterday's don't count; no cap refuses nothing.
func TestNewOrgsPerDay(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: capOf(2)}, false).WithSupport("mailto:help@example.com"))
	ctx := context.Background()
	now := time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)
	yesterday := now.Add(-24 * time.Hour)
	take := func(repo string, at time.Time) error {
		_, err := db.TakeOnRepo(ctx, repo, at, false)
		return err
	}
	if err := take("old/one", yesterday); err != nil {
		t.Fatalf("yesterday's: %v", err)
	}
	for _, r := range []string{"a/one", "b/one"} {
		if err := take(r, now); err != nil {
			t.Fatalf("below the cap, %s: %v", r, err)
		}
	}
	// A third new organization today is refused, words exactly.
	err := take("c/one", now)
	if fe := fullOf(err); fe == nil || fe.Kind != orglimits.NewOrgsPerDay || err.Error() != "No more new workspaces today. Try again tomorrow. If it can't wait, write to help@example.com." {
		t.Fatalf("third new organization: %v", err)
	}
	if _, err := db.CheckRepoAt(ctx, "c/two", now); fullOf(err) == nil || fullOf(err).Kind != orglimits.NewOrgsPerDay {
		t.Fatalf("check for a new organization: %v", err)
	}
	// Known organizations: more repositories, yesterday's, a freed one.
	for _, r := range []string{"a/two", "old/two", "B/three"} {
		if err := take(r, now); err != nil {
			t.Fatalf("known organization, %s: %v", r, err)
		}
	}
	if err := db.FreeRepo(ctx, "a/one", now); err != nil {
		t.Fatal(err)
	}
	if err := db.FreeRepo(ctx, "a/two", now); err != nil {
		t.Fatal(err)
	}
	if err := db.FreeRepo(ctx, "a/three", now); err != nil {
		t.Fatal(err)
	}
	if err := take("a/four", now); err != nil {
		t.Fatalf("an organization whose places were all freed is still known: %v", err)
	}
	if err := take("c/one", now); fullOf(err) == nil {
		t.Fatalf("still refused: %v", err)
	}
	// Tomorrow there is room again.
	if err := take("c/one", now.Add(24*time.Hour)); err != nil {
		t.Fatalf("next day: %v", err)
	}
	// No cap: nothing is refused.
	db.SetOrgLimits(orglimits.Default())
	for i := range 5 {
		if err := take(fmt.Sprintf("n%d/x", i), now); err != nil {
			t.Fatalf("no cap: %v", err)
		}
	}
}

// #1785: an organization whose only repositories were freed and comes back
// keeps its first day, so it doesn't use up one of today's new-organization
// places; a truly new one still does.
func TestNewOrgsPerDayReturningOrg(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: capOf(1)}, false))
	ctx := context.Background()
	now := time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)
	yesterday := now.Add(-24 * time.Hour)
	if _, err := db.TakeOnRepo(ctx, "back/one", yesterday, false); err != nil {
		t.Fatal(err)
	}
	if err := db.FreeRepo(ctx, "back/one", yesterday); err != nil {
		t.Fatal(err)
	}
	// It comes back today: taken again, as a known organization.
	if taken, err := db.TakeOnRepo(ctx, "back/one", now, false); err != nil || !taken {
		t.Fatalf("returning: %v %v", taken, err)
	}
	// Today's one place is still free for a new organization.
	if held, err := db.CheckRepoAt(ctx, "new/one", now); err != nil || held {
		t.Fatalf("check for a new organization after a returning one: %v %v", held, err)
	}
	if _, err := db.TakeOnRepo(ctx, "new/one", now, false); err != nil {
		t.Fatalf("new organization after a returning one: %v", err)
	}
	// That one used it up.
	if _, err := db.TakeOnRepo(ctx, "newer/one", now, false); fullOf(err) == nil || fullOf(err).Kind != orglimits.NewOrgsPerDay {
		t.Fatalf("second new organization today: %v", err)
	}
	if _, err := db.CheckRepoAt(ctx, "newer/one", now); fullOf(err) == nil {
		t.Fatalf("check for a second new organization today: %v", err)
	}
}

// #1212: two copies of the server racing for the last place of the day
// can't both take it.
func TestNewOrgsPerDayRace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: capOf(1)}, false))
	ctx, now := context.Background(), time.Now().UTC()
	var wg sync.WaitGroup
	var mu sync.Mutex
	taken := 0
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := db.TakeOnRepo(ctx, fmt.Sprintf("org%d/app", i), now, false); err == nil && ok {
				mu.Lock()
				taken++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if taken != 1 {
		t.Fatalf("%d organizations took the one place", taken)
	}
}

// #2074: organizations first taken on a later day don't count for an
// earlier day (CheckRepoAt at a time in the past).
func TestNewOrgsPerDayLaterDays(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: capOf(1)}, false))
	ctx := context.Background()
	day := time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)
	if _, err := db.TakeOnRepo(ctx, "later/one", day.Add(24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckRepoAt(ctx, "early/one", day); err != nil {
		t.Fatalf("an organization taken the next day counted for this one: %v", err)
	}
	if _, err := db.TakeOnRepo(ctx, "early/one", day, false); err != nil {
		t.Fatalf("taking one on the earlier day: %v", err)
	}
	if _, err := db.CheckRepoAt(ctx, "early2/one", day); fullOf(err) == nil {
		t.Fatalf("a second new organization that day: %v", err)
	}
}
