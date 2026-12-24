package orglimits

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/plans"
)

// Each answer of Includes, for both features: no provider, `unlimited`,
// included, not included, no saved plan, plan can't be read.
func TestIncludes(t *testing.T) {
	t.Parallel()
	l := From(config.OrgLimits{Orgs: map[string]config.OrgCaps{"home": {MergesUnlimited: true}}})
	saved := map[string]plans.Plan{
		"both":    {Name: "Big", CompanySignIn: true, AuditLog: true},
		"neither": {Name: "Small", MergesPerMonth: 300},
		"signin":  {CompanySignIn: true},
		"audit":   {AuditLog: true},
	}
	asked := 0
	src := func(_ context.Context, org string) (plans.Plan, bool, error) {
		asked++
		if org == "broken" {
			return plans.Plan{}, false, errors.New("database down")
		}
		p, ok := saved[strings.ToLower(org)]
		return p, ok, nil
	}
	ctx := context.Background()
	for _, f := range []plans.Feature{plans.CompanySignIn, plans.AuditLog} {
		own := map[plans.Feature]string{plans.CompanySignIn: "signin", plans.AuditLog: "audit"}[f]
		other := map[plans.Feature]string{plans.CompanySignIn: "audit", plans.AuditLog: "signin"}[f]
		for _, c := range []struct {
			what, org string
			src       PlanSource
			want      Inclusion
		}{
			{"no provider", "neither", nil, Included},
			{"no provider, no plan", "nobody", nil, Included},
			{"unlimited", "home", src, Included},
			{"unlimited, any case", "Home", src, Included},
			{"included", "both", src, Included},
			{"included alone", own, src, Included},
			{"not included", "neither", src, NotIncluded},
			{"only the other one", other, src, NotIncluded},
			{"no saved plan", "nobody", src, NotIncluded},
			{"can't be read", "broken", src, Unread},
		} {
			if got := l.Includes(ctx, c.org, f, c.src); got != c.want {
				t.Errorf("%s: Includes(%s, %s) = %v; want %v", f, c.what, c.org, got, c.want)
			}
		}
	}
	// Unlimited answers without reading the plan.
	asked = 0
	if l.Includes(ctx, "home", plans.AuditLog, src); asked != 0 {
		t.Errorf("an unlimited organization's plan was read %d times", asked)
	}
	if Inclusion(0) != Unread {
		t.Error("the zero Inclusion must refuse (Unread)")
	}
}

// The words say what is missing and who can change the plan, or to try
// again, and name no plan.
func TestMissingText(t *testing.T) {
	t.Parallel()
	if s := MissingText("acme", plans.AuditLog, Included); s != "" {
		t.Errorf("Included = %q; want nothing", s)
	}
	no := MissingText("acme", plans.CompanySignIn, NotIncluded)
	if !strings.Contains(no, "acme's plan doesn't include company sign-in") || !strings.Contains(no, "An admin of acme") || !strings.Contains(no, "Settings › Plan") {
		t.Errorf("NotIncluded = %q", no)
	}
	unread := MissingText("acme", plans.AuditLog, Unread)
	if !strings.Contains(unread, "Try again in a minute") || !strings.Contains(unread, "the audit log download") {
		t.Errorf("Unread = %q", unread)
	}
}
