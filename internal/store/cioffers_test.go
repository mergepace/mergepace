package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestCIOffers(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if _, ok, err := firstCIOffer(ctx, db, "acme/app"); err != nil || ok {
		t.Fatalf("no offer yet: ok %v err %v", ok, err)
	}
	at := time.Date(2026, 11, 11, 4, 0, 0, 123456789, time.UTC)
	o := CIOffer{Repo: "Acme/App", RepoHost: "github.com", RepoID: "7", Login: "octo", AccountID: 42, Workflow: "mergepace-launcher.yml",
		FileSHA: "abc", BaseSHA: "old", Roles: []string{"builder", "reviewer"}, Tiers: []string{"standard"}, Created: at}
	if err := db.SaveCIOffer(ctx, o); err != nil {
		t.Fatal(err)
	}
	got, ok, err := firstCIOffer(ctx, db, "ACME/app")
	if err != nil || !ok {
		t.Fatalf("read: ok %v err %v", ok, err)
	}
	if got.Repo != "Acme/App" || got.RepoHost != "github.com" || got.RepoID != "7" || got.Login != "octo" || got.AccountID != 42 || got.Workflow != o.Workflow ||
		got.FileSHA != "abc" || got.BaseSHA != "old" || !slices.Equal(got.Roles, o.Roles) || !slices.Equal(got.Tiers, o.Tiers) ||
		!got.Created.Equal(at.Truncate(time.Microsecond)) || got.Failed != "" {
		t.Fatalf("read back %+v", got)
	}

	// The time the caller had, finer than the database keeps, matches
	// nothing: callers use the value read back.
	if ok, err := db.SetCIOfferFailed(ctx, "acme/app", "mergepace-launcher.yml", got.Created.Add(time.Microsecond), "x"); err != nil || ok {
		t.Fatalf("another offer's time: ok %v err %v", ok, err)
	}
	if ok, err := db.SetCIOfferFailed(ctx, "acme/app", "mergepace-launcher.yml", got.Created, "the file changed"); err != nil || !ok {
		t.Fatalf("failed: ok %v err %v", ok, err)
	}
	if got, _, _ = firstCIOffer(ctx, db, "acme/app"); got.Failed != "the file changed" {
		t.Fatalf("failed = %q", got.Failed)
	}

	// A newer offer replaces it, and the older one can't be taken.
	o2 := o
	o2.Created, o2.Roles = at.Add(time.Hour), []string{"builder"}
	if err := db.SaveCIOffer(ctx, o2); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.TakeCIOffer(ctx, "acme/app", "mergepace-launcher.yml", got.Created); err != nil || ok {
		t.Fatalf("older offer taken: ok %v err %v", ok, err)
	}
	// Writing the older offer back (an add that failed) keeps the newer one.
	if err := db.SaveCIOffer(ctx, got); err != nil {
		t.Fatal(err)
	}
	newer, _, _ := firstCIOffer(ctx, db, "acme/app")
	if newer.Failed != "" || !slices.Equal(newer.Roles, []string{"builder"}) {
		t.Fatalf("newer offer %+v", newer)
	}
	// Taken once only.
	if ok, err := db.TakeCIOffer(ctx, "ACME/APP", "mergepace-launcher.yml", newer.Created); err != nil || !ok {
		t.Fatalf("take: ok %v err %v", ok, err)
	}
	if ok, err := db.TakeCIOffer(ctx, "acme/app", "mergepace-launcher.yml", newer.Created); err != nil || ok {
		t.Fatalf("taken twice: ok %v err %v", ok, err)
	}
	if _, ok, _ := firstCIOffer(ctx, db, "acme/app"); ok {
		t.Fatal("offer still there")
	}
}

