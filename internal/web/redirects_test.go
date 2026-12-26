package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/store"
)

// oldAddress is a page's address before the lean pages (docs/design/lean), or
// one it took in its query, and where it leads now, the rest of its query
// kept: to is "" for a page that stays where it was.
type oldAddress struct {
	from, to string
	// merging marks an address that leads to the Merging page, which another
	// branch makes: these rows are checked once GET …/merging answers. After
	// the join, take the field and the check for it away.
	merging bool
}

// TestOldAddressesLead: every page address there was, of a repository, a
// workspace, the account and the operator, answers with its page, at most two
// redirects on and never on another site; whoever couldn't open it before
// gets the same refusal, and is never told more by a redirect.
// More queries of single pages: TestOldAddressesRedirect (routes_test.go),
// TestKnowledgeOldAddresses, TestTeamAddressOpensAgents, TestOldWorkspaceAddresses,
// TestOldOrgRoutesRedirect, TestStartWithManyRepositoriesOpensHome,
// TestPlanUpgradeRedirects and TestOperatorPeoplePagesInTheServer.
func TestOldAddressesLead(t *testing.T) {
	t.Parallel()
	const r, w = "/r/acme/app", "/w/fabrikam"
	const project = "/p/" + apiProjectID

	t.Run("repository", func(t *testing.T) {
		t.Parallel()
		p := newPanelSite(t)
		ask := asksSite(t, p.c, p.srv.URL)
		signedOut := asksSite(t, noFollowT(t), p.srv.URL)
		code, _ := ask(r + "/merging")
		joined := code == http.StatusOK
		for _, a := range []oldAddress{
			{from: r, to: r + "/today"},
			{from: r + "?agents=open", to: r + "/today?agents=open"},
			{from: r + "?show=merged", to: r + "/today?show=merged"},
			{from: r + "/today"},
			{from: r + "/today?away=1"},
			{from: r + "/tasks"},
			{from: r + "/task/%2341"},
			{from: r + "/pr/7"},
			{from: r + "/undo/7"},
			{from: r + "/digest"},
			{from: r + "/security"},
			{from: r + "/report"},
			{from: r + "/report?days=7"},
			{from: r + "/report/activity"},
			{from: r + "/history?days=14&x=1", to: r + "/report?days=14&x=1"},
			{from: r + "/agents"},
			{from: r + "/team", to: r + "/agents"},
			{from: r + "/team?x=1", to: r + "/agents?x=1"},
			{from: r + "/team?launcher=paused", to: r + "/agents?launcher=paused"},
			{from: r + "/team?open=older-agents", to: r + "/agents?open=older-agents"},
			{from: r + "/team?open=paused-agents", to: r + "/agents?open=paused-agents"},
			{from: r + "/team?add=routine#add", to: r + "/agents?add=routine"},
			{from: r + "/decisions", to: r + "/knowledge?open=dec"},
			{from: r + "/decisions?done=struck", to: r + "/knowledge?done=struck&open=dec"},
			{from: r + "/setup", to: "/settings?repo=acme/app&open=setup"},
			{from: r + "/setup?done=label", to: "/settings?repo=acme/app&open=setup&done=label"},
			{from: r + "/stop", to: "/settings?repo=acme/app&open=leave"},
			{from: r + "/stop?x=1", to: "/settings?repo=acme/app&open=leave&x=1"},
			{from: r + "/rules?open=agent-rules", to: r + "/knowledge?open=addrule"},
			{from: r + "/rules?open=principles", to: r + "/knowledge"},
			{from: r + "/rules?open=checklist", to: r + "/knowledge?open=r2"},

			{from: r + "/rules", to: r + "/merging", merging: true},
			{from: r + "/rules?saved=rules", to: r + "/merging?saved=rules", merging: true},
			{from: r + "/rules?open=more", to: r + "/merging?open=eng", merging: true},
			{from: r + "/rules?open=answers", to: r + "/merging?open=level", merging: true},
			{from: r + "/rules?open=agents", to: r + "/merging?open=z_det", merging: true},
			{from: r + "/rules?open=approvers", to: r + "/merging?open=z_trusted", merging: true},
			{from: r + "/rules?open=no-tests", to: r + "/merging?open=notests", merging: true},
			{from: r + "/rules?open=ci-statuses", to: r + "/merging?open=z_ts", merging: true},
			{from: r + "/rules?open=tasks", to: r + "/tasks", merging: true},
			{from: r + "/rules?open=pace", to: r + "/agents?open=atonce", merging: true},
			{from: r + "/rules?open=planner", to: r + "/agents?open=planner", merging: true},
			{from: r + "/rules?open=recent", to: "/settings?repo=acme/app&open=changes", merging: true},
			{from: r + "/rules?pr=42", to: r + "/pr/42", merging: true},
			{from: r + "/rules/customize", to: r + "/merging?open=folders", merging: true},
			{from: r + "/rules/merge", to: r + "/merging?open=level", merging: true},
			{from: r + "/rules/loaded", to: r + "/merging?open=eng", merging: true},
			{from: r + "/settings", to: r + "/merging", merging: true},
			{from: r + "/settings?saved=1", to: r + "/merging?saved=settings", merging: true},
			{from: r + "/settings/merge?required=1", to: r + "/merging?open=enforce&required=1", merging: true},
		} {
			if a.merging && !joined {
				continue
			}
			a.leads(t, ask)
			// Someone who can't open the repository is told nothing of it, on
			// the way or at the end.
			if _, code := follow(t, ask, strings.Replace(a.from, "acme/app", "other/secret", 1)); code != http.StatusNotFound {
				t.Errorf("%s of a repository octo can't open: %d, want 404", a.from, code)
			}
			if at, _ := follow(t, signedOut, a.from); !strings.HasPrefix(at, "/login?next=") {
				t.Errorf("%s signed out leads to %q, want the sign-in page", a.from, at)
			}
		}
	})

	t.Run("account", func(t *testing.T) {
		t.Parallel()
		site, _, c := settingsPageSite(t, "admin", nil)
		ask, signedOut := asksSite(t, c, site), asksSite(t, noFollowT(t), site)
		for _, a := range []oldAddress{
			{from: "/"},
			{from: "/settings"},
			{from: "/settings?repo=acme/app"},
			{from: "/account", to: "/settings?open=signin"},
			{from: "/account?open=delete", to: "/settings?open=delme"},
			{from: "/account?open=everywhere", to: "/settings?everywhere=1&open=signin"},
			{from: "/account?changed=linked", to: "/settings?changed=linked&open=signin"},
			{from: "/account?signed-out=1", to: "/settings?open=signin&signed-out=1"},
			{from: "/account/digest", to: "/settings?digest=1&open=told"},
			{from: "/notifications", to: "/needs"},
			{from: "/notifications?done=1", to: "/needs?done=1"},
			{from: "/plans/upgrade", to: "/settings#plan"},
			{from: "/plans/upgrade?plan=x", to: "/settings#plan"},
			{from: "/connect?repo=acme/app", to: r + "/agents"},
			{from: "/agents?repo=acme/app", to: r + "/agents"},
			{from: "/board?repo=acme/app", to: r + "/today"},
			{from: "/open?repo=acme/app", to: r + "/today"},
			{from: "/connect", to: "/"},
			{from: "/agents", to: "/"},
			{from: "/board", to: "/"},
			{from: "/start", to: "/"},
		} {
			a.leads(t, ask)
			if at, _ := follow(t, signedOut, a.from); !strings.HasPrefix(at, "/login") {
				t.Errorf("%s signed out leads to %q, want the sign-in page", a.from, at)
			}
		}
		for _, from := range []string{"/connect", "/agents", "/board", "/open"} {
			if _, code := follow(t, ask, from+"?repo=other/secret"); code != http.StatusNotFound {
				t.Errorf("%s of a repository octo can't open: %d, want 404", from, code)
			}
		}
	})

	t.Run("workspace", func(t *testing.T) {
		t.Parallel()
		o, _ := twoRepoWorkspace(t)
		ask := asksPages(o)
		for _, a := range []oldAddress{
			{from: w},
			{from: w + "/people"},
			{from: w + "/decisions"},
			{from: w + "/model-key"},
			{from: w + "/settings"},
			{from: w + "/settings?signin=x", to: w + "/defaults?open=d6&signin=x"},
			{from: w + "/projects?x=1", to: w + "?open=group&x=1"},
			{from: w + "/rules", to: w + "/defaults"},
			{from: w + "/rules?open=agent-rules&changes=7", to: w + "/defaults?changes=7&open=docs2"},
			{from: w + "/rules?try=acme/app", to: w + "/defaults?open=defaults&try=acme%2Fapp"},
			{from: w + "/team", to: w + "/defaults"},
			{from: "/o/fabrikam", to: w},
			{from: "/o/fabrikam/rules", to: w + "/defaults"},
			{from: "/o/fabrikam/settings", to: w + "/defaults"},
			{from: "/o/fabrikam/how-much?change=agents", to: w + "/defaults?open=atonce"},
			{from: "/o/fabrikam/linked", to: w + "/settings"},
			{from: "/o/fabrikam/projects", to: w + "?open=group"},
			{from: "/o/fabrikam/people", to: w + "/people"},
		} {
			a.leads(t, ask)
			if _, code := follow(t, ask, strings.Replace(a.from, "fabrikam", "nobody", 1)); code != http.StatusNotFound {
				t.Errorf("%s of a workspace that isn't octo's: %d, want 404", a.from, code)
			}
		}
	})

	t.Run("project", func(t *testing.T) {
		t.Parallel()
		o, pl := newProjectPageSite(t)
		ask := asksPages(o)
		olds := []oldAddress{
			{from: "/w/acme" + project},
			{from: "/w/acme" + project + "/rules?try=acme/app", to: "/w/acme" + project + "?try=acme/app"},
			{from: "/w/acme" + project + "/team", to: "/w/acme" + project},
			{from: "/w/acme" + project + "/people", to: "/w/acme" + project},
			{from: "/o/acme" + project + "/how-much", to: "/w/acme" + project},
			{from: "/o/acme" + project + "/settings", to: "/w/acme" + project},
		}
		for _, a := range olds {
			a.leads(t, ask)
		}
		pl.setRepos("acme/secret")
		o.role(acmeMember, http.StatusOK)
		for _, a := range olds {
			if _, code := follow(t, ask, a.from); code != http.StatusNotFound {
				t.Errorf("%s of a project octo can't see: %d, want 404", a.from, code)
			}
		}
	})

	t.Run("operator", func(t *testing.T) {
		t.Parallel()
		olds := []oldAddress{
			{from: "/admin"},
			{from: "/admin?after=acme", to: "/admin/workspaces?after=acme"},
			{from: "/admin?removed=acme", to: "/admin/workspaces?removed=acme"},
			{from: "/admin/workspaces"},
			{from: "/admin/workspaces?q=ac"},
			{from: "/admin/workspace/acme"},
			{from: "/admin/log"},
			{from: "/admin/case/1"},
		}
		for _, runs := range []bool{true, false} {
			app, site := workspaceApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}, store.OperatorCase{ID: 1, Owner: "acme"})
			app.Hosted = !runs // a hosted server is run by those it lists only
			ask := asksSite(t, noFollowT(t), site.URL)
			for _, a := range olds {
				if runs {
					a.leads(t, ask)
				} else if _, code := follow(t, ask, a.from); code != http.StatusNotFound {
					t.Errorf("%s for someone who doesn't run the server: %d, want 404", a.from, code)
				}
			}
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		site, _, _ := livePageSite(t, true)
		publishLive(t.Context(), site.App, "acme/app", site.App.Now(), lineCards())
		ask := asksSite(t, noFollowT(t), site.Srv.URL)
		oldAddress{from: "/live/acme/app"}.leads(t, ask)
		if _, code := follow(t, ask, "/live/other/secret"); code != http.StatusNotFound {
			t.Errorf("a live page nobody turned on: %d, want 404", code)
		}
	})
}

