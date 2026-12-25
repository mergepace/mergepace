package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/planpick"
)

// countingChooser is choosingProvider counting every checkout and portal
// it opens.
type countingChooser struct {
	choosingProvider
	opened *atomic.Int32
}

func (c countingChooser) Checkout(ctx context.Context, org, plan string) (string, error) {
	c.opened.Add(1)
	return c.choosingProvider.Checkout(ctx, org, plan)
}

func (c countingChooser) Portal(ctx context.Context, org string) (string, error) {
	c.opened.Add(1)
	return c.choosingProvider.Portal(ctx, org)
}

// pickedPlanSite is a site signing in with GitHub that sells plans
// through a provider listing its plans (or, with sells false, none), and
// the count of checkouts and portals it opened.
func pickedPlanSite(t *testing.T, sells bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	opened := &atomic.Int32{}
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, _ *auth.Sessions) {
		if !sells {
			return
		}
		p := planRowsServer(nil, "")
		app.Plans, app.OrgCapState = p.Plans, p.OrgCapState
		app.Plans.Provider = countingChooser{choosingProvider{planstest.NewFake("whsec")}, opened}
		app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	})
	return site, opened
}

// pickedCookie is the kept plan's cookie the response set, if any.
func pickedCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if strings.HasSuffix(c.Name, "mp_plan") {
			return c
		}
	}
	return nil
}

// A plan the provider offers, named on the website's link, is named on
// the Sign in page with its own label, kept for an hour, and sign-in goes
// on to Settings › Plan. A key it doesn't offer, or one whose label it
// can't show, is ignored and never shown.
func TestSignInNamesOfferedPlan(t *testing.T) {
	t.Parallel()
	site, opened := pickedPlanSite(t, true)
	c := noFollowT(t)
	resp, err := c.Get(site.URL + "/login?plan=team_yearly")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	ck := pickedCookie(resp)
	if ck == nil || ck.MaxAge != 3600 || !ck.HttpOnly {
		t.Fatalf("cookie %+v; want the plan kept for an hour", ck)
	}
	_, page := get(t, c, site.URL+"/login?plan=team_yearly")
	for _, want := range []string{"You picked Team yearly.", "nothing is charged until you confirm it on Settings › Plan",
		"/login/github?next=" + url.QueryEscape(planpick.Next)} {
		if !strings.Contains(page, want) {
			t.Errorf("the Sign in page lacks %q:\n%s", want, page)
		}
	}
	for _, key := range []string{"gold<b>", "hidden", "odd", strings.Repeat("p", 101)} {
		resp, err := c.Get(site.URL + "/login?plan=" + url.QueryEscape(key))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if pickedCookie(resp) != nil {
			t.Errorf("plan %q kept; want it ignored", key)
		}
		if _, page := get(t, c, site.URL+"/login?plan="+url.QueryEscape(key)); strings.Contains(page, "You picked") || strings.Contains(page, "gold") {
			t.Errorf("plan %q named on the page:\n%s", key, page)
		}
	}
	if n := opened.Load(); n != 0 {
		t.Fatalf("the Sign in page opened %d plan pages; want none", n)
	}
}

// Through the code host's round trip, Settings › Plan opens with the plan
// picked first, says nothing is charged until an admin confirms and who
// can change it, and forgets it once shown. Signing in opens no checkout
// or portal: nobody is put on a plan by signing in.
func TestSignInKeepsPickedPlanThroughRoundTrip(t *testing.T) {
	t.Parallel()
	site, opened := pickedPlanSite(t, true)
	c := noFollowT(t)
	resp, err := c.Get(site.URL + "/login?plan=team_yearly")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = c.Get(site.URL + "/login/github?next=" + url.QueryEscape(planpick.Next))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp, err = c.Get(site.URL + "/auth/callback?code=good&state=" + loc.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("Location"); to != planpick.Next {
		t.Fatalf("after sign-in to %q; want %q", to, planpick.Next)
	}
	// The row's one button is its first plan.
	button := func(key string) string {
		return `<div class="ui-row-side"><a class="button ui-act" href="/plans/upgrade?plan=` + key + `&amp;repo=acme%2Fapp">`
	}
	st, page := get(t, c, site.URL+"/settings")
	if st != http.StatusOK || !strings.Contains(page, button("team_yearly")) || !strings.Contains(page, "Pro monthly") {
		t.Fatalf("settings: %d; want the picked plan as the button, the others still offered\n%s", st, page)
	}
	for _, want := range []string{"You picked Team yearly on the website. Nothing is charged until an admin of acme confirms it",
		"Only an admin of acme can change its plan: if that isn&#39;t you, ask one of them."} {
		if !strings.Contains(page, want) {
			t.Errorf("Settings lacks %q:\n%s", want, page)
		}
	}
	_, page = get(t, c, site.URL+"/settings")
	if strings.Contains(page, "You picked") || !strings.Contains(page, button("pro")) {
		t.Errorf("the picked plan is still shown once used:\n%s", page)
	}
	if n := opened.Load(); n != 0 {
		t.Fatalf("signing in opened %d plan pages; want none", n)
	}
}

// With no plan provider, the Sign in page is as it is without a plan.
func TestSignInPlanNeedsProvider(t *testing.T) {
	t.Parallel()
	site, _ := pickedPlanSite(t, false)
	c := noFollowT(t)
	resp, err := c.Get(site.URL + "/login?plan=pro")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if pickedCookie(resp) != nil {
		t.Fatal("a plan kept on a server that sells none")
	}
	_, with := get(t, c, site.URL+"/login?plan=pro")
	_, without := get(t, c, site.URL+"/login")
	if with != without {
		t.Fatalf("the Sign in page changed with a plan and no provider:\n%s\n---\n%s", with, without)
	}
}
