package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// An organization that already pays goes to the provider's portal, even
// with a plan named: a second checkout would make a second subscription
// before the first one's webhook has landed.
func TestPlanUpgradePayingGoesToPortal(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: plans.Plan{Name: "Pro", Paid: true}, has: true}}, planAdmin: yesAdmin}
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
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{err: context.DeadlineExceeded}}, planAdmin: yesAdmin}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil))
	if w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
		t.Fatalf("plan unread: status %d to %q; want 502 and no redirect", w.Code, w.Header().Get("Location"))
	}
}

// choosing is a provider that lists its plans.
type choosing struct{ *planstest.Fake }

func (choosing) Choices() []plans.Choice {
	return []plans.Choice{{Key: "pro_monthly", Label: "Pro, monthly"}, {Key: "team_yearly", Label: "Team, yearly"}}
}

// With no plan named and a provider that lists its plans, Upgrade lets the
// admin pick one: every plan and period can be bought from the app.
func TestPlanUpgradeOffersChoices(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: choosing{planstest.NewFake("whsec")}, Store: noSavedPlan{}}, planAdmin: yesAdmin}
	got := s.planChoices(context.Background(), "acme/app")
	if len(got) != 2 || got[1].Link != "/plans/upgrade?plan=team_yearly&repo=acme%2Fapp" || got[1].Label != "Team, yearly" {
		t.Fatalf("choices %+v; want both plans with their links", got)
	}
}

type noSavedPlan = noPlans

// The organization's How much tab always shows its plan with a link to
// change or manage it, not only from 80% of the cap.
func TestPlanCardAlwaysThere(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: plans.Plan{Name: "Team", Paid: true}, has: true}}}
	c := s.planCard(context.Background(), "acme", "acme/app")
	if c == nil || c.Name != "Team" || c.Link != "/plans/upgrade?repo=acme%2Fapp" || c.Button != "Manage plan" {
		t.Fatalf("paying org's card %+v; want Team with Manage plan", c)
	}
	free := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noSavedPlan{}}}
	if c := free.planCard(context.Background(), "acme", "acme/app"); c == nil || c.Name != "Free" || c.Button != "Upgrade" {
		t.Fatalf("org with no saved plan: %+v; want Free with Upgrade", c)
	}
	if c := (&Server{}).planCard(context.Background(), "acme", "acme/app"); c != nil {
		t.Fatalf("no provider: %+v; want no card", c)
	}
}

// A plan that can't be read says so, instead of "0 of 300".
func TestUsageLineUnread(t *testing.T) {
	t.Parallel()
	c := orglimits.CapState{Org: "acme", Cap: 300, Unread: true, Slowed: true, MonthEnd: capLineEnd}
	if got := capLine(c); got != "Mergepace couldn't read this organization's plan or merge count just now: new work is held until it can" {
		t.Fatalf("unread line %q", got)
	}
	needs := capNeeds(c, "")
	if len(needs) != 1 || !strings.Contains(needs[0].Text, "couldn't read") || !needs[0].red {
		t.Fatalf("unread item %+v; want one red item saying so", needs)
	}
}

// An organization's own lower setting for checks a month holds on a paid
// plan too; with no setting of its own, the plan's number is used.
func TestPlanChecksHonourOrgSetting(t *testing.T) {
	t.Parallel()
	if got := planChecks(1000, config.Config{}); got != 1000 {
		t.Fatalf("no setting: %d; want the plan's 1000", got)
	}
	var cfg config.Config
	cfg.Recovery.ChecksAMonth = 50
	if got := planChecks(1000, cfg); got != 50 {
		t.Fatalf("org set 50: %d; want 50", got)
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

// The Upgrade page lists every plan the provider sells, as links.
func TestPlanChoicesPage(t *testing.T) {
	t.Parallel()
	s, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.Plans = Plans{Provider: choosing{planstest.NewFake("whsec")}, Store: noPlans{}}
	s.planAdmin = yesAdmin
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "Team, yearly") || !strings.Contains(body, "plan=team_yearly") {
		t.Fatalf("status %d; want a page listing both plans:\n%s", w.Code, body)
	}
}
