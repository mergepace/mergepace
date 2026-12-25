package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// #2052: taking a repository on records its owner's account ID when the
// caller knows it, only on a row taken as new; a row keeps the first ID
// (another account's never replaces it), a rename within the organization
// keeps it, and rows taken without one stay NULL.
func TestOrgReposOwnerID(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	owners := func(org string) RepoOwners {
		t.Helper()
		o, err := db.OwnerIDOf(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if o := owners("octo"); len(o.IDs) != 0 || o.Unrecorded {
		t.Fatalf("no rows: %+v", o)
	}
	if _, err := db.TakeOnRepoOwned(ctx, "Octo/app", 7, now, true); err != nil {
		t.Fatal(err)
	}
	if id, ok := owners("OCTO").Owner(); !ok || id != 7 {
		t.Fatalf("taken on with its owner: %d %v", id, ok)
	}
	// Held already: another account's ID changes nothing, nor does an
	// unknown one.
	for _, id := range []int64{9, 0} {
		if _, err := db.TakeOnRepoOwned(ctx, "octo/app", id, now, true); err != nil {
			t.Fatal(err)
		}
	}
	// Dropped and taken again by another account: kept.
	if err := db.DropRepos(ctx, []string{"octo/app"}); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteRepoOwners(ctx, []string{"octo/app"}, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TakeOnRepoOwned(ctx, "octo/app", 9, now, false); err != nil {
		t.Fatal(err)
	}
	if o := owners("octo"); len(o.IDs) != 1 || o.IDs[0] != 7 || o.Unrecorded {
		t.Fatalf("after another account: %+v", o)
	}
	// Renamed within the organization: the ID goes with it.
	if err := db.MoveRepo(ctx, "octo/app", "octo/app2"); err != nil {
		t.Fatal(err)
	}
	if id, ok := owners("octo").Owner(); !ok || id != 7 {
		t.Fatalf("renamed: %d %v", id, ok)
	}
	// Taken on with no ID known (a page): NULL, and the owner isn't one.
	if _, err := db.TakeOnRepo(ctx, "octo/page", now, false); err != nil {
		t.Fatal(err)
	}
	if o := owners("octo"); len(o.IDs) != 1 || !o.Unrecorded {
		t.Fatalf("with an unrecorded row: %+v", o)
	}
	if _, ok := owners("octo").Owner(); ok {
		t.Fatal("an owner with an unrecorded row")
	}
	// Taking it on again never fills a held row: only FillRepoOwner does.
	if _, err := db.TakeOnRepoOwned(ctx, "octo/page", 7, now, true); err != nil {
		t.Fatal(err)
	}
	if !owners("octo").Unrecorded {
		t.Fatal("a held row got an ID after it was taken on")
	}
	// Another account's row under the same login: two IDs, no owner.
	if _, err := db.TakeOnRepoOwned(ctx, "acme/x", 3, now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TakeOnRepoOwned(ctx, "acme/y", 4, now, false); err != nil {
		t.Fatal(err)
	}
	if o := owners("acme"); len(o.IDs) != 2 || o.Unrecorded {
		t.Fatalf("two accounts: %+v", o)
	}
	if _, ok := owners("acme").Owner(); ok {
		t.Fatal("an owner from two accounts")
	}
}

// #2052: the app added to repositories records their owner's account ID
// on the add-back marks, so a page taking one on later keeps it; a row
// holding a place or with an ID already is left as it is.
func TestNoteRepoOwners(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	if _, err := db.TakeOnRepo(ctx, "octo/held", now, false); err != nil {
		t.Fatal(err)
	}
	repos := []string{"octo/new", "octo/held", "bad"}
	if err := db.UndropRepos(ctx, repos); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteRepoOwners(ctx, repos, 7); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteRepoOwners(ctx, repos, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TakeOnRepo(ctx, "octo/new", now, false); err != nil {
		t.Fatal(err)
	}
	var got []string
	rows, err := db.pool.Query(ctx, `SELECT repo || '=' || COALESCE(owner_id::text, 'none') FROM org_repos ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if want := "octo/held=none,octo/new=7"; strings.Join(got, ",") != want {
		t.Fatalf("rows: %v, want %s", got, want)
	}
}

// #2222: moved to another organization by a delivery naming the same
// owner's account ID (an owner rename), the recorded ID goes with the
// repository: the new name counts as no row until it is taken on, against
// the cap, and keeps it then. A transfer to another account, or a
// delivery naming no ID, carries none; an ID under the new name is never
// replaced.
func TestOrgReposMoveOwned(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	for _, r := range []string{"old/app", "old/other", "old/none", "old/onto"} {
		if _, err := db.TakeOnRepoOwned(ctx, r, 7, now, true); err != nil {
			t.Fatal(err)
		}
	}
	// A row under a new name already, from another account.
	if err := db.UndropRepos(ctx, []string{"new/onto"}); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteRepoOwners(ctx, []string{"new/onto"}, 9); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		from, to string
		owner    int64
	}{
		{"old/app", "New/app", 7},      // the same account, renamed
		{"old/other", "else/other", 8}, // transferred to another account
		{"old/none", "new/none", 0},    // the delivery names no ID
		{"old/onto", "new/onto", 7},    // onto another account's row
	} {
		if err := db.MoveRepoOwned(ctx, m.from, m.to, m.owner); err != nil {
			t.Fatalf("%s: %v", m.from, err)
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT repo || '=' || COALESCE(owner_id::text, 'none') FROM org_repos ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := "new/app=7,new/onto=9"; strings.Join(got, ",") != want {
		t.Fatalf("rows: %v, want %s", got, want)
	}
	// The mark holds no place and isn't a removal: the organization isn't
	// listed, and the app isn't taken as removed from it.
	if page, _, err := db.OrgsPage(ctx, "", 10); err != nil || len(page) != 0 {
		t.Fatalf("listed before it is taken on: %+v, %v", page, err)
	}
	if dropped, err := db.ReposDropped(ctx, []string{"new/app"}); err != nil || dropped["new/app"] {
		t.Fatalf("taken as removed: %v, %v", dropped, err)
	}
	// Taken on later (a page): it keeps the ID, and holds a place.
	if taken, err := db.TakeOnRepo(ctx, "new/app", now, false); err != nil || !taken {
		t.Fatalf("taken on: %v, %v", taken, err)
	}
	// new/onto is another account's: two IDs, no single owner.
	o := mustOwners(t, db, "new")
	if len(o.IDs) != 2 || o.IDs[0] != 7 || o.IDs[1] != 9 || o.Unrecorded {
		t.Fatalf("owners of new: %+v", o)
	}
	if o := mustOwners(t, db, "else"); len(o.IDs) != 0 {
		t.Fatalf("a transfer carried the old owner's ID: %+v", o)
	}
}

func mustOwners(t *testing.T, db *DB, org string) RepoOwners {
	t.Helper()
	o, err := db.OwnerIDOf(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// #325: a signed delivery fills the owner of a row that has none, once. It
// never does when anything saved says the name belongs to somebody else:
// another repository's ID under the name, or another owner in the account.
func TestFillRepoOwner(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	for _, r := range []string{"octo/app", "octo/two", "acme/old", "acme/none", "mixed/a", "mixed/b"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatal(err)
		}
	}
	for repo, id := range map[string]string{"Octo/App": "99", "acme/old": "11"} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, host, repo_id)
			VALUES ($1, $1, 'ana', now(), now() + interval '1 day', 'github.com', $2)`, repo, id); err != nil {
			t.Fatal(err)
		}
	}
	fill := func(repo, id string, owner, want int64) {
		t.Helper()
		if got, err := db.FillRepoOwner(ctx, repo, "github.com", id, owner); err != nil || got != want {
			t.Errorf("%s by %d: recorded %d, %v; want %d", repo, owner, got, err, want)
		}
	}
	fill("Octo/app", "99", 7, 7)     // the repository the name's saved keys are for
	fill("octo/app", "99", 9, 7)     // recorded: kept
	fill("octo/two", "98", 9, 0)     // the account has another owner recorded
	fill("octo/two", "98", 7, 7)     // the same one
	fill("acme/old", "12", 5, 0)     // another repository took the name
	fill("acme/none", "", 5, 0)      // the delivery names no repository
	fill("acme/none", "13", 5, 5)    // nothing saved says otherwise
	fill("acme/unknown", "14", 5, 0) // not taken on
	if o, err := db.OwnerIDOf(ctx, "octo"); err != nil || o.Unrecorded || len(o.IDs) != 1 || o.IDs[0] != 7 {
		t.Errorf("octo: %+v %v", o, err)
	}
}
