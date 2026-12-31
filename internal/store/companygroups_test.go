package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The groups a company sign-in carries can be picked, and only those: a role
// given to one is Admin at most, at this workspace only, and goes with the
// sign-in.
func TestCompanyGroups(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	owner, now := Who{ID: "7", Login: "owner"}, time.Now().UTC().Truncate(time.Millisecond)
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	c := companySignIn(t, companySealer(t), o.ID, "p1", "https://login.example.com", "t1")
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GrantGroup(ctx, o.ID, "g-eng", GrantMember, owner, now); !errors.Is(err, ErrUnknownGroup) {
		t.Errorf("a group never seen: %v", err)
	}
	ids := companySession(t, db, "s1", 501, 1)
	many := []string{"g-eng", ""}
	for i := range access.MaxGroups + 5 {
		many = append(many, fmt.Sprintf("g%02d", i))
	}
	many = append(many, "z-last")
	signIn := func() []string {
		t.Helper()
		if err := db.SaveSessionSignIn(ctx, "s1", ids[0], access.SignIn{Provider: "p1", Org: access.Org(o.ID, o.Name), Tenant: "t1", At: now, Groups: many}); err != nil {
			t.Fatal(err)
		}
		in, err := db.SessionSignIns(ctx, "s1")
		i := slices.IndexFunc(in, func(s access.SignIn) bool { return s.Provider == "p1" })
		if err != nil || i < 0 {
			t.Fatalf("sign-ins %v, %v", in, err)
		}
		return in[i].Groups
	}
	if got := signIn(); slices.Contains(got, "z-last") || len(got) != access.MaxGroups {
		t.Errorf("groups kept before a role: %v", got)
	}
	groups, err := db.CompanyGroups(ctx, "p1")
	if err != nil || len(groups) != len(many)-1 || groups[len(groups)-1].ID != "z-last" || groups[0].Tenant != "t1" {
		t.Errorf("%d groups, %v", len(groups), err)
	}
	if _, err := db.GrantGroup(ctx, o.ID, "z-last", GrantOwner, owner, now); err == nil {
		t.Error("a group was made Owner")
	}
	change, err := db.GrantGroup(ctx, o.ID, "z-last", GrantAdmin, owner, now)
	if err != nil || change.NewRole != GrantAdmin || change.Tenant != "t1" || change.ProviderConfig != "p1" {
		t.Fatalf("give a role: %+v, %v", change, err)
	}
	// The group with a role is kept, whatever the order it comes in.
	if got := signIn(); !slices.Contains(got, "z-last") || len(got) != access.MaxGroups {
		t.Errorf("groups kept with a role: %v", got)
	}
	if found, err := db.RemoveGroupGrant(ctx, o.ID, "z-last", owner, now); err != nil || !found {
		t.Errorf("remove: %v, %v", found, err)
	}
	if found, err := db.RemoveGroupGrant(ctx, o.ID, "z-last", owner, now); err != nil || found {
		t.Errorf("remove again: %v, %v", found, err)
	}
	// Another address of the company: its groups are asked again.
	c.Options["issuer"] = "https://other.example.com"
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	if groups, err := db.CompanyGroups(ctx, "p1"); err != nil || len(groups) != 0 {
		t.Errorf("groups of the old address: %d, %v", len(groups), err)
	}
}

// keptGroups is the groups kept with account for workspace, and whether
// any are (#1639).
func keptGroups(t *testing.T, db *DB, account int64, workspace string) ([]string, bool) {
	t.Helper()
	var groups []string
	err := db.pool.QueryRow(context.Background(), `SELECT groups FROM account_groups WHERE account_id = $1 AND org_id = $2`, account, workspace).Scan(&groups)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return groups, true
}

// accountOf is the account identity belongs to.
func accountOf(t *testing.T, db *DB, identity int64) int64 {
	t.Helper()
	var account int64
	if err := db.pool.QueryRow(context.Background(), `SELECT account_id FROM identities WHERE id = $1`, identity).Scan(&account); err != nil {
		t.Fatal(err)
	}
	return account
}