// asker answers one request for a page: its status, and where a redirect
// leads.
type asker func(at string) (code int, to string)

// asksSite asks site with c, which follows no redirect itself.
func asksSite(t *testing.T, c *http.Client, site string) asker {
	once := *c
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(at string) (int, string) {
		t.Helper()
		resp, err := once.Get(site + at)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
}

// asksPages asks o as octo.
func asksPages(o *levelPageSite) asker {
	return func(at string) (int, string) {
		r := o.signedIn(httptest.NewRequest(http.MethodGet, at, nil))
		r.Host = "localhost"
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Location")
	}
}

// follow opens from as a browser does and answers the address it ends on and
// its status. More than two redirects, or one that leaves the site, fails.
func follow(t *testing.T, ask asker, from string) (at string, code int) {
	t.Helper()
	at = from
	for hops := 0; ; hops++ {
		path, _, _ := strings.Cut(at, "#") // which a browser keeps to itself
		code, to := ask(path)
		if code < 300 || code > 399 {
			return at, code
		}
		if u, err := url.Parse(to); err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") {
			t.Fatalf("%s leaves the site, to %q", from, to)
		}
		if hops == 2 {
			t.Fatalf("%s: a third redirect, to %q", from, to)
		}
		at = to
	}
}

// leads checks that a's page answers where it is now.
func (a oldAddress) leads(t *testing.T, ask asker) {
	t.Helper()
	want := a.to
	if want == "" {
		want = a.from
	}
	if at, code := follow(t, ask, a.from); code != http.StatusOK || at != want {
		t.Errorf("%s: %d at %q, want 200 at %q", a.from, code, at, want)
	}
}
