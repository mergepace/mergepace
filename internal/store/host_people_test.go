package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/hostpeople"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The saved list of who has access on the code hosts: one copy reads it at a
// time, a change its host tells marks it, and it goes when an account is
// disconnected.
func TestHostPeople(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	twoAccounts(t, db)
	ws := workspaceHolding(t, db, "100")
	list := func(what string, people int, stale bool) {
		t.Helper()
		l, err := db.HostPeople(ctx, ws)
		if err != nil || len(l.People) != people || l.Stale != stale {
			t.Errorf("%s: %+v, %v; want %d people, stale %v", what, l, err, people, stale)
		}
	}
	claim := func(at time.Time, want bool) {
		t.Helper()
		if got, err := db.ClaimHostPeople(ctx, ws, at, at.Add(time.Minute)); err != nil || got != want {
			t.Errorf("claim at %s: %v, %v; want %v", at.Sub(now), got, err, want)
		}
	}
	list("never read", 0, false)
	claim(now, true)
	claim(now.Add(time.Second), false)
	claim(now.Add(time.Minute), true)
	ana := hostpeople.List{People: []hostpeople.Person{{Host: "github.com", ID: "1", Login: "ana", Owns: []string{"acme"}}}}
	if err := db.SaveHostPeople(ctx, ws, ana, now); err != nil {
		t.Fatal(err)
	}
	list("read", 1, false)
	// A change on another account's host with the same number is not ours.
	if err := db.HostPeopleChanged(ctx, "gitlab.example", "100", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	list("another host's change", 1, false)
	if err := db.HostPeopleChanged(ctx, "github.com", "100", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	list("changed", 1, true)
	// A read that started before the change doesn't hide it.
	if err := db.SaveHostPeople(ctx, ws, ana, now.Add(500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	list("read before the change", 1, true)
	if err := db.SaveHostPeople(ctx, ws, ana, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	list("read after it", 1, false)

	if err := db.UnlinkWorkspaceSource(ctx, ws, workspaces.Account{Host: "github.com", OwnerID: "200"}, workspaces.Person{ID: "1", Login: "ana"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveHostPeople(ctx, ws, ana, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	list("an account disconnected", 0, false)
}

// The names a role shows are those of the workspace's accounts only.
func TestWorkspaceRepoNames(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	twoAccounts(t, db)
	ws := workspaceHolding(t, db, "100")
	before, err := db.WorkspaceRepoNames(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO org_repos (repo, org, taken, org_id) VALUES ('acme/zz-more', 'acme', now(), $1), ('other/zz', 'other', now(), NULL)`, ws); err != nil {
		t.Fatal(err)
	}
	after, err := db.WorkspaceRepoNames(ctx, ws)
	if err != nil || len(after) != len(before)+1 || after[len(after)-1] != "acme/zz-more" {
		t.Errorf("names %v, then %v, %v", before, after, err)
	}
	if _, err := db.WorkspaceRepoNames(ctx, "acme"); err != workspaces.ErrNotFound {
		t.Errorf("no workspace: %v", err)
	}
}

// A repository added before its account's login was known is its workspace's
// too, and never another's.
func TestWorkspaceRepoNamesLoginLater(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	twoAccounts(t, db)
	ws := workspaceHolding(t, db, "100")
	other, err := db.MakeWorkspace(ctx, "Other", "other", workspaces.Person{ID: "2", Login: "bo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkWorkspaceSource(ctx, other.ID, workspaces.Account{Host: "github.com", OwnerID: "300"}, workspaces.Person{ID: "2", Login: "bo"}); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"Late/one", "Else/one"} {
		if _, err := db.TakeOnRepoOwned(ctx, repo, 0, time.Now(), false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Late'), ('github.com', '300', 'Else')
		ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = EXCLUDED.owner_login`); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{ws: "late/one", other.ID: "else/one"} {
		if got, err := db.WorkspaceRepoNames(ctx, id); err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("names %v, %v, want %s alone", got, err, want)
		}
	}
}

// Deleting an account's data deletes the saved list of who has access in the
// workspace it is connected to, also one it shares: the list names its people.
// Another workspace's stays.
func TestDeletedAccountsHostPeople(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC()
	shared := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	other := testLinkedOrg(t, db, "Contoso", 2001, "gamma")
	list := hostpeople.List{People: []hostpeople.Person{{Host: "github.com", ID: "1", Login: "ana"}}}
	for _, id := range []string{shared.ID, other.ID} {
		if ok, err := db.ClaimHostPeople(ctx, id, now, now.Add(time.Minute)); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if err := db.SaveHostPeople(ctx, id, list, now); err != nil {
			t.Fatal(err)
		}
	}
	deleteAccountData(t, db, "acme")
	for id, want := range map[string]int{shared.ID: 0, other.ID: 1} {
		if l, err := db.HostPeople(ctx, id); err != nil || len(l.People) != want {
			t.Errorf("workspace %s lists %d people, want %d (%v)", id, len(l.People), want, err)
		}
	}
}