// The groups a person's newest company sign-in carried are kept with their
// account, at most access.MaxGroups (those with a role first), beyond the
// session; the next sign-in replaces them. Changing the workspace's
// company sign-in, removing it or deleting the workspace deletes them
// (#1639).
func TestAccountGroupsKept(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	owner := Who{ID: "7", Login: "owner"}
	at := time.Date(2100, 1, 1, 9, 0, 0, 0, time.UTC)
	workspace := func(name string) (string, CompanySignIn) {
		t.Helper()
		o, err := db.MakeWorkspace(ctx, name, strings.ToLower(name), workspaces.Person{ID: "7", Login: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		c := companySignIn(t, companySealer(t), o.ID, "p-"+strings.ToLower(name), "https://login.example.com", "t1")
		if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
			t.Fatal(err)
		}
		return o.ID, c
	}
	signIn := func(sess string, identity int64, ws, provider string, at time.Time, groups ...string) {
		t.Helper()
		if _, err := db.SaveSignIn(ctx, session(sess, 701, "user701", time.Now().UTC()), 20); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveSessionSignIn(ctx, sess, identity, access.SignIn{Provider: provider, Org: access.Org(ws, "x"), Tenant: "t1", At: at, Groups: groups}); err != nil {
			t.Fatal(err)
		}
	}

	ws, c := workspace("FABRIKAM")
	ids := companySession(t, db, "s0", 701, 1)
	if _, err := db.pool.Exec(ctx, `UPDATE identities SET provider_config = $1 WHERE id = $2`, c.Provider, ids[0]); err != nil {
		t.Fatal(err)
	}
	account := accountOf(t, db, ids[0])
	many := []string{"g-a"}
	for i := range access.MaxGroups + 5 {
		many = append(many, fmt.Sprintf("g%02d", i))
	}
	many = append(many, "z-role")
	signIn("s1", ids[0], ws, c.Provider, at, many...)
	if _, err := db.GrantGroup(ctx, ws, "z-role", GrantMember, owner, at); err != nil {
		t.Fatal(err)
	}
	signIn("s1", ids[0], ws, c.Provider, at.Add(time.Minute), many...)
	got, ok := keptGroups(t, db, account, ws)
	if !ok || len(got) != access.MaxGroups || got[0] != "z-role" {
		t.Errorf("kept %d groups %q, want %d with the one with a role first", len(got), got, access.MaxGroups)
	}
	db.DeleteSignIn(ctx, "s1")
	if _, ok := keptGroups(t, db, account, ws); !ok {
		t.Error("the groups went with the session")
	}
	signIn("s1x", ids[0], ws, c.Provider, at.Add(time.Hour), "g-b")
	if got, _ := keptGroups(t, db, account, ws); !slices.Equal(got, []string{"g-b"}) {
		t.Errorf("the next sign-in: %q", got)
	}

	// Changing the company sign-in deletes them; so does removing it.
	c.Options["issuer"] = "https://other.example.com"
	if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || !changed {
		t.Fatalf("change: %v %v", changed, err)
	}
	if _, ok := keptGroups(t, db, account, ws); ok {
		t.Error("kept after the company sign-in changed")
	}
	signIn("s1y", ids[0], ws, c.Provider, at.Add(2*time.Hour), "g-b")
	if _, err := db.RemoveCompanySignIn(ctx, ws, owner, at); err != nil {
		t.Fatal(err)
	}
	if _, ok := keptGroups(t, db, account, ws); ok {
		t.Error("kept after the company sign-in was removed")
	}

	// Deleting the workspace deletes them.
	other, oc := workspace("Acme")
	if _, err := db.pool.Exec(ctx, `UPDATE identities SET provider_config = $1 WHERE id = $2`, oc.Provider, ids[0]); err != nil {
		t.Fatal(err)
	}
	signIn("s1z", ids[0], other, oc.Provider, at.Add(3*time.Hour), "g-c")
	if _, ok := keptGroups(t, db, account, other); !ok {
		t.Fatal("not kept")
	}
	if err := db.DeleteWorkspace(ctx, other, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := keptGroups(t, db, account, other); ok {
		t.Error("kept after the workspace was deleted")
	}
}
