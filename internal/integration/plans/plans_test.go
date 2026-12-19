package plans_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
)

func TestFakeProviderConforms(t *testing.T) {
	t.Parallel()
	planstest.Run(t, planstest.NewFake("whsec"))
}

func TestPlanCapped(t *testing.T) {
	t.Parallel()
	if (plans.Plan{MergesPerMonth: 0}).Capped() {
		t.Fatal("a plan with 0 merges a month is uncapped")
	}
	if !(plans.Plan{MergesPerMonth: 300}).Capped() {
		t.Fatal("a plan with 300 merges a month is capped")
	}
}
