package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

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
