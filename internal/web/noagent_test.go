package web

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func mainPart(t *testing.T, body string) string {
	t.Helper()
	return body[strings.Index(body, "<main"):strings.Index(body, "</main>")]
}

// #1577: with nothing that can start an agent, Today, Work and Agents say so
// with one filled button, Agents and Merging say that no code change can
// merge, and no page says that an agent starts.
func TestNoAgentSaidOnEveryPage(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	open := func(path string) string {
		t.Helper()
		code, body := get(t, j.c, j.srv.URL+path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", path, code, body)
		}
		return mainPart(t, body)
	}
	settleBackground(t, j.app)
	_, live := get(t, j.c, j.srv.URL+"/r/acme/app/live")
	has(t, live, "No agent is connected", ">Connect an agent</a>")
	for _, path := range []string{"/r/acme/app/tasks", "/r/acme/app/agents"} {
		body := open(path)
		has(t, body, "No agent is connected", "Connect an agent")
		if n := strings.Count(body, "Connect an agent<"); n != 1 {
			t.Errorf("%s: %d times Connect an agent", path, n)
		}
	}
	line := open("/r/acme/app/today")
	lacks(t, line, "an agent starts on it")

	// An agent by hand: every row shows, and none claims that it starts one.
	agentSeen(t, j.app, "octo/builder")
	body := open("/r/acme/app/agents")
	has(t, body, "Nothing here starts an agent by itself", "Waits for an agent", "No reviewer agent is connected. Until there is one, a person approves each change your rules want reviewed.")
	lacks(t, body, `<span class="mp-feature-value">None yet</span>`, "No agent does it")
	has(t, open("/r/acme/app/merging"), "No reviewer agent is connected. Until there is one, a person approves each change your rules want reviewed.", "Connect a reviewer")
}

// #1577: a paused connection is said to be paused, with Resume, never that
// none is connected; once it is resumed every page is quiet again.
func TestNoAgentWhilePaused(t *testing.T) {
	t.Parallel()
	l := builderAgent("l-a")
	l.Roles, l.Paused = []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, true
	j := newJobSite(t, l)
	settleBackground(t, j.app)
	pages := []string{"/r/acme/app/live", "/r/acme/app/tasks", "/r/acme/app/agents"}
	for _, path := range pages {
		_, body := get(t, j.c, j.srv.URL+path)
		has(t, body, "The connection that starts agents is paused", `action="/r/acme/app/agents/launcher-resume"`, `name="launcher" value="l-a"`)
		lacks(t, body, "No agent is connected", "none is connected", "Connect an agent")
	}
	_, body := get(t, j.c, j.srv.URL+"/r/acme/app/merging")
	has(t, body, "The reviewer agent is paused. Until you resume it, a person approves each change your rules want reviewed.")

	on := j.db.saved["l-a"]
	on.Paused = false
	j.db.saved["l-a"] = on
	for _, path := range append(pages, "/r/acme/app/merging") {
		_, body := get(t, j.c, j.srv.URL+path)
		lacks(t, body, "is paused", "No agent is connected", "no code change can merge")
	}
}

// While tasks wait, nothing can start an agent and none has asked for work for
// a day, Today, Work and Setup say since when, each with Connect an agent.
func TestNoAgentAskedForADay(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	settleBackground(t, j.app)
	last := time.Now().Add(-30 * time.Hour)
	cards := liveData{Repo: "acme/app", Top: &overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes}, Ready: 2, LastAgent: "builder-1", LastAt: last}
	seedCards(j.app, cards)
	said := "No agent has asked for work since " + last.UTC().Format("Monday")
	for _, path := range []string{"/r/acme/app/live", "/r/acme/app/tasks"} {
		_, body := get(t, j.c, j.srv.URL+path)
		has(t, body, said, ">Connect an agent</a>")
	}
	asked := []setupcheck.Row{{Key: setupcheck.KeyAgent, State: setupcheck.Done, Title: "An agent is connected"}}
	row := j.app.withQuietAgents(t.Context(), "acme/app", slices.Clone(asked))[0]
	if row.State != setupcheck.Problem || row.Title != said {
		t.Errorf("Setup's step: %+v", row)
	}
	if l := cardActions("https://github.com", "acme/app", "", row, setupCan{}); len(l) != 1 || l[0].Text != "Connect an agent" {
		t.Errorf("Setup's button: %+v", l)
	}

	cards.Ready = 0 // nothing waits
	seedCards(j.app, cards)
	if row := j.app.withQuietAgents(t.Context(), "acme/app", slices.Clone(asked))[0]; row.State != setupcheck.Done {
		t.Errorf("no task waits, but Setup says %+v", row)
	}
	_, body := get(t, j.c, j.srv.URL+"/r/acme/app/live")
	lacks(t, body, "No agent has asked for work")
}
