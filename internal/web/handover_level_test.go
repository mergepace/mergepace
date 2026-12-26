package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// Set up again for a launcher set at an organization or shared by its
// repositories (a project's, moved to them, #806; #6272,
// trust design §9 "A person leaving"; projects design "Launchers at a
// level").

// levelHandoverStore is handoverSite's launcher store with the launchers
// saved at a level (Shared) in force for acme/app, as store.DB's
// LaunchersInForceHere answers.
type levelHandoverStore struct{ *fakeLaunchers }

func (f levelHandoverStore) LaunchersInForceHere(context.Context, store.LauncherRepo) (store.LauncherLevelsHere, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out store.LauncherLevelsHere
	for _, l := range f.saved {
		if l.Shared() {
			out.Launchers = append(out.Launchers, l)
		}
	}
	slices.SortFunc(out.Launchers, func(a, b launcher.Launcher) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (levelHandoverStore) SetPausedHere(context.Context, store.LauncherRepo, string, string, bool) (bool, error) {
	return false, store.ErrPauseHereNotInForce
}

// orgMembership answers the code host's organization membership read of
// octo in acme (account 50) with role, and hands every other request on.
type orgMembership struct {
	next http.RoundTripper
	mu   sync.Mutex
	role string
}

func (m *orgMembership) set(role string) {
	m.mu.Lock()
	m.role = role
	m.mu.Unlock()
}

// acmeMembership is the code host's read of octo's membership in acme.
const acmeMembership = "/orgs/acme/memberships/octo"

func (m *orgMembership) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	routes := githubtest.Routes{acmeMembership: `{"state":"active","role":"` + m.role + `","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`}
	m.mu.Unlock()
	if _, ok := routes[r.URL.Path]; !ok {
		return m.next.RoundTrip(r)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

const acmeOrgKey = "github.com:50"

// levelHandoverSite is handoverSite (octo, an admin of acme/app) with two
// stopped launchers set above acme/app, both added by rando, who no
// longer writes to it: o-old at organization acme and p-old shared by
// acme's repositories (once its project Mobile app's). octo is an admin of acme (role "admin") until the test sets
// it otherwise.
func levelHandoverSite(t *testing.T) (*handoverEnv, *orgMembership, launcher.Launcher) {
	t.Helper()
	e, _ := handoverSite(t)
	e.app.Launch.Store = levelHandoverStore{e.db}
	e.app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	m := &orgMembership{next: e.app.GitHub.HTTP.Transport, role: "admin"}
	if m.next == nil {
		m.next = http.DefaultTransport
	}
	e.app.GitHub.HTTP.Transport = m
	at := func(id, level, key string) launcher.Launcher {
		l := launcher.Launcher{ID: id, Repo: "acme", Host: "github.com", Level: level, LevelKey: key, Kind: "routine",
			Role: launcher.RoleReviewer, Tier: "strong", URL: "https://hooks.example.com/routines/trig_" + id + "/fire",
			CreatedBy: "rando", CreatedByID: 77, RunsAs: "rando", RunsAsID: 77}
		l.Sealed = e.app.Launch.Sealer.Seal(l.ID, oldSecret)
		e.db.saved[l.ID] = l
		return l
	}
	old := at("o-old", launcher.LevelOrg, acmeOrgKey)
	at("p-old", launcher.LevelShared, acmeOrgKey)
	return e, m, old
}

// #6272: a stopped launcher set at the organization or shared by its
// repositories offers Set up again to the organization's admins only; a repository admin who isn't one
// sees who to ask instead, and no link to the form.
func TestSetUpAgainAtLevelRow(t *testing.T) {
	t.Parallel()

	e, m, _ := levelHandoverSite(t)
	_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents")
	for _, id := range []string{"o-old", "p-old"} {
		row := launcherRowOf(t, page, id)
		has(t, row, "Stopped: rando, who added it, no longer has write access to acme/app",
			`href="/r/acme/app/agents?again=`+id+`#routine"`, ">Set up again</a>")
	}
	if strings.Contains(page, oldSecret) {
		t.Fatal("the old secret is on the page")
	}
	// A launcher at a level is saved without a Test from one repository, so
	// its form's button says Save; a repository's own stopped launcher keeps
	// Save and test.
	_, form := getTeam(t, e.c, e.site+"/r/acme/app/agents?again=o-old#routine")
	has(t, form, "Setting up the stopped connection again", ">Save</button>")
	if strings.Contains(form, ">Save and test</button>") {
		t.Fatal("the form of a launcher at a level says Save and test")
	}
	_, form = getTeam(t, e.c, e.site+"/r/acme/app/agents?again=l-old#routine")
	has(t, form, "Setting up the stopped connection again", ">Save and test</button>")

	m.set("member")
	forgetPerms(e.app)
	_, page = getTeam(t, e.c, e.site+"/r/acme/app/agents")
	if strings.Contains(page, "again=o-old") || strings.Contains(page, "again=p-old") {
		t.Fatal("a repository admin who isn't the organization's admin gets Set up again")
	}
	has(t, launcherRowOf(t, page, "o-old"), "Ask an admin of the workspace to set it up again.")
	// A shared launcher is the organization's admins' too: a project holds
	// none.
	has(t, launcherRowOf(t, page, "p-old"), "Ask an admin of the workspace to set it up again.")
	// The repository's own stopped launcher is still the repository
	// admin's.
	has(t, launcherRowOf(t, page, "l-old"), `href="/r/acme/app/agents?again=l-old#routine"`)
}

// #6272: the organization's admin sets up again a launcher set at the
// organization: the form is filled in with everything but the secret;
// Save adds the new launcher at the same level (organization acme, its
// key and code host, no repository) under the admin, removes the old one
// with its sealed secret, and records one audit entry in the repository's
// log. Neither secret reaches a page.
func TestSetUpAgainAtLevelSaves(t *testing.T) {
	t.Parallel()

	e, _, old := levelHandoverSite(t)
	_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents?again=o-old")
	has(t, page, `name="replaces" value="o-old"`, `value="`+old.URL+`"`, `<option value="strong" selected>`, "Starts: reviewers")
	if strings.Contains(page, oldSecret) {
		t.Fatal("the old secret is on the form")
	}

	const token = "tok-NEW-6272"
	code, loc, body := postRoutine(t, e.c, e.site, "", url.Values{"url": {old.URL}, "token": {token}, "tier": {"strong"}, "replaces": {"o-old"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?saved=level#yours" {
		t.Fatalf("save: %d %q\n%s", code, loc, body)
	}
	if _, ok := e.db.saved["o-old"]; ok || len(e.db.saved) != 4 {
		t.Fatalf("the old launcher is still there: %d launchers", len(e.db.saved))
	}
	var now launcher.Launcher
	for id, l := range e.db.saved {
		if !slices.Contains([]string{"l-old", "l-ok", "p-old"}, id) {
			now = l
		}
	}
	if now.Level != launcher.LevelOrg || now.LevelKey != acmeOrgKey || now.Repo != "acme" || now.Host != "github.com" || now.RepoID != "" ||
		now.Kind != "routine" || now.URL != old.URL || now.Tier != "strong" || strings.Join(roleNames(now), ",") != "reviewer" ||
		now.CreatedBy != "octo" || now.CreatedByID != 1 || now.RunsAs != "octo" || now.Secret != "" {
		t.Fatalf("new launcher %+v", now)
	}
	if got, err := e.app.Launch.Sealer.Open(now.ID, now.Sealed); err != nil || got != token {
		t.Fatalf("the new launcher's secret opens to %q, %v", got, err)
	}
	ev := launcherEvents(e.app)
	if len(ev) != 1 || ev[0].Kind != events.LauncherAdded || ev[0].Agent != "octo" || ev[0].Launcher != now.ID {
		t.Fatalf("events %+v, want one entry", ev)
	}
	if got, want := eventText(ev[0]), "Set up again: a reviewer launcher, added by octo, replaces the one rando added"; got != want {
		t.Errorf("entry %q, want %q", got, want)
	}
	if len(e.fake.Calls()) != 0 {
		t.Errorf("a test run was sent through a launcher at a level: %d", len(e.fake.Calls()))
	}
	_, page = get(t, e.c, e.site+onTeam(loc))
	has(t, page, savedAtLevel)
	has(t, launcherRowOf(t, page, now.ID), "From the workspace")
	for _, leak := range []string{oldSecret, token} {
		if strings.Contains(page, leak) || strings.Contains(body, leak) {
			t.Fatalf("%q is on the page", leak)
		}
	}
}

// #6272: a repository admin who isn't an admin of the launcher's level
// gets no form and a refused Save, asked fresh (an answer kept for the
// page doesn't let a change through); an access key of the repository is
// refused by the API. Nothing is added or removed.
func TestSetUpAgainAtLevelRefused(t *testing.T) {
	t.Parallel()

	e, m, old := levelHandoverSite(t)
	// Shown to the organization's admin, who then loses the role: the
	// Save asks again.
	_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents")
	has(t, page, "again=o-old")
	m.set("member")
	v := url.Values{"url": {old.URL}, "token": {"tok-x"}, "tier": {"strong"}, "replaces": {"o-old"}}
	code, _, body := postRoutine(t, e.c, e.site, "", v)
	if code != http.StatusForbidden || !strings.Contains(body, "Ask an admin of the workspace to set it up again.") {
		t.Fatalf("save by a repository admin only: %d\n%s", code, body)
	}
	forgetPerms(e.app)
	_, page = getTeam(t, e.c, e.site+"/r/acme/app/agents?again=p-old")
	if strings.Contains(page, `name="replaces"`) {
		t.Fatal("the form is filled in for someone who isn't the organization's admin")
	}
	has(t, page, "Ask an admin of the workspace to set it up again.")

	// The API takes only the server-wide access key: a repository's
	// access key is refused.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/launchers/o-old/set-up-again", strings.NewReader(`{"repo":"acme/app","secret":"tok-API"}`))
	req.SetPathValue("id", "o-old")
	e.app.setUpAgainAPI(rec, req.WithContext(context.WithValue(req.Context(), scopeKey{}, "acme/app")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a repository's access key: %d %s", rec.Code, rec.Body)
	}

	if len(e.db.saved) != 4 || e.db.saved["o-old"].ID == "" || e.db.saved["p-old"].ID == "" || len(launcherEvents(e.app)) != 0 || len(e.fake.Calls()) != 0 {
		t.Fatalf("refusals changed something: %d launchers, %d events", len(e.db.saved), len(launcherEvents(e.app)))
	}
	if strings.Contains(body, oldSecret) || strings.Contains(rec.Body.String(), oldSecret) {
		t.Fatal("the old secret is in an answer")
	}
}

// #6272: whoever runs the server (the server-wide access key) sets up
// again a shared launcher through the API: the new one is saved shared,
// with the same organization, the old one removed, and the answer never carries a
// secret.
func TestSetUpAgainAtLevelAPI(t *testing.T) {
	t.Parallel()

	e, _, _ := levelHandoverSite(t)
	code, body := call(t, "POST", e.site+"/api/v1/launchers/p-old/set-up-again", "tok", `{"repo":"acme/app","secret":"tok-API"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var a setUpAgainAnswer
	decodeJSON(t, body, &a)
	if a.Replaced != "p-old" || a.Problem != "" || a.Kind != "routine" || a.Tier != "strong" {
		t.Fatalf("answer %+v", a)
	}
	for _, leak := range []string{"tok-API", oldSecret} {
		if strings.Contains(body, leak) {
			t.Fatalf("the answer has %q", leak)
		}
	}
	now := e.db.saved[a.ID]
	if _, ok := e.db.saved["p-old"]; ok || now.Level != launcher.LevelShared || now.LevelKey != acmeOrgKey || now.Repo != "acme" {
		t.Fatalf("new launcher %+v, old one kept %v", now, ok)
	}
	if ev := launcherEvents(e.app); len(ev) != 1 || !strings.HasPrefix(eventText(ev[0]), "Set up again: a reviewer launcher") {
		t.Fatalf("events %+v", ev)
	}
}
