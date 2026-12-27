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
	st, page := get(t, c, site.URL+"/settings?open=signin")
	if st != http.StatusOK || !strings.Contains(page, `id="plan-title"`) || !strings.Contains(page, "41 of 50") || !strings.Contains(page, "/plans/upgrade?repo=acme%2Fapp") {
		t.Fatalf("settings with plans: %d\n%s", st, page)
	}
	plain, _ := signinServer(t)
	c2, _ := signIn(t, plain, "good")
	if _, page := get(t, c2, plain.URL+"/settings?open=signin"); strings.Contains(page, `id="plan-title"`) {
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

// workspacePlans is a plan store whose accounts share one workspace's
// plan: each account's standing is given.
type workspacePlans struct {
	PlansStore
	by map[string]plans.Standing
}

func (w workspacePlans) PlanOf(_ context.Context, org string) (plans.Plan, bool, error) {
	s := w.by[org]
	return s.Plan, s.Has, nil
}

func (w workspacePlans) PlanStanding(_ context.Context, org string) (plans.Standing, error) {
	return w.by[org], nil
}

// oneWorkspace is acme, beta and gamma in one workspace using acme's paid
// Pro: beta has no plan of its own, gamma pays for Team too.
func oneWorkspace() workspacePlans {
	pro := plans.Plan{Name: "Pro", MergesPerMonth: 50, Paid: true}
	team := plans.Plan{Name: "Team", Paid: true}
	return workspacePlans{by: map[string]plans.Standing{
		"acme":  {Plan: pro, Has: true, From: "acme", Own: pro, OwnHas: true, AlsoPaid: []string{"gamma"}},
		"beta":  {Plan: pro, Has: true, From: "acme"},
		"gamma": {Plan: pro, Has: true, From: "acme", Own: team, OwnHas: true, AlsoPaid: []string{"gamma"}},
	}}
}

// One plan per workspace (#804): every account's row shows the plan in
// use; one paid through another account has no button (a checkout would
// pay twice); when two accounts pay, both rows say so and which one to
// cancel.
func TestSettingsPlanWorkspace(t *testing.T) {
	t.Parallel()
	s := planRowsServer(nil, "")
	s.Plans.Store = oneWorkspace()
	rows := s.planRowsFor(context.Background(), []string{"acme/app", "beta/web", "gamma/api"})
	if len(rows) != 3 {
		t.Fatalf("rows %+v; want acme, beta and gamma", rows)
	}
	for _, r := range rows {
		if !strings.Contains(r.Text, "41 of 50") || !strings.Contains(r.Text, "on Pro") {
			t.Errorf("%s: %q; want the workspace's Pro and count", r.Org, r.Text)
		}
	}
	acme, beta, gamma := rows[0], rows[1], rows[2]
	if acme.Button != "Manage plan" || acme.Note == nil || !strings.Contains(acme.Note.Text, "gamma also pays") {
		t.Errorf("acme %+v; want Manage plan and that gamma pays too", acme)
	}
	if beta.Link != "" || len(beta.Choices) != 0 || beta.Note != nil || !strings.Contains(beta.Text, "Paid through acme") {
		t.Errorf("beta %+v; want no button, paid through acme", beta)
	}
	if gamma.Button != "Manage plan" || gamma.Link != "/plans/upgrade?repo=gamma%2Fapi" || gamma.Note == nil ||
		!strings.Contains(gamma.Note.Text, "uses acme's Pro") || !strings.Contains(gamma.Note.Text, "Cancel it") {
		t.Errorf("gamma %+v; want Manage plan and to cancel its own plan", gamma)
	}
	if ui := planUIRows(rows); ui[2].Note == nil {
		t.Error("the paying-twice notice isn't drawn")
	}
}
