package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/levels"
)

// Pages reuse an answer for permTTL; every write (fresh) asks again and
// replaces it, so a person who lost the role is refused at once.
func TestIsOwnerAdminKeptForPagesFreshForWrites(t *testing.T) {
	t.Parallel()
	app, answer, asked, clock := ownerAdminSite(t)
	ctx := context.Background()
	answer("octo", acmeAdmin, http.StatusOK)
	check := func(fresh, want bool, wantAsked int32) {
		t.Helper()
		got, err := app.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", fresh)
		if got != want || err != nil {
			t.Fatalf("fresh=%v: %v, %v; want %v", fresh, got, err, want)
		}
		if n := asked.Load(); n != wantAsked {
			t.Fatalf("fresh=%v: %d reads in all, want %d", fresh, n, wantAsked)
		}
	}
	check(false, true, 1)
	check(false, true, 1) // kept for the page
	check(true, true, 2)  // a write reads again
	answer("octo", acmeMember, http.StatusOK)
	check(false, true, 2) // a page may show a kept answer up to permTTL old
	check(true, false, 3) // a write sees the change at once
	check(false, false, 3)
	answer("octo", acmeAdmin, http.StatusOK)
	clock.Add(int64(permTTL))
	check(false, true, 4) // an answer permTTL old isn't used
}

// The renamed login, another person's account and a person's own account.
func TestIsOwnerAdminByAccountID(t *testing.T) {
	t.Parallel()
	app, answer, asked, _ := ownerAdminSite(t)
	ctx := context.Background()
	answer("octo", acmeAdmin, http.StatusOK)
	// octo's login now names account 1; someone signed in as account 2
	// with the old login isn't its admin.
	if ok, err := app.isOwnerAdmin(ctx, 2, "octo", 50, "acme/app", true); ok || err != nil {
		t.Errorf("renamed login: %v, %v; want no", ok, err)
	}
	if ok, err := app.isOwnerAdmin(ctx, 1, "octo", 51, "acme/app", true); ok || err != nil {
		t.Errorf("another owner ID: %v, %v; want no", ok, err)
	}
	if ok, err := app.isOwnerAdmin(ctx, 3, "stranger", 50, "acme/app", true); ok || err != nil {
		t.Errorf("not a member: %v, %v; want no", ok, err)
	}
	before := asked.Load()
	if ok, err := app.isOwnerAdmin(ctx, 7, "solo", 7, "solo/site", true); !ok || err != nil {
		t.Errorf("own account: %v, %v; want yes", ok, err)
	}
	if n := asked.Load() - before; n != 0 {
		t.Errorf("own account: %d reads, want none", n)
	}
	if ok, _ := (&Server{Now: time.Now}).isOwnerAdmin(ctx, 7, "solo", 7, "solo/site", true); ok {
		t.Error("no code host: yes, want no")
	}
	// With a GITHUB_TOKEN instead of the App, nobody is an organization's
	// admin (not asked); a person's own account still is.
	app.App = nil
	before = asked.Load()
	if ok, err := app.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", true); ok || err != nil {
		t.Errorf("no App: %v, %v; want no", ok, err)
	}
	if ok, err := app.isOwnerAdmin(ctx, 7, "solo", 7, "solo/site", true); !ok || err != nil {
		t.Errorf("no App, own account: %v, %v; want yes", ok, err)
	}
	if n := asked.Load() - before; n != 0 {
		t.Errorf("no App: %d reads, want none", n)
	}
}

// Without "Members: read" the answer is "can't tell", never yes, for
// pages and writes; it is kept for pages until the installation changes.
// A read that fails is no and isn't kept.
func TestIsOwnerAdminFailsClosed(t *testing.T) {
	t.Parallel()
	app, answer, asked, _ := ownerAdminSite(t)
	ctx := context.Background()
	answer("octo", `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	for _, fresh := range []bool{false, false, true} {
		ok, err := app.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", fresh)
		if ok || !errors.Is(err, errNoMembersRead) {
			t.Fatalf("fresh=%v: %v, %v; want no and errNoMembersRead", fresh, ok, err)
		}
	}
	if n := asked.Load(); n != 2 {
		t.Fatalf("%d reads, want 2 (the second page view reuses the answer)", n)
	}
	if got := noMembersReadText("acme"); got != `Mergepace can't tell who administers organization acme yet. An owner of acme gives the Mergepace app "Members: read" on GitHub.` {
		t.Errorf("text: %q", got)
	}
	// Accepted: the installation's delivery drops the kept refusal, so the
	// page asks again at once.
	answer("octo", acmeAdmin, http.StatusOK)
	app.forgetNoMembersRead("acme")
	if ok, err := app.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", false); !ok || err != nil {
		t.Fatalf("after accepting: %v, %v; want yes", ok, err)
	}

	// A failed read is no, with its error, and asked again next time.
	answer("bea", `{"message":"oops"}`, http.StatusInternalServerError)
	before := asked.Load()
	for range 2 {
		if ok, err := app.isOwnerAdmin(ctx, 4, "bea", 50, "acme/app", false); ok || err == nil || errors.Is(err, errNoMembersRead) {
			t.Fatalf("failed read: %v, %v; want no with its error", ok, err)
		}
	}
	if n := asked.Load() - before; n != 2*githubtest.Attempts {
		t.Errorf("failed read: %d requests, want 2 reads of %d attempts (never kept)", n, githubtest.Attempts)
	}
	// An answer it doesn't know is no.
	answer("cat", `not json`, http.StatusOK)
	if ok, _ := app.isOwnerAdmin(ctx, 5, "cat", 50, "acme/app", true); ok {
		t.Error("garbled answer: yes, want no")
	}
}

