package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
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
	has(t, body, "Nothing here starts an agent by itself", "Waits for an agent", "No code change can merge until there is a reviewer.")
	lacks(t, body, `<span class="mp-feature-value">None yet</span>`, "No agent does it")
	has(t, open("/r/acme/app/merging"), "No code change can merge until there is a reviewer.", "Connect a reviewer")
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
	has(t, body, "connection is paused: no code change can merge until it is resumed")

	on := j.db.saved["l-a"]
	on.Paused = false
	j.db.saved["l-a"] = on
	for _, path := range append(pages, "/r/acme/app/merging") {
		_, body := get(t, j.c, j.srv.URL+path)
		lacks(t, body, "is paused", "No agent is connected", "no code change can merge")
	}
}
