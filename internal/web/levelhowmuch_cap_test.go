package web

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// askedProvider fails the test if the page asks the provider anything:
// only pressing the button may.
type askedProvider struct {
	plans.Provider
	asked *atomic.Int32
}

func (p askedProvider) Checkout(ctx context.Context, org, plan string) (string, error) {
	p.asked.Add(1)
	return p.Provider.Checkout(ctx, org, plan)
}

func (p askedProvider) Portal(ctx context.Context, org string) (string, error) {
	p.asked.Add(1)
	return p.Provider.Portal(ctx, org)
}

func capServer(c orglimits.CapState, withProvider bool, asked *atomic.Int32) *Server {
	s := &Server{
		Now:         func() time.Time { return capLineNow },
		OrgCapState: func(context.Context, string, time.Time) orglimits.CapState { return c },
	}
	if withProvider {
		s.Plans = Plans{Provider: askedProvider{Provider: planstest.NewFake("whsec"), asked: asked}, Store: noPlans{}}
	}
	return s
}

func TestHowMuchCapNoCapShowsNothing(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	s := capServer(orglimits.CapState{}, true, &asked)
	if got := s.howMuchCapRows(context.Background(), "acme", "acme/app", true); got != nil {
		t.Fatalf("no cap: %+v; want no row", got)
	}
	s.OrgCapState = nil
	if got := s.howMuchCapRows(context.Background(), "acme", "acme/app", true); got != nil {
		t.Fatalf("no cap reader: %+v; want no row", got)
	}
}

func TestHowMuchCapNoProviderNoButton(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	s := capServer(orglimits.CapState{Org: "acme", Used: 240, Cap: 300, Near: true, MonthEnd: capLineEnd}, false, &asked)
	rows := s.howMuchCapRows(context.Background(), "acme", "acme/app", true)
	if len(rows) != 1 || rows[0].Action != nil || rows[0].Fold != nil {
		t.Fatalf("rows %+v; want one row with no button", rows)
	}
	if want := "240 of 300 merged agent pull requests this month · resets 1 Feb"; rows[0].Line != want {
		t.Fatalf("line %q, want %q", rows[0].Line, want)
	}
}

func TestHowMuchCapButtonForAdminsOnly(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	c := orglimits.CapState{Org: "acme", Used: 240, Cap: 300, Near: true, MonthEnd: capLineEnd}
	s := capServer(c, true, &asked)
	admin := s.howMuchCapRows(context.Background(), "acme", "acme/app", true)
	if len(admin) != 1 || admin[0].Action == nil || admin[0].Action.Href == "" {
		t.Fatalf("admin rows %+v; want the provider's action", admin)
	}
	other := s.howMuchCapRows(context.Background(), "acme", "acme/app", false)
	if len(other) != 1 || other[0].Action != nil || other[0].Fold != nil || other[0].Line == "" {
		t.Fatalf("non-admin rows %+v; want the numbers and no button", other)
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the page asked the provider %d times; only pressing the button may", n)
	}
}

func TestHowMuchCapUnreadFailsClosed(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	s := capServer(orglimits.CapState{Org: "acme", Cap: 1, Unread: true, Slowed: true, MonthEnd: capLineEnd}, false, &asked)
	rows := s.howMuchCapRows(context.Background(), "acme", "", true)
	if len(rows) != 1 || rows[0].Line != unreadLine {
		t.Fatalf("rows %+v; want the unread line, never 0 of N", rows)
	}
}

// The tab shows the cap from saved counts: admins get the provider's
// button, a member the numbers only, and no cap shows nothing.
func TestOrgHowMuchCapOnPage(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	o := newLevelPageSite(t)
	c := orglimits.CapState{Org: "acme", Used: 240, Cap: 300, Near: true, MonthEnd: capLineEnd}
	o.app.Now = func() time.Time { return capLineNow }
	o.app.OrgCapState = func(context.Context, string, time.Time) orglimits.CapState { return c }
	o.app.Plans = Plans{Provider: askedProvider{Provider: planstest.NewFake("whsec"), asked: &asked}, Store: noPlans{}}
	_, page := o.get("/w/acme/settings?open=plan")
	wantIn(t, "admin", page, "Merged this month", "240 of 300 merged agent pull requests used this month on Free", `href="/plans/upgrade?`, "Upgrade")
	m := newLevelPageSite(t)
	m.app.Now, m.app.OrgCapState, m.app.Plans = o.app.Now, o.app.OrgCapState, o.app.Plans
	m.role(acmeMember, http.StatusOK)
	_, page = m.get("/w/acme/settings?open=plan")
	wantIn(t, "member", page, "Merged this month", "240 of 300")
	wantNotIn(t, "member", page, "/plans/upgrade", "Upgrade")
	c = orglimits.CapState{}
	_, page = o.get("/w/acme/settings?open=plan")
	wantNotIn(t, "no cap", page, "Merged this month", "merged agent pull requests")
	if n := asked.Load(); n != 0 {
		t.Fatalf("the page asked the provider %d times", n)
	}
}
