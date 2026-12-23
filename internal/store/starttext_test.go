package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// startTextVersion reads repo's start id's saved role_text_version, and
// whether the start is there.
func startTextVersion(t *testing.T, db *DB, repo, id string) (string, bool) {
	t.Helper()
	v, ok, err := db.StartTextVersion(context.Background(), repo, id)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

func addTextStart(t *testing.T, db *DB, repo, id string, at time.Time) {
	t.Helper()
	st := launcher.Start{ID: id, Repo: repo, LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "new_work",
		Reason: "Mergepace started you.", At: at, Result: launcher.ResultSent}
	if err := db.AddStart(context.Background(), st); err != nil {
		t.Fatal(err)
	}
}

// The first version saved is kept: a second save with changed text leaves
// it, and another repository's start of the same ID is its own (#549).
func TestSaveStartTextKeepsFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	addTextStart(t, db, "acme/app", "s-00000000a1", now)
	addTextStart(t, db, "acme/other", "s-00000000a1", now)
	if v, ok := startTextVersion(t, db, "acme/app", "s-00000000a1"); !ok || v != "" {
		t.Fatalf("a new start's version = %q (%v), want none", v, ok)
	}
	for _, v := range []string{"", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0"} {
		if err := db.SaveStartText(ctx, "acme/app", "s-00000000a1", v); err != nil {
			t.Fatal(err)
		}
	}
	if v, _ := startTextVersion(t, db, "acme/app", "s-00000000a1"); v != "" {
		t.Fatalf("an empty or overlong version was saved: %q", v)
	}
	if err := db.SaveStartText(ctx, "ACME/App", "s-00000000a1", "aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStartText(ctx, "acme/app", "s-00000000a1", "bbbbbbbbbbbb"); err != nil {
		t.Fatal(err)
	}
	if v, _ := startTextVersion(t, db, "acme/app", "s-00000000a1"); v != "aaaaaaaaaaaa" {
		t.Fatalf("version = %q, want the first one saved", v)
	}
	if v, _ := startTextVersion(t, db, "acme/other", "s-00000000a1"); v != "" {
		t.Fatalf("another repository's start got %q", v)
	}
	if err := db.SaveStartText(ctx, "acme/app", "s-00000000ff", "cccccccccccc"); err != nil {
		t.Fatalf("a start that doesn't exist: %v", err)
	}
}

// A rename moves the version with its start, and deleting the organization's
// data or old starts takes it with the row (#549).
func TestStartTextFollowsRenameAndDelete(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('acme/app', '{"repo":"acme/app","label":"app","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '400')`); err != nil {
		t.Fatal(err)
	}
	// Only a stopped start moves with a rename (#4240); the others stay as
	// history under the old name, and the version stays on each with it.
	addTextStart(t, db, "acme/app", "s-00000000a1", now)
	addTextStart(t, db, "acme/app", "s-00000000a2", now)
	addTextStart(t, db, "acme-two/app", "s-00000000b1", now)
	for _, s := range []struct{ repo, id, v string }{{"acme/app", "s-00000000a1", "aaaaaaaaaaaa"}, {"acme/app", "s-00000000a2", "a2a2a2a2a2a2"}, {"acme-two/app", "s-00000000b1", "bbbbbbbbbbbb"}} {
		if err := db.SaveStartText(ctx, s.repo, s.id, s.v); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := db.StopStart(ctx, "acme/app", "s-00000000a1", now, "octo", 7); err != nil || !ok {
		t.Fatalf("stop: %v, %v", ok, err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "400", "acme/renamed"); err != nil {
		t.Fatal(err)
	}
	if v, ok := startTextVersion(t, db, "acme/renamed", "s-00000000a1"); !ok || v != "aaaaaaaaaaaa" {
		t.Fatalf("after the rename: %q (%v), want aaaaaaaaaaaa under the new name", v, ok)
	}
	if v, ok := startTextVersion(t, db, "acme/app", "s-00000000a2"); !ok || v != "a2a2a2a2a2a2" {
		t.Fatalf("the start left under the old name: %q (%v)", v, ok)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	for _, s := range []struct{ repo, id string }{{"acme/renamed", "s-00000000a1"}, {"acme/app", "s-00000000a2"}} {
		if _, ok := startTextVersion(t, db, s.repo, s.id); ok {
			t.Errorf("%s %s outlived its organization's deletion", s.repo, s.id)
		}
	}
	if v, ok := startTextVersion(t, db, "acme-two/app", "s-00000000b1"); !ok || v != "bbbbbbbbbbbb" {
		t.Fatalf("another organization's start: %q (%v)", v, ok)
	}
	if _, err := db.DeleteOldStarts(ctx, now.Add(time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := startTextVersion(t, db, "acme-two/app", "s-00000000b1"); ok {
		t.Error("an old start's row (and its version) outlived DeleteOldStarts")
	}
}
