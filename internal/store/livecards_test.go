package store

import (
	"bytes"
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"
)

// Saved page data (#4704, #6052): one row per repository (any letter
// case) and page, replaced by a later read, never by an earlier one
// (another copy's older read finishing last), and deleted once old.
func TestPageSnaps(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	if _, _, found, err := db.PageSnap(ctx, "acme/app", "today"); err != nil || found {
		t.Fatalf("nothing saved yet: %v %v", found, err)
	}
	if err := db.SavePageSnap(ctx, "Acme/App", "today", []byte("one"), t0); err != nil {
		t.Fatal(err)
	}
	if err := db.SavePageSnap(ctx, "acme/app", "today", []byte("two"), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// An older read saved last doesn't replace the newer data.
	if err := db.SavePageSnap(ctx, "acme/app", "today", []byte("old"), t0.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	data, at, found, err := db.PageSnap(ctx, "ACME/app", "today")
	if err != nil || !found || !bytes.Equal(data, []byte("two")) || !at.Equal(t0.Add(time.Minute)) {
		t.Fatalf("got %q at %s %v %v, want the newer data", data, at, found, err)
	}
	// Another page of the same repository is its own row.
	if _, _, found, _ := db.PageSnap(ctx, "acme/app", "home"); found {
		t.Fatal("Today's data was read as Home's")
	}
	if err := db.SavePageSnap(ctx, "acme/app", "home", []byte("home"), t0); err != nil {
		t.Fatal(err)
	}
	if data, _, _, _ := db.PageSnap(ctx, "acme/app", "home"); !bytes.Equal(data, []byte("home")) {
		t.Fatalf("home: got %q", data)
	}
	if data, _, _, _ := db.PageSnap(ctx, "acme/app", "today"); !bytes.Equal(data, []byte("two")) {
		t.Fatalf("saving Home changed Today: got %q", data)
	}
	for name, save := range map[string]func() error{
		"no data":      func() error { return db.SavePageSnap(ctx, "acme/app", "today", nil, t0) },
		"no repo":      func() error { return db.SavePageSnap(ctx, "", "today", []byte("x"), t0) },
		"no page":      func() error { return db.SavePageSnap(ctx, "acme/app", "", []byte("x"), t0) },
		"no read time": func() error { return db.SavePageSnap(ctx, "acme/app", "today", []byte("x"), time.Time{}) },
		"too large":    func() error { return db.SavePageSnap(ctx, "acme/app", "today", make([]byte, maxPageSnapBytes+1), t0) },
	} {
		if err := save(); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	if err := db.SavePageSnap(ctx, "acme/other", "today", []byte("kept"), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteOldPageSnaps(ctx, t0.Add(2*time.Minute)); err != nil || n != 2 {
		t.Fatalf("deleted %d, %v; want the two old rows", n, err)
	}
	if _, _, found, _ := db.PageSnap(ctx, "acme/app", "today"); found {
		t.Fatal("old data was kept")
	}
	if _, _, found, _ := db.PageSnap(ctx, "acme/other", "today"); !found {
		t.Fatal("newer data was deleted")
	}
}

// Today's cards saved before page_snaps (live_cards) are read as page
// "today" after the migration, so the first visit after the deploy still
// answers from them.
func TestPageSnapsMigrationKeepsTodaysCards(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	const pageSnapsMigration = "migrations/0175_page_snaps.sql"
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	for _, n := range names {
		if n >= pageSnapsMigration {
			continue
		}
		b, _ := fs.ReadFile(migrations, n)
		before[n] = &fstest.MapFile{Data: b}
	}
	if err := db.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO live_cards (repo_key, data, read_at) VALUES ('acme/app', 'cards', $1)`, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	data, at, found, err := db.PageSnap(ctx, "acme/app", "today")
	if err != nil || !found || !bytes.Equal(data, []byte("cards")) || !at.Equal(t0) {
		t.Fatalf("got %q at %s %v %v, want the cards saved before", data, at, found, err)
	}
	if _, _, found, _ := db.PageSnap(ctx, "acme/app", "home"); found {
		t.Fatal("Today's cards were read as another page's")
	}
}

// The repositories opened lately for a page are listed newest first, and
// only one copy at a time gets a repository's lock.
func TestPageSnapRecentAndLock(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for repo, at := range map[string]time.Time{"acme/a": t0, "acme/b": t0.Add(time.Hour), "acme/old": t0.Add(-72 * time.Hour)} {
		if err := db.SavePageSnap(ctx, repo, "today", []byte("x"), at); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SavePageSnap(ctx, "acme/c", "home", []byte("x"), t0); err != nil {
		t.Fatal(err)
	}
	got, err := db.RecentPageSnapRepos(ctx, "today", t0.Add(-24*time.Hour), 10)
	if err != nil || len(got) != 2 || got[0] != "acme/b" || got[1] != "acme/a" {
		t.Fatalf("got %v %v, want acme/b then acme/a", got, err)
	}
	if got, _ := db.RecentPageSnapRepos(ctx, "today", t0.Add(-24*time.Hour), 1); len(got) != 1 {
		t.Fatalf("limit ignored: %v", got)
	}
	inner := false
	locked, err := db.WithPageSnapLock(ctx, "Acme/A", "today", func(ctx context.Context) error {
		l2, err := db.WithPageSnapLock(ctx, "acme/a", "today", func(context.Context) error { inner = true; return nil })
		if err != nil || l2 || inner {
			t.Errorf("a second copy got the lock: %v %v", l2, err)
		}
		return nil
	})
	if err != nil || !locked {
		t.Fatalf("first lock: %v %v", locked, err)
	}
	if l, err := db.WithPageSnapLock(ctx, "acme/a", "today", func(context.Context) error { return nil }); err != nil || !l {
		t.Fatalf("the lock was not released: %v %v", l, err)
	}
}
