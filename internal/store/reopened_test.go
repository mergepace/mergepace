package store

import (
	"context"
	"testing"
	"time"
)

// Reopened issues are kept per repository (any case) with when, read by
// any copy after since, a later reopen replaces an earlier one and never
// the other way, and the writer drops rows older than keep and past the
// cap (#1210).
func TestReopenedIssues(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	keep := 24 * time.Hour
	must := func(got map[int]time.Time, err error) map[int]time.Time {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	read := func(repo string, since time.Time, most int) map[int]time.Time {
		t.Helper()
		return must(db.ReopenedIssues(ctx, repo, since, most))
	}
	if got := read("acme/app", t0.Add(-keep), 10); len(got) != 0 {
		t.Fatalf("reopened issues before any save: %v", got)
	}
	for _, bad := range []struct {
		repo   string
		number int
	}{{"", 1}, {"acme/app", 0}} {
		if err := db.SaveReopenedIssue(ctx, bad.repo, bad.number, t0, keep, 10); err == nil {
			t.Fatalf("saved a reopened issue %q #%d", bad.repo, bad.number)
		}
	}
	for i, n := range []int{31, 32} {
		if err := db.SaveReopenedIssue(ctx, "Acme/App", n, t0.Add(time.Duration(i)*time.Minute), keep, 10); err != nil {
			t.Fatal(err)
		}
	}
	if got := read("ACME/app", t0.Add(-keep), 10); len(got) != 2 || !got[31].Equal(t0) || !got[32].Equal(t0.Add(time.Minute)) {
		t.Fatalf("read %v", got)
	}
	if got := read("acme/other", t0.Add(-keep), 10); len(got) != 0 {
		t.Fatalf("another repository's rows were read: %v", got)
	}
	if got := read("acme/app", t0, 10); len(got) != 1 || got[32].IsZero() {
		t.Fatalf("since not followed: %v", got)
	}
	if got := read("acme/app", t0.Add(-keep), 1); len(got) != 1 || got[32].IsZero() {
		t.Fatalf("most not followed, or not the newest first: %v", got)
	}
	// An older reopen never replaces a later one; a later one does.
	if err := db.SaveReopenedIssue(ctx, "acme/app", 31, t0.Add(-time.Hour), keep, 10); err != nil {
		t.Fatal(err)
	}
	if got := read("acme/app", t0.Add(-keep), 10); !got[31].Equal(t0) {
		t.Fatalf("an older reopen replaced the later one: %v", got)
	}
	if err := db.SaveReopenedIssue(ctx, "acme/app", 31, t0.Add(2*time.Minute), keep, 10); err != nil {
		t.Fatal(err)
	}
	if got := read("acme/app", t0.Add(-keep), 10); !got[31].Equal(t0.Add(2 * time.Minute)) {
		t.Fatalf("a later reopen didn't replace the time: %v", got)
	}
	// Past the cap the oldest goes; past keep, the old ones go.
	if err := db.SaveReopenedIssue(ctx, "acme/app", 33, t0.Add(3*time.Minute), keep, 2); err != nil {
		t.Fatal(err)
	}
	if got := read("acme/app", t0.Add(-keep), 10); len(got) != 2 || !got[32].IsZero() {
		t.Fatalf("past the cap: %v", got)
	}
	if err := db.SaveReopenedIssue(ctx, "acme/app", 34, t0.Add(keep+150*time.Second), keep, 10); err != nil {
		t.Fatal(err)
	}
	if got := read("acme/app", time.Time{}, 10); len(got) != 2 || got[33].IsZero() || got[34].IsZero() {
		t.Fatalf("past keep: %v", got)
	}
}
