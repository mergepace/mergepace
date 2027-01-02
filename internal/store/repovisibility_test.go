package store

import (
	"context"
	"testing"
	"time"
)

var visibilityAt = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

// savedVisibility is the saved answer of repo, failing the test on a
// database error.
func savedVisibility(t *testing.T, db *DB, repo string) (RepoVisibility, bool) {
	t.Helper()
	got, err := db.SavedPrivate(context.Background(), []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := got[repo]
	return v, ok
}

// An answer is saved with when it was learned; an older one never
// replaces it; the same answer isn't written again until the saved one is
// an hour old; a new answer replaces it at once.
func TestRepoVisibilitySaveOrder(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	save := func(private bool, at time.Time) {
		t.Helper()
		if err := db.SaveRepoVisibility(ctx, "Acme/App", private, at); err != nil {
			t.Fatal(err)
		}
	}
	want := func(private bool, at time.Time) {
		t.Helper()
		v, ok := savedVisibility(t, db, "acme/app")
		if !ok || v.Private != private || !v.At.Equal(at) {
			t.Fatalf("saved %+v (found %v), want private %v at %v", v, ok, private, at)
		}
	}
	save(true, visibilityAt)
	want(true, visibilityAt)
	save(false, visibilityAt.Add(-time.Minute)) // older: stays
	want(true, visibilityAt)
	save(true, visibilityAt.Add(10*time.Minute)) // unchanged, recent: not written
	want(true, visibilityAt)
	save(true, visibilityAt.Add(time.Hour)) // unchanged, an hour on: its time moves
	want(true, visibilityAt.Add(time.Hour))
	save(false, visibilityAt.Add(time.Hour+time.Second)) // changed: at once
	want(false, visibilityAt.Add(time.Hour+time.Second))

	if err := db.SaveRepoVisibility(ctx, "no-slash", true, visibilityAt); err == nil {
		t.Fatal("a name without an owner was saved")
	}
	// Never learned: not in the answer.
	got, err := db.SavedPrivate(ctx, []string{"acme/app", "acme/other"})
	if err != nil || len(got) != 1 {
		t.Fatalf("saved answers %+v, %v; want only acme/app", got, err)
	}
	if err := db.ForgetRepoVisibility(ctx, []string{"ACME/app"}); err != nil {
		t.Fatal(err)
	}
	if v, ok := savedVisibility(t, db, "acme/app"); ok {
		t.Fatalf("still saved after it was deleted: %+v", v)
	}
}

// A renamed repository keeps its answer under the new name, the newest of
// those under its names; one under the new name from before goes when
// older.
func TestRenameRepoMovesVisibility(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('acme/old', '{"repo":"acme/old","label":"app","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '500')`); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		repo    string
		private bool
		at      time.Time
	}{
		{"acme/old", true, visibilityAt},
		{"acme/new", false, visibilityAt.Add(-time.Hour)}, // an earlier repository's
		{"acme/other", false, visibilityAt},
	} {
		if err := db.SaveRepoVisibility(ctx, v.repo, v.private, v.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RenameRepoFrom(ctx, "github.com", "500", "Acme/New", "acme/old"); err != nil {
		t.Fatal(err)
	}
	if v, ok := savedVisibility(t, db, "acme/new"); !ok || !v.Private || !v.At.Equal(visibilityAt) {
		t.Fatalf("under the new name: %+v (found %v), want the moved private answer", v, ok)
	}
	if v, ok := savedVisibility(t, db, "acme/old"); ok {
		t.Fatalf("still under the old name: %+v", v)
	}
	if v, ok := savedVisibility(t, db, "acme/other"); !ok || v.Private {
		t.Fatalf("another repository's answer changed: %+v (found %v)", v, ok)
	}
}

// Deleting an organization's data deletes its repositories' answers and
// keeps another organization's.
func TestDeleteOrgDeletesVisibility(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, repo := range []string{"acme/app", "acme-two/app"} {
		if err := db.SaveRepoVisibility(ctx, repo, true, visibilityAt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		d, ok, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !ok || !d.Finished.IsZero() {
			break
		}
		if i > 200 {
			t.Fatal("the deletion didn't finish")
		}
	}
	if v, ok := savedVisibility(t, db, "acme/app"); ok {
		t.Fatalf("the deleted organization's answer is still saved: %+v", v)
	}
	if _, ok := savedVisibility(t, db, "acme-two/app"); !ok {
		t.Fatal("another organization's answer was deleted")
	}
}
