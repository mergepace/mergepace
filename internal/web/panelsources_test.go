package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// What the old Rules page asked and refused about tasks and trusted CI
// statuses, asked and refused by the panels of Work, Agents and Merging.

const plannerPanel = "/r/acme/app/panel/z_ptasks"

// plannerAsk opens who writes the planner's tasks and sends value.
func plannerAsk(t *testing.T, st *sourcesTest, value string) string {
	t.Helper()
	_, _, body := panelHX(t, st.c, st.srv.URL, http.MethodGet, plannerPanel, nil)
	form := panelForm(body)
	form.Set("tasks.planner_tasks", value)
	_, _, body = panelHX(t, st.c, st.srv.URL, http.MethodPost, plannerPanel, form)
	return body
}

// levelsSources is sourcesSite with settings at levels, and acme/app as
// visible as public says.
func levelsSources(t *testing.T, public bool, publicErr error) (*sourcesTest, *fakeLevels) {
	t.Helper()
	st := sourcesSite(t)
	fl := heldLevels(st.app)
	st.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return public, publicErr }
	return st, fl
}

func plannerSaved(fl *fakeLevels) (any, bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return nil, false
	}
	e := fl.repo.Level.Settings[levels.PlannerTasks]
	return e.Value, e.IsSet()
}

const plannerLooser = "Looser: Mergepace may create tasks in GitHub issues, and agents may build them without a person adding the label."

// Picking the code host's issues asks first and saves only on Use it for that
// very question; going back to the planner saves at once.
func TestPlannerPanelAsksFirst(t *testing.T) {
	t.Parallel()
	st, fl := levelsSources(t, true, nil)
	ask := plannerAsk(t, st, config.PlannerTasksGitHub)
	if !strings.Contains(ask, plannerLooser) {
		t.Fatalf("no question:\n%s", panelText(ask))
	}
	other := panelUseIt(ask)
	other.Set("confirm", "wrong")
	if _, _, body := panelHX(t, st.c, st.srv.URL, http.MethodPost, plannerPanel, other); !strings.Contains(body, "Looser:") {
		t.Fatalf("a yes to another question:\n%s", panelText(body))
	}
	if v, set := plannerSaved(fl); set {
		t.Fatalf("saved %v before Use it", v)
	}
	_, _, body := panelHX(t, st.c, st.srv.URL, http.MethodPost, plannerPanel, panelUseIt(ask))
	if v, set := plannerSaved(fl); !set || v != config.PlannerTasksGitHub {
		t.Fatalf("saved %v (set %v), want github:\n%s", v, set, panelText(body))
	}
	if body := plannerAsk(t, st, config.PlannerTasksPlanner); strings.Contains(body, "Looser:") {
		t.Fatalf("back to the planner asks:\n%s", panelText(body))
	}
	if v, set := plannerSaved(fl); set && v != config.PlannerTasksPlanner {
		t.Fatalf("saved %v, want the planner", v)
	}
}

// The strangers' line is said on a public repository and on one whose
// visibility can't be read, never on a private one.
func TestPlannerPanelNamesStrangers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		public    bool
		err       error
		strangers bool
	}{
		{"private", false, nil, false},
		{"public", true, nil, true},
		{"unreadable", false, errors.New("down"), true},
	} {
		st, _ := levelsSources(t, tc.public, tc.err)
		body := plannerAsk(t, st, config.PlannerTasksGitHub)
		if !strings.Contains(body, plannerLooser) || strings.Contains(body, "Text from strangers") != tc.strangers {
			t.Errorf("%s: want the strangers' line %v:\n%s", tc.name, tc.strangers, panelText(body))
		}
	}
}

