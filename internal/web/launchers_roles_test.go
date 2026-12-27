package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #906: a new launcher takes "roles", defaulting to its kind's (builder
// and reviewer), and shows them in the list and the event log. Several
// roles need runs_as; the older "role" still works alone.
func TestLauncherAddRoles(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/collaborators/octo/permission" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"permission":"write","user":{"id":7}}`))
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	add := func(fields string) (int, string) {
		return call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","url":"`+fakeURL+`","secret":"tok-123"`+fields+`}`)
	}
	// No roles: the kind's default, which needs runs_as.
	if code, body := add(``); code != http.StatusUnprocessableEntity || !strings.Contains(body, `Give \"runs_as\"`) || !strings.Contains(body, `\"roles\": [\"builder\"], [\"reviewer\"], [\"planner\"] or [\"improver\"]`) || !strings.Contains(body, "the planner and the improver") {
		t.Fatalf("default roles without runs_as: %d %s", code, body)
	}
	if code, body := add(`,"roles":["builder","reviewer"]`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "needs runs_as") {
		t.Fatalf("two roles without runs_as: %d %s", code, body)
	}
	code, body := add(`,"runs_as":"octo"`)
	if code != http.StatusCreated {
		t.Fatalf("default roles: %d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if strings.Join(v.Roles, ",") != "builder,reviewer" || v.Role != "builder" {
		t.Fatalf("view roles %v, role %q", v.Roles, v.Role)
	}
	if got := db.saved[v.ID]; !got.MultiRole() || got.Role != launcher.RoleBuilder || got.RunsAs != "octo" {
		t.Fatalf("saved %+v", got)
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "builder+reviewer") {
		t.Fatalf("events %+v, want the roles named", evs)
	}
	_, list := call(t, "GET", u+"?repo=acme/app", sharedToken, "")
	var ls struct{ Launchers []launcherView }
	decodeJSON(t, list, &ls)
	if len(ls.Launchers) != 1 || strings.Join(ls.Launchers[0].Roles, ",") != "builder,reviewer" {
		t.Fatalf("list doesn't show the roles:\n%s", list)
	}

	// One role, either way, needs no runs_as and is saved as one role.
	for _, fields := range []string{`,"roles":[" Reviewer "]`, `,"role":"reviewer"`} {
		code, body := add(fields)
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %s", fields, code, body)
		}
		var one launcherView
		decodeJSON(t, body, &one)
		if strings.Join(one.Roles, ",") != "reviewer" || db.saved[one.ID].MultiRole() || db.saved[one.ID].Role != launcher.RoleReviewer {
			t.Fatalf("%s: view %+v, saved %+v", fields, one, db.saved[one.ID])
		}
	}

	for name, c := range map[string]struct{ fields, want string }{
		"role and roles": {`,"role":"builder","roles":["builder"]`, `Give \"roles\" only`},
		"twice":          {`,"runs_as":"octo","roles":["builder","builder"]`, "listed once"},
		"unknown":        {`,"runs_as":"octo","roles":["builder","boss"]`, `must be \"builder\" or \"reviewer\"`},
	} {
		if code, body := add(c.fields); code != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want %q", name, code, body, c.want)
		}
	}
}

// #2389: with the repository's planner setting on, a new launcher that
// names no roles serves the planner too; named roles are kept as given,
// and settings Mergepace can't read count as off (no planner).
func TestLauncherAddRolesPlanner(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/collaborators/octo/permission" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"permission":"write","user":{"id":7}}`))
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	add := func(fields string) launcherView {
		t.Helper()
		code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","url":"`+fakeURL+`","secret":"tok-123","runs_as":"octo"`+fields+`}`)
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %s", fields, code, body)
		}
		var v launcherView
		decodeJSON(t, body, &v)
		return v
	}
	if v := add(``); strings.Join(v.Roles, ",") != "builder,reviewer" {
		t.Fatalf("planner off: roles %v", v.Roles)
	}

	app.Router.Config.Planner = config.PlannerQuestions
	v := add(``)
	if strings.Join(v.Roles, ",") != "builder,reviewer,planner" || !db.saved[v.ID].ServesRole(launcher.RolePlanner) {
		t.Fatalf("planner on: roles %v, saved %+v", v.Roles, db.saved[v.ID])
	}
	if v := add(`,"roles":["builder","reviewer"]`); strings.Join(v.Roles, ",") != "builder,reviewer" {
		t.Fatalf("named roles changed: %v", v.Roles)
	}

	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("down") }
	if v := add(``); strings.Join(v.Roles, ",") != "builder,reviewer" {
		t.Fatalf("settings unread: roles %v, want no planner", v.Roles)
	}
}

// #2489: with the repository's improver setting on, a new launcher that
// names no roles serves the improver too (after the planner when that is
// on); named roles are kept, and an improver setting that is off, that
// Mergepace doesn't know or can't read counts as off (no improver).
func TestLauncherAddRolesImprover(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/collaborators/octo/permission" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"permission":"write","user":{"id":7}}`))
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	add := func(fields string) launcherView {
		t.Helper()
		code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","url":"`+fakeURL+`","secret":"tok-123","runs_as":"octo"`+fields+`}`)
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %s", fields, code, body)
		}
		var v launcherView
		decodeJSON(t, body, &v)
		return v
	}

	app.Router.Config.Improver = config.ImproverEvery6Hours
	v := add(``)
	if strings.Join(v.Roles, ",") != "builder,reviewer,improver" || !db.saved[v.ID].ServesRole(launcher.RoleImprover) {
		t.Fatalf("improver on: roles %v, saved %+v", v.Roles, db.saved[v.ID])
	}
	app.Router.Config.Planner = config.PlannerQuestions
	if v := add(``); strings.Join(v.Roles, ",") != "builder,reviewer,planner,improver" {
		t.Fatalf("planner and improver on: roles %v", v.Roles)
	}
	if v := add(`,"roles":["builder","reviewer"]`); strings.Join(v.Roles, ",") != "builder,reviewer" {
		t.Fatalf("named roles changed: %v", v.Roles)
	}

	app.Router.Config.Planner = config.PlannerOff
	for _, level := range []string{config.ImproverOff, "hourly"} {
		app.Router.Config.Improver = level
		if v := add(``); strings.Join(v.Roles, ",") != "builder,reviewer" {
			t.Fatalf("improver %q: roles %v, want no improver", level, v.Roles)
		}
	}
	app.Router.Config.Improver = config.ImproverOnceADay
	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("down") }
	if v := add(``); strings.Join(v.Roles, ",") != "builder,reviewer" {
		t.Fatalf("settings unread: roles %v, want no improver", v.Roles)
	}
}

// A kind that keeps one role has no default: the add asks for it.
func TestNewRolesOneRoleKind(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{launcher.KindWorker, launcher.KindStartEvent} {
		if roles, msg := newRoles(nil, "", kind, "octo", true, true); roles != nil || !strings.Contains(msg, `Give "roles": ["builder"], ["reviewer"] or ["planner"]`) {
			t.Errorf("%s: %v %q", kind, roles, msg)
		}
		if roles, msg := newRoles([]string{"reviewer"}, "", kind, "", true, true); msg != "" || len(roles) != 1 || roles[0] != launcher.RoleReviewer {
			t.Errorf("%s with a role: %v %q", kind, roles, msg)
		}
	}
}
