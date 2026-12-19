package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

func TestPlanOfNone(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	_, ok, err := db.PlanOf(context.Background(), "acme")
	if err != nil || ok {
		t.Fatalf("PlanOf with no row = ok %v, err %v; want false, nil", ok, err)
	}
}

func TestApplyPlanChangeReplay(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	c := plans.Change{EventID: "evt_1", Org: "Acme", Plan: plans.Plan{Name: "Pro", MergesPerMonth: 3000, CreditCents: 500}, At: at}
	applied, err := db.ApplyPlanChange(ctx, c)
	if err != nil || !applied {
		t.Fatalf("first apply = %v, %v; want true, nil", applied, err)
	}
	c.Plan = plans.Plan{Name: "Team"}
	applied, err = db.ApplyPlanChange(ctx, c)
	if err != nil || applied {
		t.Fatalf("replayed apply = %v, %v; want false, nil", applied, err)
	}
	p, ok, err := db.PlanOf(ctx, "acme")
	if err != nil || !ok || p.Name != "Pro" || p.MergesPerMonth != 3000 || p.CreditCents != 500 {
		t.Fatalf("PlanOf = %+v, %v, %v; want the first change's Pro plan", p, ok, err)
	}
}

func TestApplyPlanChangeOlderIgnored(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "b", Org: "acme", Plan: plans.Plan{Name: "Team"}, At: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "a", Org: "acme", Plan: plans.Plan{Name: "Free", MergesPerMonth: 300}, At: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	p, _, _ := db.PlanOf(ctx, "acme")
	if p.Name != "Team" {
		t.Fatalf("an older event out of order changed the plan to %q; want Team kept", p.Name)
	}
}
