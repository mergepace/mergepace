package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/model"
)

type creditPlans struct {
	plan plans.Plan
	has  bool
}

func (c creditPlans) ApplyPlanChange(context.Context, plans.Change) (bool, error) { return false, nil }
func (c creditPlans) PlanOf(context.Context, string) (plans.Plan, bool, error) {
	return c.plan, c.has, nil
}

type spendLog struct{ cents map[string]int64 }

func (s *spendLog) AddModelSpend(_ context.Context, org string, _ time.Time, cents int64) error {
	if s.cents == nil {
		s.cents = map[string]int64{}
	}
	s.cents[org] += cents
	return nil
}

func (s *spendLog) ModelSpend(_ context.Context, org string, _ time.Time) (int64, error) {
	return s.cents[org], nil
}

func creditServer(p plans.Plan, has bool, spent int64) (*Server, *spendLog) {
	log := &spendLog{cents: map[string]int64{"acme": spent}}
	s := &Server{Now: func() time.Time { return capLineNow }}
	s.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: creditPlans{p, has}}
	s.Recovery.Hosted = &ServerModel{InPerMTok: 300, OutPerMTok: 1500, Spend: log}
	return s, log
}

func TestHelperUnderCredit(t *testing.T) {
	t.Parallel()
	s, _ := creditServer(plans.Plan{Name: "Pro", CreditCents: 500}, true, 499)
	if ok, why := s.hostedCreditLeft(context.Background(), "acme/app"); !ok || why != "" {
		t.Fatalf("499 of 500 cents: %v %q; want the hosted model", ok, why)
	}
}

func TestHelperOverCreditNoKeyRules(t *testing.T) {
	t.Parallel()
	s, _ := creditServer(plans.Plan{Name: "Pro", CreditCents: 500}, true, 500)
	ok, why := s.hostedCreditLeft(context.Background(), "acme/app")
	if ok || why != "this month's hosted model use is used up; add your own model key on Rules to keep a model helping" {
		t.Fatalf("500 of 500 cents: %v %q; want rules only", ok, why)
	}
}

func TestFreeNoKeyRules(t *testing.T) {
	t.Parallel()
	s, _ := creditServer(plans.Plan{}, false, 0)
	if ok, _ := s.hostedCreditLeft(context.Background(), "acme/app"); ok {
		t.Fatal("no saved plan (Free) with a provider: hosted model used; want rules only")
	}
}

func TestNoProviderNoMetering(t *testing.T) {
	t.Parallel()
	s := &Server{Now: func() time.Time { return capLineNow }}
	s.Recovery.Hosted = &ServerModel{}
	if ok, why := s.hostedCreditLeft(context.Background(), "acme/app"); !ok || why != "" {
		t.Fatalf("no plan provider: %v %q; want today's behaviour", ok, why)
	}
}

type usageModel struct{ model.Model }

func (usageModel) Ask(context.Context, model.Config, string, string) (model.Answer, error) {
	return model.Answer{Text: "{}", Usage: model.Usage{In: 2_000_000, Out: 1_000_000}}, nil
}

func TestHostedAskAddsSpend(t *testing.T) {
	t.Parallel()
	log := &spendLog{}
	m := &ServerModel{Model: usageModel{}, InPerMTok: 300, OutPerMTok: 1500, Spend: log, Now: func() time.Time { return capLineNow }}
	if _, err := m.Ask(context.Background(), "Acme/app", "", "s", "u"); err != nil {
		t.Fatal(err)
	}
	if log.cents["acme"] != 2100 {
		t.Fatalf("spend %v; want 2100 cents for acme", log.cents)
	}
}

// An organization the server file makes unlimited keeps the hosted model
// with no plan saved.
func TestUnlimitedOrgKeepsHostedModel(t *testing.T) {
	t.Parallel()
	s, _ := creditServer(plans.Plan{}, false, 100000)
	l := orglimits.From(config.OrgLimits{Orgs: map[string]config.OrgCaps{"acme": {MergesUnlimited: true}}})
	s.limits().caps = &l
	if ok, why := s.hostedCreditLeft(context.Background(), "acme/app"); !ok {
		t.Fatalf("unlimited org: %v %q; want the hosted model", ok, why)
	}
}