// A 403 on the membership read while the installation has "Members: read"
// accepted (single sign-on, an IP allow-list) is no, never the hint, and
// isn't kept; without it accepted, the hint links to the installation.
func TestIsOwnerAdminRefusedWithMembersRead(t *testing.T) {
	t.Parallel()
	app, answer, asked, _ := ownerAdminSite(t)
	app.App = ghapp.New(1, testAppKey(t), app.GitHub.BaseURL)
	app.App.HTTP = app.GitHub.HTTP
	ctx := context.Background()
	answer("octo", `{"message":"Resource protected by organization SAML enforcement"}`, http.StatusForbidden)
	answer("@installation", `{"id":7,"permissions":{"members":"read","metadata":"read"},"html_url":"https://github.com/organizations/acme/settings/installations/7"}`, http.StatusOK)
	for range 2 {
		ok, err := app.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", false)
		if ok || err == nil || errors.Is(err, errNoMembersRead) {
			t.Fatalf("refused with Members: read accepted: %v, %v; want no without the hint", ok, err)
		}
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("%d membership reads, want 2 (a refusal for another cause isn't kept)", n)
	}

	app2, answer2, _, _ := ownerAdminSite(t)
	app2.App = ghapp.New(1, testAppKey(t), app2.GitHub.BaseURL)
	app2.App.HTTP = app2.GitHub.HTTP
	answer2("octo", `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	answer2("@installation", `{"id":7,"permissions":{"metadata":"read"},"html_url":"https://github.com/organizations/acme/settings/installations/7"}`, http.StatusOK)
	_, err := app2.isOwnerAdmin(ctx, 1, "octo", 50, "acme/app", true)
	var e noMembersReadError
	if !errors.As(err, &e) || e.url != "https://github.com/organizations/acme/settings/installations/7" {
		t.Fatalf("not accepted: %v (link %q); want the hint with the installation's page", err, e.url)
	}
}

// Who may change each level: the owner's admins for the organization and
// its projects (by account ID, fresh for every change), the repository's
// as today, nobody for the server's file; never a token.
func TestCanEditLevel(t *testing.T) {
	t.Parallel()
	app, answer, signedIn := levelSite(t)
	ctx := context.Background()
	org := levelTarget{Kind: levels.Org, Owner: "acme", OwnerID: 50, Repo: "acme/app"}
	project := org
	project.Kind = levels.Project
	post := func() *http.Request {
		return signedIn(httptest.NewRequest(http.MethodPost, "/w/acme/rules", nil))
	}
	check := func(name string, got levelEdit, ok bool, why string) {
		t.Helper()
		if got.OK != ok || got.Why != why {
			t.Errorf("%s: %+v; want ok=%v, %q", name, got, ok, why)
		}
	}

	answer("octo", acmeAdmin, http.StatusOK)
	check("organization admin", app.mayEditLevel(ctx, post(), org), true, "")
	check("project, organization admin", app.mayEditLevel(ctx, post(), project), true, "")

	// An admin of the repository who is only a member of the organization.
	answer("octo", acmeMember, http.StatusOK)
	only := "Only the admins of acme on GitHub can change them."
	check("organization member", app.mayEditLevel(ctx, post(), org), false, only)
	check("project, organization member", app.mayEditLevel(ctx, post(), project), false, only)

	// The answer for another account (a renamed login) is no.
	answer("octo", `{"state":"active","role":"admin","user":{"login":"octo","id":9},"organization":{"login":"acme","id":50}}`, http.StatusOK)
	check("another account's answer", app.mayEditLevel(ctx, post(), org), false, only)

	// "Members: read" not accepted: no, with how to accept it.
	answer("octo", `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	got := app.mayEditLevel(ctx, post(), org)
	check("no Members: read", got, false, noMembersReadText("acme"))
	if got.Failed {
		t.Error("no Members: read: Failed, want a refusal that says how to accept it")
	}

	// A failed read is no, and says to try again.
	answer("octo", `{"message":"oops"}`, http.StatusInternalServerError)
	if got := app.mayEditLevel(ctx, post(), org); got.OK || !got.Failed || got.Why != accessCheckFailed {
		t.Errorf("failed read: %+v; want refused, try again", got)
	}

	// Fresh for every change: a page may use a kept yes, a change asks
	// again.
	answer("octo", acmeAdmin, http.StatusOK)
	check("change, admin", app.mayEditLevel(ctx, post(), org), true, "")
	answer("octo", acmeMember, http.StatusOK)
	check("page, kept answer", app.canEditLevel(ctx, post(), org, false), true, "")
	check("change, asked again", app.mayEditLevel(ctx, post(), org), false, only)

	// Fail closed on what it can't check.
	answer("octo", acmeAdmin, http.StatusOK)
	for name, bad := range map[string]levelTarget{
		"no owner ID":          {Kind: levels.Org, Owner: "acme", Repo: "acme/app"},
		"no repository":        {Kind: levels.Org, Owner: "acme", OwnerID: 50},
		"another owner's":      {Kind: levels.Org, Owner: "acme", OwnerID: 50, Repo: "other/app"},
		"a kind it can't tell": {Kind: "team", Owner: "acme", OwnerID: 50, Repo: "acme/app"},
	} {
		if got := app.mayEditLevel(ctx, post(), bad); got.OK {
			t.Errorf("%s: allowed", name)
		}
	}
	check("the server's file", app.mayEditLevel(ctx, post(), levelTarget{Kind: levels.Server}), false, serverLevelText)
	check("not signed in", app.mayEditLevel(ctx, httptest.NewRequest(http.MethodPost, "/w/acme/rules", nil), org), false, signInToChangeText)

	// Every kind of token is refused, even with the admin's session.
	for _, token := range []string{"Bearer mpt_abc", "Bearer shared-server-token", "Bearer mcp-sign-in-token", "token ghu_x"} {
		r := post()
		r.Header.Set("Authorization", token)
		for _, target := range []levelTarget{org, project, {Kind: levels.Repo, Repo: "acme/app"}} {
			check(token+" "+string(target.Kind), app.mayEditLevel(ctx, r, target), false, msgAgentsCantChangeSettings)
			check(token+" "+string(target.Kind)+" page", app.canEditLevel(ctx, r, target, false), false, msgAgentsCantChangeSettings)
		}
	}
}

// Without sign-in with GitHub (sign-in off, or the web password), nobody
// can be checked as the owner's admin: organization and project settings
// are read-only, repository settings work as today.
func TestCanEditLevelWithoutSignIn(t *testing.T) {
	t.Parallel()
	app, answer, _, _ := ownerAdminSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	ctx := context.Background()
	r := httptest.NewRequest(http.MethodPost, "/w/acme/rules", nil)
	for _, kind := range []levels.Kind{levels.Org, levels.Project} {
		got := app.mayEditLevel(ctx, r, levelTarget{Kind: kind, Owner: "acme", OwnerID: 50, Repo: "acme/app"})
		if got.OK || got.Why != "Organization and project settings can't be changed without sign-in with GitHub. Whoever runs this server turns it on (docs/github-app.md)." {
			t.Errorf("%s: %+v; want read-only with the sentence", kind, got)
		}
	}
	if got := app.mayEditLevel(ctx, r, levelTarget{Kind: levels.Repo, Repo: "acme/app"}); !got.OK {
		t.Errorf("repository: %+v; want allowed, as today", got)
	}
	// The web password's Basic sign-in is a person, as today; a token isn't.
	r.SetBasicAuth("", "password")
	if got := app.mayEditLevel(ctx, r, levelTarget{Kind: levels.Repo, Repo: "acme/app"}); !got.OK {
		t.Errorf("repository with the web password: %+v; want allowed", got)
	}
	r.Header.Set("Authorization", "Bearer mpt_abc")
	if got := app.mayEditLevel(ctx, r, levelTarget{Kind: levels.Repo, Repo: "acme/app"}); got.OK || got.Why != msgAgentsCantChangeSettings {
		t.Errorf("repository with an access key: %+v; want refused", got)
	}
}

// An organization's or project's pages and totals list only the
// repositories the person can see.
func TestLevelReposOnlyVisible(t *testing.T) {
	t.Parallel()
	app, _, signedIn := levelSite(t)
	all := []string{"acme/app", "acme/secret"}
	got := app.levelRepos(signedIn(httptest.NewRequest(http.MethodGet, "/w/acme", nil)), all)
	if len(got) != 1 || got[0] != "acme/app" {
		t.Errorf("signed in: %v; want only acme/app", got)
	}
	if got := app.levelRepos(httptest.NewRequest(http.MethodGet, "/w/acme", nil), all); len(got) != 0 {
		t.Errorf("not signed in: %v; want none", got)
	}
	app.Auth = nil
	if got := app.levelRepos(httptest.NewRequest(http.MethodGet, "/w/acme", nil), all); len(got) != 2 {
		t.Errorf("without sign-in: %v; want every one, as canSee", got)
	}
}

func TestAgentCall(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]bool{
		"":                   false,
		"Basic dXNlcjpwdw==": false,
		"basic dXNlcjpwdw==": false,
		"Bearer mpt_abc":     true,
		"bearer x":           true,
		"token x":            true,
		"mpt_abc":            true,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		if got := agentCall(r); got != want {
			t.Errorf("%q: %v, want %v", header, got, want)
		}
	}
}
