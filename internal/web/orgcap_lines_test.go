package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

var capLineNow = time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
var capLineEnd = time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)

func TestUsageLineNoCap(t *testing.T) {
	t.Parallel()
	if got := capLine(orglimits.CapState{}); got != "" {
		t.Fatalf("no cap: %q; want no line", got)
	}
}

func TestUsageLineNear(t *testing.T) {
	t.Parallel()
	got := capLine(orglimits.CapState{Org: "acme", Used: 240, Cap: 300, Near: true, MonthEnd: capLineEnd})
	if want := "240 of 300 merged agent pull requests this month · resets 1 Feb"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestUsageLineSlowed(t *testing.T) {
	t.Parallel()
	got := capLine(orglimits.CapState{Org: "acme", Used: 3200, Cap: 3000, Near: true, Slowed: true, GraceUntil: capLineNow.AddDate(0, 0, -1), MonthEnd: capLineEnd})
	if want := "3,200 of 3,000 merged agent pull requests this month · resets 1 Feb · slower until 1 Feb"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNeedsYouAt80Once(t *testing.T) {
	t.Parallel()
	if got := capNeeds(orglimits.CapState{Org: "acme", Used: 100, Cap: 300, MonthEnd: capLineEnd}, ""); len(got) != 0 {
		t.Fatalf("under 80%%: %+v", got)
	}
	got := capNeeds(orglimits.CapState{Org: "acme", Used: 250, Cap: 300, Near: true, MonthEnd: capLineEnd}, "/plans/upgrade?repo=acme%2Fapp")
	want := "acme has used 250 of 300 merged agent pull requests this month. Nothing changes until 300; after that you get 7 days at full pace."
	if len(got) != 1 || got[0].Text != want || got[0].Link != "/plans/upgrade?repo=acme%2Fapp" || got[0].red {
		t.Fatalf("at 80%%: %+v; want one item %q", got, want)
	}
	grace := capNeeds(orglimits.CapState{Org: "acme", Used: 300, Cap: 300, Near: true, GraceUntil: time.Date(2027, 1, 27, 12, 0, 0, 0, time.UTC), MonthEnd: capLineEnd}, "/plans/upgrade?repo=acme%2Fapp")
	want = "acme reached 300 merged agent pull requests. Full pace until 27 Jan, then Low (2 agents at once) until 1 Feb or an upgrade. Merges never stop."
	if len(grace) != 1 || grace[0].Text != want {
		t.Fatalf("in the grace: %+v; want %q", grace, want)
	}
}

func TestNeedsYouNoProviderNoUpgrade(t *testing.T) {
	t.Parallel()
	got := capNeeds(orglimits.CapState{Org: "acme", Used: 250, Cap: 300, Near: true, MonthEnd: capLineEnd}, "")
	if len(got) != 1 || got[0].Link != "" {
		t.Fatalf("no provider: %+v; want the item with no Upgrade link", got)
	}
	s := &Server{}
	if l := s.upgradeLink("acme/app"); l != "" {
		t.Fatalf("no provider: upgrade link %q", l)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil)
	s.planUpgrade(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("no provider: status %d, want 404", w.Code)
	}
}

func TestPlanUpgradeRedirects(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noPlans{}}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	if l := s.upgradeLink("acme/app"); l != "/plans/upgrade?repo=acme%2Fapp" {
		t.Fatalf("upgrade link %q", l)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil)
	s.planUpgrade(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://plans.example/checkout?org=-id:github.com:7&plan=" {
		t.Fatalf("status %d to %q", w.Code, w.Header().Get("Location"))
	}
}

// With no repository the address opens Settings › Plan, never a bare 404.
func TestPlanUpgradeWithoutRepository(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noPlans{}}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings#plan" {
		t.Fatalf("status %d to %q, want Settings › Plan", w.Code, w.Header().Get("Location"))
	}
}

// Without a plan provider and without a repository the address still opens
// Settings › Plan, never a bare 404.
func TestPlanUpgradeWithoutRepositoryOrProvider(t *testing.T) {
	t.Parallel()
	s := &Server{}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings#plan" {
		t.Fatalf("status %d to %q, want Settings › Plan", w.Code, w.Header().Get("Location"))
	}
}

type noPlans struct{ PlansStore }

