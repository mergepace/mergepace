package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

// agentStatuses is agentsView's rows, for the tests (#275).
func (s *Server) agentStatuses(repo string, now time.Time) ([]agentStatus, error) {
	out, _, err := s.agentsView(context.Background(), repo, now)
	return out, err
}

// agentPauseEvents is acme/app's agent_paused and agent_resumed events,
// oldest first.
func agentPauseEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", events.KeepPerRepo) { // newest first
		if e.Kind == events.AgentPaused || e.Kind == events.AgentResumed {
			out = append([]events.Event{e}, out...)
		}
	}
	return out
}

// #3246: a launcher's row says its role and task size once, with the ID
// only behind Details.
func TestLauncherRowSaysItsNameOnce(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: "acme/app", Kind: "made", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{}}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	if n := strings.Count(body, "Builder · light"); n < 1 {
		t.Fatalf("launcher not named:\n%s", body)
	}
	if strings.Contains(body, `<span class="hint">· builder · light</span>`) {
		t.Errorf("the launcher's name repeats beside its label:\n%s", body)
	}
	if !strings.Contains(body, "<summary class=\"hint\">Details</summary><div class=\"hint\">ID l-a</div>") {
		t.Errorf("the ID isn't behind Details:\n%s", body)
	}
}

// #4408: Fewest can't be saved above the Most in force, and the refusal names
// that Most and where it comes from: this server, an organization or a
// project.
func TestUsageFewestAboveMostInForceRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		set  func(fl *fakeLevels)
		want string
	}{
		{"server", func(*fakeLevels) {}, "Most (8 from this server)"},
		{"organization", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		}, "Most (4 from the workspace"},
		{"set by the workspace", func(fl *fakeLevels) {
			fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		}, "Most (4 from the workspace"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			u := newUsageSite(t, "admin")
			fl := heldLevels(u.app)
			u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
			c.set(fl)
			u.app.LevelsChanged()
			code, _, body := u.post(url.Values{"fewest": {"9"}, "v": {u.version()}, "back": {"agents"}})
			if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, c.want) {
				t.Fatalf("fewest above the Most in force: %d\n%s", code, body)
			}
		})
	}
}

// #4408: a repository that raises its own Most and Fewest in one save isn't
// held to the server's lower Most: it gets the "Looser" confirmation, and
// saves once it confirms.
func TestUsageRaiseMostAndFewestTogether(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	u.app.LevelsChanged()
	code, _, body := u.post(url.Values{"most": {"10"}, "fewest": {"9"}, "v": {u.version()}, "back": {"agents"}})
	if code == http.StatusUnprocessableEntity || strings.Contains(body, "Nothing was saved") {
		t.Fatalf("raising Most and Fewest together was refused: %d\n%s", code, body)
	}
	code, _, body = u.post(url.Values{"most": {"10"}, "fewest": {"9"}, "v": {u.version()}, "confirm": {"1"}, "back": {"agents"}})
	if code >= 400 {
		t.Fatalf("confirmed save refused: %d\n%s", code, body)
	}
}

// #4420: under an unlocked organization Most or one the workspace set, one save that raises
// Most and Fewest isn't held to that lower Most: it gets the "Looser"
// confirmation and saves once it confirms. A Most locked at the organization
// still refuses the raise.
func TestUsageRaiseMostAndFewestUnderHigherLevel(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		set    func(fl *fakeLevels)
		locked bool
	}{
		{"organization", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		}, false},
		{"set by the workspace", func(fl *fakeLevels) {
			fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		}, false},
		{"locked organization", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Locked})
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			u := newUsageSite(t, "admin")
			fl := heldLevels(u.app)
			u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
			c.set(fl)
			u.app.LevelsChanged()
			if c.locked {
				code, _, body := u.post(url.Values{"most": {"10"}, "fewest": {"9"}, "v": {u.version()}, "confirm": {"1"}, "back": {"agents"}})
				if code < 400 && !strings.Contains(body, "Locked by organization") {
					t.Fatalf("raising a locked Most was allowed: %d\n%s", code, body)
				}
				return
			}
			code, _, body := u.post(url.Values{"most": {"10"}, "fewest": {"9"}, "v": {u.version()}, "back": {"agents"}})
			if code >= 400 || strings.Contains(body, "Nothing was saved") {
				t.Fatalf("raising Most and Fewest together was refused: %d\n%s", code, body)
			}
			code, _, body = u.post(url.Values{"most": {"10"}, "fewest": {"9"}, "v": {u.version()}, "confirm": {"1"}, "back": {"agents"}})
			if code >= 400 {
				t.Fatalf("confirmed save refused: %d\n%s", code, body)
			}
		})
	}
}
