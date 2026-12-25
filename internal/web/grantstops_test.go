package web

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// stopsGrants gives a group grant and a grant to the person directly, at
// org (the access check's group grants, which the database adapter will
// give once they are read from it).
type stopsGrants struct{ org access.Level }

func (g stopsGrants) Granted(context.Context, access.Who, []access.Level, bool) ([]access.Grant, error) {
	return []access.Grant{
		{Level: g.org, Role: access.Admin, Provider: "idp-acme", Tenant: "t-acme", Group: "g-eng"},
		{Level: g.org, Role: access.Viewer},
	}, nil
}

// brokenStops is a database whose stops can't be read.
type brokenStops struct{ PeopleStore }

func (brokenStops) AccountGrantStops(context.Context, int64, []levels.Ref) ([]store.GrantStop, error) {
	return nil, errors.New("database down")
}

// A stop saved in the database ends the person's group grant at its level
// for every sign-in made before it; a sign-in after it brings it back. The
// grant made to the person directly is unchanged. A stop that can't be
// read counts as stopped (#1017).
func TestGrantStopsEndGroupGrants(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	orgKey := store.OrgKey("github.com", "100")
	org := access.Org(orgKey, "acme")
	u := &auth.User{Login: "ana", ID: 42, AccountID: 7}

	check := grantChecker(db, u, nil)
	check.Grants, check.Now = stopsGrants{org: org}, func() time.Time { return now }
	signedIn := func(at time.Time) access.Who {
		who := u.Who()
		who.Session = &access.Session{SignIns: []access.SignIn{{Provider: "idp-acme", Org: org, Tenant: "t-acme", At: at, Groups: []string{"g-eng"}}}}
		return who
	}
	role := func(c access.Checker, who access.Who) access.Role {
		t.Helper()
		_, why := c.Can(ctx, who, access.TightenSettings, org)
		return why.Role
	}
	before := now.Add(-30 * time.Minute)
	if got := role(check, signedIn(before)); got != access.Admin {
		t.Fatalf("before any stop: role %v, want admin from the group", got)
	}

	stop := now.Add(-10 * time.Minute)
	if err := db.StopGrants(ctx, store.GrantStop{Level: levels.Org, LevelID: orgKey, Account: u.AccountID, By: store.Who{ID: "1", Login: "owner"}, At: stop}); err != nil {
		t.Fatal(err)
	}
	if got := role(check, signedIn(before)); got != access.Viewer {
		t.Errorf("sign-in before the stop: role %v, want viewer (the direct grant only)", got)
	}
	if got := role(check, signedIn(stop)); got != access.Viewer {
		t.Errorf("sign-in at the stop's time: role %v, want viewer", got)
	}
	if got := role(check, signedIn(stop.Add(time.Minute))); got != access.Admin {
		t.Errorf("sign-in after the stop: role %v, want admin again", got)
	}
	// Another person's stop isn't theirs: their group grant counts.
	other := &auth.User{Login: "bo", ID: 43, AccountID: 8}
	oc := grantChecker(db, other, nil)
	oc.Grants, oc.Now = check.Grants, check.Now
	ow := other.Who()
	ow.Session = signedIn(before).Session
	if got := role(oc, ow); got != access.Admin {
		t.Errorf("someone not stopped: role %v, want admin", got)
	}

	down := grantChecker(brokenStops{PeopleStore: db}, u, nil)
	down.Grants, down.Now = check.Grants, check.Now
	if ok, why := down.Shown(ctx, signedIn(stop.Add(time.Minute)), access.TightenSettings, org); ok || why.Role != access.Viewer {
		t.Errorf("stops can't be read: ok %v, role %v; want no group role", ok, why.Role)
	}
}

// grantChecker gives the access check the person's stops, so the running
// server never counts a group grant without asking for them.
func TestGrantCheckerHasStops(t *testing.T) {
	t.Parallel()
	c := grantChecker(nil, &auth.User{ID: 1, AccountID: 2}, nil)
	if c.Stops == nil || c.Grants == nil {
		t.Fatalf("grantChecker: grants %v, stops %v", c.Grants, c.Stops)
	}
}