// The webhook's panel: only admins change it or make a secret, a change from
// an old page or while access can't be checked saves nothing, and Rotate asks.
func TestWebhookPanelRefuses(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/settings/merge"
	st := sourcesSite(t)
	hook := settings.Sources{GitHub: true, Hook: true}
	if _, _, err := st.app.Settings.Update("acme/app", func(s *settings.Settings) { s.Sources = &hook }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.hooks.MakeTaskHookSecret(context.Background(), "acme/app", st.app.Launch.Sealer, st.clock()); err != nil {
		t.Fatal(err)
	}
	send := func(form url.Values) string {
		t.Helper()
		_, _, body := panelHX(t, st.c, st.srv.URL, http.MethodPost, path, form)
		return body
	}
	off := url.Values{"action": {sourcesAction}, "source": {"hook"}, "to": {"off"}, "v": {"github,hook"}}
	rotate := url.Values{"action": {secretAction}}
	for _, access := range []string{"write", "read", "outage"} {
		st.setAccess(access)
		forgetPerms(st.app)
		for _, form := range []url.Values{off, rotate, {"action": {secretAction}, "confirm": {"yes"}}} {
			if body := send(form); !strings.Contains(body, "Nothing was saved") && access != "outage" {
				t.Errorf("%s %v:\n%s", access, form, panelText(body))
			}
		}
		if got := st.sources(); !got.Hook || st.hooks.rotated != 0 {
			t.Fatalf("%s: changed: %+v, %d rotations", access, got, st.hooks.rotated)
		}
	}
	st.setAccess("admin")
	forgetPerms(st.app)
	if body := send(rotate); !strings.Contains(body, "The old secret stops working at once.") || st.hooks.rotated != 0 {
		t.Fatalf("Rotate didn't ask (%d rotations):\n%s", st.hooks.rotated, panelText(body))
	}
	stale := url.Values{"action": {sourcesAction}, "source": {"hook"}, "to": {"off"}, "v": {"github"}}
	if body := send(stale); !strings.Contains(body, "changed since you opened the page") || !bool(st.sources().Hook) {
		t.Fatalf("from an old page: %+v\n%s", st.sources(), panelText(body))
	}
	if send(off); bool(st.sources().Hook) {
		t.Fatal("an admin can't turn it off")
	}
}

// statusForm is the panel of trusted CI statuses with line added.
func statusForm(e ciEnv, line string) url.Values {
	e.t.Helper()
	e.app.LevelsChanged()
	_, _, body := panelHX(e.t, e.browser, e.site, http.MethodGet, "/r/acme/app/panel/z_ts", nil)
	form := panelForm(body)
	form.Set("ci.trusted_statuses", line)
	return form
}

// Trusted CI statuses: someone who isn't an admin, a list the workspace locks,
// an account that doesn't exist and a lookup that fails each save nothing, also
// after a yes.
func TestTrustedStatusPanelRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, perm, line string
		locked           bool
	}{
		{"not an admin", "write", "ci: octo-ci", false},
		{"locked", "admin", "ci: octo-ci", true},
		{"no such account", "admin", "ci: ghost", false},
		{"lookup down", "admin", "ci: flaky", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := ciEnvOf(t, c.perm)
			if c.locked {
				e.fl.set(&e.fl.org, levelsOrg, levels.TrustedStatuses, levels.Entry{Value: []config.TrustedStatus{{Name: "build", By: "ci-bot"}}, Lock: levels.Locked})
			}
			_, _, body := panelHX(t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", statusForm(e, c.line))
			if strings.Contains(body, `class="ui-looser"`) {
				_, _, body = panelHX(t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", panelUseIt(body))
			}
			if _, ok := e.saved(); ok || len(e.fl.savesMade()) != 0 {
				t.Errorf("saved:\n%s", panelText(body))
			}
		})
	}
	// An account that exists is kept with its ID, so another that takes the
	// name later isn't trusted.
	e := ciEnvOf(t, "admin")
	_, _, ask := panelHX(t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", statusForm(e, "ci: octo-ci"))
	_, _, body := panelHX(t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", panelUseIt(ask))
	if l, ok := e.saved(); !ok || len(l) != 1 || l[0].ByID != 77 {
		t.Errorf("saved %+v, want octo-ci's ID:\n%s", l, panelText(body))
	}
}
