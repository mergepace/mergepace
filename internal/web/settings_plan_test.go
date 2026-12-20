package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// orgPlans is a plan store with one plan per organization.
type orgPlans struct {
	PlansStore
	by  map[string]plans.Plan
	bad string
}

func (o orgPlans) PlanOf(_ context.Context, org string) (plans.Plan, bool, error) {
	if org == o.bad {
		return plans.Plan{}, false, context.DeadlineExceeded
	}
	p, ok := o.by[org]
	return p, ok, nil
}

func planRowsServer(by map[string]plans.Plan, bad string) *Server {
	return &Server{
		Now:   func() time.Time { return capLineNow },
		Plans: Plans{Provider: planstest.NewFake("whsec"), Store: orgPlans{by: by, bad: bad}},
		OrgCapState: func(_ context.Context, org string, _ time.Time) orglimits.CapState {
			c := orglimits.CapState{Org: org, Used: 41, Cap: 50, MonthEnd: capLineEnd}
			if org == "big" {
				c.Cap = 0
			}
			return c
		},
	}
}

// Settings › Plan has one row per organization, sorted, each once, with
// how much of its cap it used this month on which plan and Upgrade.
func TestSettingsPlanRows(t *testing.T) {
	t.Parallel()
	s := planRowsServer(map[string]plans.Plan{"zeta": {Name: "Pro", MergesPerMonth: 50, Paid: true}}, "")
	rows := s.planRowsFor(context.Background(), []string{"zeta/one", "acme/app", "acme/web"})
	if len(rows) != 2 || rows[0].Org != "acme" || rows[1].Org != "zeta" {
		t.Fatalf("rows %+v; want acme then zeta, once each", rows)
	}
	free := rows[0]
	if !strings.Contains(free.Text, "41 of 50") || !strings.Contains(free.Text, "Free") || free.Button != "Upgrade" || free.Link != "/plans/upgrade?repo=acme%2Fapp" {
		t.Fatalf("free row %+v; want 41 of 50 on Free with Upgrade", free)
	}
	if paid := rows[1]; paid.Button != "Manage plan" || !strings.Contains(paid.Text, "Pro") {
		t.Fatalf("paid row %+v; want Manage plan on Pro", paid)
	}
}

// A plan with no cap says so; a plan that can't be read says so and
// offers no button (it might be a paying one).
func TestSettingsPlanNoCapAndUnread(t *testing.T) {
	t.Parallel()
	s := planRowsServer(map[string]plans.Plan{"big": {Name: "Team", Paid: true}}, "lost")
	rows := s.planRowsFor(context.Background(), []string{"big/a", "lost/b"})
	if len(rows) != 2 || !strings.Contains(rows[0].Text, "No monthly cap") {
		t.Fatalf("rows %+v; want big with no monthly cap", rows)
	}
	if lost := rows[1]; !strings.Contains(lost.Text, "couldn't read") || lost.Link != "" {
		t.Fatalf("unread row %+v; want that it couldn't be read, no button", lost)
	}
}

// Without a plan provider, Settings shows no Plan section.
func TestSettingsPlanNeedsProvider(t *testing.T) {
	t.Parallel()
	s := &Server{}
	if rows := s.planRowsFor(context.Background(), []string{"acme/app"}); rows != nil {
		t.Fatalf("rows %+v; want none without a provider", rows)
	}
}

// The Settings page shows the Plan section, with Upgrade, on a server that
// sells plans, and none without one.
func TestSettingsPagePlanSection(t *testing.T) {
	t.Parallel()
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, _ *auth.Sessions) {
		p := planRowsServer(nil, "")
		app.Plans, app.OrgCapState = p.Plans, p.OrgCapState
		app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	})
	c, _ := signIn(t, site, "good")
	st, page := get(t, c, site.URL+"/account")
	if st != http.StatusOK || !strings.Contains(page, `id="plan-title"`) || !strings.Contains(page, "41 of 50") || !strings.Contains(page, "/plans/upgrade?repo=acme%2Fapp") {
		t.Fatalf("settings with plans: %d\n%s", st, page)
	}
	plain, _ := signinServer(t)
	c2, _ := signIn(t, plain, "good")
	if _, page := get(t, c2, plain.URL+"/account"); strings.Contains(page, `id="plan-title"`) {
		t.Fatal("Plan section shown on a server that sells no plans")
	}
}

// choosingProvider is a provider that lists its plans.
type choosingProvider struct{ *planstest.Fake }

func (choosingProvider) Choices() []plans.Choice {
	return []plans.Choice{{Key: "pro", Label: "Pro monthly"}, {Key: "team_yearly", Label: "Team yearly"},
		{Key: "long", Label: strings.Repeat("x", 61)}, {Key: "odd", Label: "Team\nyearly"}, {Key: "hidden", Label: "Te\u202eam"}}
}

// With a provider that lists its plans, an organization that doesn't pay
// gets one button, the first plan, with the others folded under "Other
// plans"; one that pays only manages its plan (a second checkout would be
// a second subscription). A label that isn't one short plain line isn't
// offered.
func TestSettingsPlanOffersEachPlan(t *testing.T) {
	t.Parallel()
	s := planRowsServer(map[string]plans.Plan{"zeta": {Name: "Pro", MergesPerMonth: 50, Paid: true}}, "")
	s.Plans.Provider = choosingProvider{planstest.NewFake("whsec")}
	rows := s.planRowsFor(context.Background(), []string{"acme/app", "zeta/one"})
	free := rows[0]
	if len(free.Choices) != 2 || free.Choices[1].Label != "Team yearly" || free.Choices[1].Link != "/plans/upgrade?plan=team_yearly&repo=acme%2Fapp" || free.Link != "" {
		t.Fatalf("free row %+v; want a button per plan and no plain Upgrade", free)
	}
	if paid := rows[1]; len(paid.Choices) != 0 || paid.Button != "Manage plan" {
		t.Fatalf("paid row %+v; want only Manage plan", paid)
	}
	ui := planUIRows(rows)
	if ui[0].Action == nil || ui[0].Action.Label != "Pro monthly" || len(ui[0].Also) != 0 || ui[0].Fold == nil ||
		ui[0].Fold.Summary != "Other plans" || !strings.Contains(string(ui[0].Fold.Extra), "Team yearly") ||
		!strings.Contains(string(ui[0].Fold.Extra), "plan=team_yearly&amp;repo=acme%2Fapp") {
		t.Fatalf("free ui row %+v; want one button, the first plan, and the rest folded under Other plans", ui[0])
	}
}
