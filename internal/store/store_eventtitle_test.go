package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// #1948: a review event's first line and link are saved and read back, so
// the history says what the review said and links to it after a restart;
// a review without them reads as before, and other kinds keep no link.
func TestReviewEventTitleAndLinkSavedAndReadBack(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	const link = "https://github.com/acme/app/pull/7#pullrequestreview-1"
	list := []events.Event{
		{At: now.Add(-4 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "rev", Detail: "approved aaaaaaaaaaaa", Title: "Looks good", Link: link},
		{At: now.Add(-3 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "lead", Detail: "changes_asked bbbbbbbbbbbb"},
		{At: now.Add(-2 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "long", Title: "x", Link: "https://github.com/" + strings.Repeat("a", events.LinkMax)},
		{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 7, Title: "Fix", Link: link},
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.Events().Recent(ctx, "acme/app", 10, now)
	if err != nil || len(got) != 4 {
		t.Fatalf("Recent = %d events, %v; want 4", len(got), err)
	}
	if e := got[3]; e.Title != "Looks good" || e.Link != link {
		t.Errorf("the review read back with title %q and link %q; want %q and %q", e.Title, e.Link, "Looks good", link)
	}
	if e := got[2]; e.Title != "" || e.Link != "" || e.Detail != "changes_asked bbbbbbbbbbbb" {
		t.Errorf("a review without text or link read back as %+v; want it as before", e)
	}
	if e := got[1]; e.Title != "x" || e.Link != "" {
		t.Errorf("a review with a link over events.LinkMax read back with link %q; want none", e.Link)
	}
	if e := got[0]; e.Title != "Fix" || e.Link != "" {
		t.Errorf("a merge read back with link %q; want none: only reviews keep one", e.Link)
	}
	all, err := db.RecentEvents(ctx, 10, 10, now)
	if err != nil || len(all) != 4 || all[3].Link != link {
		t.Fatalf("RecentEvents = %+v, %v; want the review's link read back", all, err)
	}
}