func (noPlans) PlanOf(context.Context, string) (plans.Plan, bool, error) {
	return plans.Plan{}, false, nil
}

var _ = context.Background

// All repositories reads each organization's standing once: a line and an
// item from 80% on, nothing under it.
func TestOrgCapLinesOnPage(t *testing.T) {
	t.Parallel()
	s := &Server{Now: func() time.Time { return capLineNow }, OrgCapState: func(_ context.Context, org string, _ time.Time) orglimits.CapState {
		if org == "acme" {
			return orglimits.CapState{Org: "acme", Used: 250, Cap: 300, Near: true, MonthEnd: capLineEnd}
		}
		return orglimits.CapState{Org: org, Used: 3, Cap: 300, MonthEnd: capLineEnd}
	}}
	limits, needs := s.orgCapLines(context.Background(), []string{"acme", "quiet"}, map[string]string{"acme": "acme/app"}, nil)
	if len(limits["acme"]) != 1 || len(limits["quiet"]) != 0 || len(needs) != 1 {
		t.Fatalf("limits %v, needs %+v; want one line and one item, for acme only", limits, needs)
	}
	if needs[0].Link != "/w/acme/settings?open=plan" {
		t.Fatalf("item leads to %q; want the Plan panel", needs[0].Link)
	}
	d := s.orgPageOf(nil, nil, orgReads{capNeeds: needs})
	if len(d.NeedsYou) != 1 || d.NeedsYou[0].Text != needs[0].Text {
		t.Fatalf("page Needs you %+v; want the cap item", d.NeedsYou)
	}
}

// Upgrade passes the plan the person picked to the provider.
func TestPlanUpgradePassesPlan(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noPlans{}}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app&plan=team_yearly", nil)
	s.planUpgrade(w, r)
	if got := w.Header().Get("Location"); got != "https://plans.example/checkout?org=-id:github.com:7&plan=team_yearly" {
		t.Fatalf("to %q", got)
	}
}

func yesAdmin(*http.Request, string) bool { return true }

// ownedRepo is any repository, its owner's ID 7 on the code host.
func ownedRepo(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
	return store.Repository{Host: "github.com", OwnerID: "7", RepoID: "70", Name: repo}, nil
}

// The provider is given the owner's ID, never its name; when the ID can't
// be read nothing opens.
func TestPlanUpgradeOwnerUnknown(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noPlans{}}, planAdmin: yesAdmin,
		levelsRepoOf: func(context.Context, string, repoIDRead) (store.Repository, error) {
			return store.Repository{}, context.DeadlineExceeded
		}}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil))
	if w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
		t.Fatalf("status %d to %q; want 502 and no redirect", w.Code, w.Header().Get("Location"))
	}
}

// Only an admin of the repository's owner may start paying for it.
func TestPlanUpgradeAdminsOnly(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: noPlans{}},
		planAdmin: func(*http.Request, string) bool { return false }}
	w := httptest.NewRecorder()
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=acme/app", nil))
	if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" {
		t.Fatalf("not an admin: status %d to %q; want 403", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	s.planAdmin = yesAdmin
	s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo=nonsense", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("no repository named: status %d, want 404", w.Code)
	}
}

// One plan per workspace (#804): an account whose workspace's plan is
// paid through another account starts no checkout (it would pay twice);
// one that pays for its own unused plan opens its own portal to cancel it.
func TestPlanUpgradeWorkspace(t *testing.T) {
	t.Parallel()
	s := &Server{Plans: Plans{Provider: planstest.NewFake("whsec"), Store: oneWorkspace()}, planAdmin: yesAdmin, levelsRepoOf: ownedRepo}
	for _, c := range []struct {
		repo string
		code int
		to   string
	}{
		{"beta/web", http.StatusConflict, ""},
		{"gamma/api", http.StatusSeeOther, "https://plans.example/portal?org=-id:github.com:7"},
		{"acme/app", http.StatusSeeOther, "https://plans.example/portal?org=-id:github.com:7"},
	} {
		w := httptest.NewRecorder()
		s.planUpgrade(w, httptest.NewRequest(http.MethodGet, "/plans/upgrade?repo="+c.repo, nil))
		if w.Code != c.code || w.Header().Get("Location") != c.to {
			t.Errorf("%s: status %d to %q; want %d to %q", c.repo, w.Code, w.Header().Get("Location"), c.code, c.to)
		}
	}
}