// A rename or transfer moves the offer to the new name, for the same
// repository ID only: an offer another repository left under the new name
// goes, and one saved without an ID stays where it was (#1477).
func TestRenameRepoMovesCIOffer(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)
	offer := func(repo, id string) CIOffer {
		return CIOffer{Repo: repo, RepoHost: "github.com", RepoID: id, Login: "octo", Workflow: "mergepace-launcher.yml",
			FileSHA: "abc", Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: at}
	}
	for _, o := range []CIOffer{offer("acme/app", "42"), offer("neworg/app", "77"), offer("acme/other", "")} {
		if err := db.SaveCIOffer(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RenameRepo(ctx, "github.com", "42", "neworg/app"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := firstCIOffer(ctx, db, "acme/app"); err != nil || ok {
		t.Fatalf("offer left under the old name: ok %v err %v", ok, err)
	}
	got, ok, err := firstCIOffer(ctx, db, "neworg/app")
	if err != nil || !ok || got.Repo != "neworg/app" || got.RepoID != "42" {
		t.Fatalf("offer under the new name: %+v ok %v err %v", got, ok, err)
	}
	// Renaming a repository without an offer moves nothing.
	if _, err := db.RenameRepo(ctx, "github.com", "5", "acme/renamed"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := firstCIOffer(ctx, db, "acme/other"); !ok {
		t.Fatal("offer without an ID moved or dropped")
	}
	if _, ok, _ := firstCIOffer(ctx, db, "acme/renamed"); ok {
		t.Fatal("an offer moved to another repository")
	}
}

// After a missed rename, one repository's offers can sit under several
// names; renaming keeps only the newest and doesn't fail (#1500).
func TestRenameRepoKeepsNewestCIOfferOfSameID(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)
	offer := func(repo string, created time.Time, sha string) CIOffer {
		return CIOffer{Repo: repo, RepoHost: "github.com", RepoID: "42", Login: "octo", Workflow: "mergepace-launcher.yml",
			FileSHA: sha, Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: created}
	}
	save := func(offers ...CIOffer) {
		t.Helper()
		for _, o := range offers {
			if err := db.SaveCIOffer(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(name, sha string, gone ...string) {
		t.Helper()
		got, ok, err := firstCIOffer(ctx, db, name)
		if err != nil || !ok || got.FileSHA != sha || got.RepoID != "42" {
			t.Fatalf("offer under %s: %+v ok %v err %v", name, got, ok, err)
		}
		for _, g := range gone {
			if _, ok, err := firstCIOffer(ctx, db, g); err != nil || ok {
				t.Fatalf("offer left under %s: ok %v err %v", g, ok, err)
			}
		}
	}

	// Two names, renamed to a third: the newer offer moves.
	save(offer("acme/app", at, "old"), offer("neworg/app", at.Add(time.Hour), "new"))
	if _, err := db.RenameRepo(ctx, "github.com", "42", "neworg/app2"); err != nil {
		t.Fatal(err)
	}
	check("neworg/app2", "new", "acme/app", "neworg/app")

	// One already under the new name, an older one elsewhere: the newer stays.
	save(offer("acme/app", at, "old"))
	if _, err := db.RenameRepo(ctx, "github.com", "42", "neworg/app2"); err != nil {
		t.Fatal(err)
	}
	check("neworg/app2", "new", "acme/app")

	// A newer one elsewhere replaces the one under the new name.
	save(offer("acme/app", at.Add(2*time.Hour), "newest"))
	if _, err := db.RenameRepo(ctx, "github.com", "42", "neworg/app2"); err != nil {
		t.Fatal(err)
	}
	check("neworg/app2", "newest", "acme/app")
}

// firstCIOffer is repo's oldest offer, for tests of a repository with one.
func firstCIOffer(ctx context.Context, db *DB, repo string) (CIOffer, bool, error) {
	list, err := db.CIOffersOf(ctx, repo)
	if err != nil || len(list) == 0 {
		return CIOffer{}, false, err
	}
	return list[0], true, nil
}

// #1623: a repository keeps one offer per file. A second file's offer
// waits beside the first, a newer offer replaces only its own file's, and
// taking or failing one leaves the other as it was.
func TestCIOffersOnePerFile(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)
	first := CIOffer{Repo: "acme/app", Login: "octo", Workflow: "mergepace-launcher.yml", FileSHA: "one", Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: at}
	second := first
	second.Workflow, second.FileSHA, second.Created = "mergepace-launcher-2.yml", "two", at.Add(time.Minute)
	for _, o := range []CIOffer{second, first} {
		if err := db.SaveCIOffer(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	names := func() []string {
		t.Helper()
		list, err := db.CIOffersOf(ctx, "Acme/App")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range list {
			out = append(out, o.Workflow+"="+o.FileSHA+o.Failed)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"mergepace-launcher.yml=one", "mergepace-launcher-2.yml=two"}) {
		t.Fatalf("offers %v: both wait, oldest first", got)
	}
	// A newer offer for the first file replaces that one only.
	again := first
	again.FileSHA, again.Created = "one-again", at.Add(2*time.Minute)
	if err := db.SaveCIOffer(ctx, again); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"mergepace-launcher-2.yml=two", "mergepace-launcher.yml=one-again"}) {
		t.Fatalf("offers %v after the first file's newer offer", got)
	}
	// Failing or taking one file's offer needs its own name.
	if ok, err := db.SetCIOfferFailed(ctx, "acme/app", "mergepace-launcher.yml", second.Created, "x"); err != nil || ok {
		t.Fatalf("failed the other file's offer: ok %v err %v", ok, err)
	}
	if ok, err := db.SetCIOfferFailed(ctx, "acme/app", "mergepace-launcher-2.yml", second.Created, " changed"); err != nil || !ok {
		t.Fatalf("fail: ok %v err %v", ok, err)
	}
	if ok, err := db.TakeCIOffer(ctx, "acme/app", "mergepace-launcher-2.yml", again.Created); err != nil || ok {
		t.Fatalf("took the other file's offer: ok %v err %v", ok, err)
	}
	if ok, err := db.TakeCIOffer(ctx, "acme/app", "mergepace-launcher.yml", again.Created); err != nil || !ok {
		t.Fatalf("take: ok %v err %v", ok, err)
	}
	if got := names(); !slices.Equal(got, []string{"mergepace-launcher-2.yml=two changed"}) {
		t.Fatalf("offers %v after taking the first file's", got)
	}
}
