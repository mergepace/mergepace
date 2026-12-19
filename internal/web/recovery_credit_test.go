package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
)

type checkPlans struct {
	plan plans.Plan
	has  bool
	err  error
}

func (c checkPlans) ApplyPlanChange(context.Context, plans.Change) (bool, error) { return false, nil }
func (c checkPlans) PlanOf(context.Context, string) (plans.Plan, bool, error) {
	return c.plan, c.has, c.err
}

func checksServer(p plans.Plan, has bool) *Server {
	s := &Server{Now: func() time.Time { return capLineNow }}
	s.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: p, has: has}}
	return s
}

// With a plan provider, the hosted model's checks a month are the plan's.
func TestHostedChecksFromPlan(t *testing.T) {
	t.Parallel()
	s := checksServer(plans.Plan{Name: "Pro", HostedChecks: 1000}, true)
	if n, why := s.hostedChecksAMonth(context.Background(), "acme/app", 300); n != 1000 || why != "" {
		t.Fatalf("Pro: %d %q; want 1000", n, why)
	}
}

// No saved plan (Free) or one with none: the hosted model isn't asked.
func TestFreeNoHostedChecks(t *testing.T) {
	t.Parallel()
	for _, s := range []*Server{checksServer(plans.Plan{}, false), checksServer(plans.Plan{Name: "Free"}, true)} {
		if n, why := s.hostedChecksAMonth(context.Background(), "acme/app", 300); n != 0 || why == "" {
			t.Fatalf("no checks in the plan: %d %q; want 0 and why", n, why)
		}
	}
	broken := &Server{Now: func() time.Time { return capLineNow }}
	broken.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{err: context.DeadlineExceeded}}
	if n, _ := broken.hostedChecksAMonth(context.Background(), "acme/app", 300); n != 0 {
		t.Fatalf("plan unread: %d; want 0 (fail closed)", n)
	}
}

// Without a plan provider (self-hosted), the server's setting decides.
func TestNoProviderServerChecks(t *testing.T) {
	t.Parallel()
	s := &Server{Now: func() time.Time { return capLineNow }}
	if n, why := s.hostedChecksAMonth(context.Background(), "acme/app", 300); n != 300 || why != "" {
		t.Fatalf("no provider: %d %q; want 300", n, why)
	}
}

// An organization the server file makes unlimited keeps the server's
// setting with no plan saved.
func TestUnlimitedOrgKeepsHostedModel(t *testing.T) {
	t.Parallel()
	s := checksServer(plans.Plan{}, false)
	l := orglimits.From(config.OrgLimits{Orgs: map[string]config.OrgCaps{"acme": {MergesUnlimited: true}}})
	s.limits().caps = &l
	if n, _ := s.hostedChecksAMonth(context.Background(), "acme/app", 300); n != 300 {
		t.Fatalf("unlimited org: %d; want the server's 300", n)
	}
}
