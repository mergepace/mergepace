package plans_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

// leaky is a provider the kit must fail: its checkout is plain http, and
// its refusal repeats the request's signature.
type leaky struct{ *planstest.Fake }

func (leaky) Checkout(context.Context, string, string) (string, error) {
	return "http://plans.example/checkout", nil
}

func (l leaky) Verify(r *http.Request) (plans.Change, error) {
	c, err := l.Fake.Verify(r)
	if err != nil {
		return c, fmt.Errorf("%w (signature %s)", err, r.Header.Get("X-Signature"))
	}
	return c, nil
}

func TestKitRefusesLeakyProvider(t *testing.T) {
	t.Parallel()
	got := strings.Join(planstest.Problems(leaky{planstest.NewFake("whsec")}), "\n")
	for _, want := range []string{"Checkout = \"http://", "repeats a header"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems %q; want one with %q", got, want)
		}
	}
	if p := planstest.Problems(planstest.NewFake("whsec")); len(p) != 0 {
		t.Errorf("the fake has problems: %q", p)
	}
}
