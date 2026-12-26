package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// An organization that already pays goes to the provider's portal, even
// with a plan named: a second checkout would make a second subscription
// before the first one's webhook has landed.
func TestPlanUpgradePayingGoesToPortal(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: plans.Plan{Name: "Pro", Paid: true}, has: true}}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	for _, q := range []string{"", "&plan=team_yearly"} {
		w := httptest.NewRecorder()
		s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app"+q, nil))
		if got := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(got, "portal") {
			t.Fatalf("paying org%s: status %d to %q; want the portal", q, w.Code, got)
		}
	}
}

// A plan that can't be read opens nothing: it might be a paying one.
func TestPlanUpgradeUnreadPlanRefuses(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{err: context.DeadlineExceeded}}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil))
	if w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
		t.Fatalf("plan unread: status %d to %q; want 502 and no redirect", w.Code, w.Header().Get("Location"))
	}
}

// A plan that can't be read says so, instead of "0 of 300".
func TestUsageLineUnread(t *testing.T) {
	t.Parallel()
	c := orglimits.CapState{Org: "acme", Cap: 300, Unread: true, Slowed: true, MonthEnd: capLineEnd}
	if got := capLine(c); got != "Mergepace couldn't read this workspace's plan or merge count just now: new work is held until it can" {
		t.Fatalf("unread line %q", got)
	}
	needs := capNeeds(c, "")
	if len(needs) != 1 || !strings.Contains(needs[0].Text, "couldn't read") || !needs[0].red {
		t.Fatalf("unread item %+v; want one red item saying so", needs)
	}
}

// A plan with no hosted checks says the plan doesn't include them, not
// that they are used up.
func TestFreePlanChecksWording(t *testing.T) {
	t.Parallel()
	_, why := checksServer(plans.Plan{Name: "Free"}, true).hostedChecksAMonth(context.Background(), "acme/app", 300)
	if !strings.Contains(why, "doesn't include") || strings.Contains(why, "left") {
		t.Fatalf("why %q; want that the plan doesn't include hosted checks", why)
	}
}

// A plan that can't be read says so for the hosted model too, instead of
// saying the plan doesn't include it.
func TestHostedChecksPlanUnread(t *testing.T) {
	t.Parallel()
	s := &Server{Now: func() time.Time { return capLineNow }}
	s.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{err: errors.New("db down")}}
	n, why := s.hostedChecksAMonth(context.Background(), "acme/app", 300)
	if n != 0 || !strings.Contains(why, "couldn't read") {
		t.Fatalf("unread: %d %q; want 0 and that the plan couldn't be read", n, why)
	}
}
