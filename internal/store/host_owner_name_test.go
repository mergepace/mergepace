package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// #1506: an account whose app was only installed has no name saved, so its
// workspace knows none of its repositories. A delivery's name fixes that,
// once, and only for the account it is surely about.
func TestNameHostOwner(t *testing.T) {
	t.Parallel()
	db, ctx := inviteDB(t), context.Background()
	twoAccounts(t, db) // 100 and 200, in one workspace, unnamed
	ws, now := workspaceHolding(t, db, "100"), time.Now()
	for repo, owner := range map[string]int64{"Acme/one": 100, "acme/two": 100, "Left/one": 300} {
		if _, err := db.TakeOnRepoOwned(ctx, repo, owner, now, false); err != nil {
			t.Fatal(err)
		}
	}
	repos := func(want ...string) {
		t.Helper()
		if got, err := db.WorkspaceRepoNames(ctx, ws); err != nil || !slices.Equal(got, want) {
			t.Errorf("repositories %v, %v, want %v", got, err, want)
		}
	}
	name := func(owner, login, kind string, want bool) {
		t.Helper()
		if known, err := db.NameHostOwner(ctx, "github.com", owner, login, kind); err != nil || known != want {
			t.Errorf("%s as %q: %v, %v, want %v", owner, login, known, err, want)
		}
	}
	login := func(owner string) (l string) {
		t.Helper()
		if err := db.pool.QueryRow(ctx, `SELECT coalesce((SELECT owner_login FROM host_owners WHERE host = 'github.com' AND owner_id = $1), '')`, owner).Scan(&l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	repos()
	name("100", "", "organization", false)
	name("100", "Acme", "", false)             // no kind: not a delivery's owner
	name("300", "Left", "organization", false) // in no workspace
	name("200", "Left", "organization", false) // its repositories are 300's
	repos()

	// Two server copies at once.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { name("100", "Acme", "organization", true) })
	}
	wg.Wait()
	repos("acme/one", "acme/two")

	name("200", "acme", "organization", false) // another account has it
	name("100", "Older", "organization", true) // an old delivery sent again
	if a, b, c := login("100"), login("200"), login("300"); a != "Acme" || b != "" || c != "" {
		t.Errorf("names %q, %q, %q", a, b, c)
	}
	if _, ok, err := db.WorkspaceOfAccount(ctx, "github.com", "300"); err != nil || ok {
		t.Errorf("a workspace was made for an account in none: %v, %v", ok, err)
	}

	// In a workspace since: named by the next delivery.
	if err := db.LinkWorkspaceSource(ctx, ws, workspaces.Account{Host: "github.com", OwnerID: "300"}, workspaces.Person{ID: "1", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	name("300", "Left", "organization", true)
	repos("acme/one", "acme/two", "left/one")
}
