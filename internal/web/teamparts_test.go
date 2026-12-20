package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
)

// teamRichSite is a Team page with six connections, twenty agents (some
// older than a day) and one paused agent: what makes the page heavy.
func teamRichSite(t *testing.T) (site string) {
	t.Helper()
	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	by := map[string]string{}
	for i := range 6 {
		role := launcher.RoleBuilder
		if i%2 == 1 {
			role = launcher.RoleReviewer
		}
		id := fmt.Sprintf("l-%d", i)
		db.saved[id] = launcher.Launcher{ID: id, Repo: repo, Kind: "made", Role: role, Tier: "light"}
	}
	for i := range 20 {
		name := fmt.Sprintf("octo/agent-%d", i)
		by[name] = fmt.Sprintf("l-%d", i%6)
		seen := now.Add(-time.Minute)
		if i > 12 {
			seen = now.Add(-8 * 24 * time.Hour)
		}
		via := agents.ViaStart
		if i > 12 {
			via = agents.ViaConnector // older runs of a connection fold into it; these have rows of their own
		}
		a := agents.Agent{Name: name, Via: via, LastSeen: seen, FirstSeen: now.Add(-40 * 24 * time.Hour)}
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/watch", Via: agents.ViaConnector, LastSeen: now.Add(-2 * time.Minute), FirstSeen: now.Add(-40 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: by}
	if err := app.setAgentPause(repo, "octo/watch", "octo", true); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(u, "/api/v1/launchers")
}

// #6055: closed folds carry a placeholder, not their contents, so a full
// Team page loads small; opening one asks for its body.
func TestTeamClosedFoldsFillWhenOpened(t *testing.T) {
	t.Parallel()

	site := teamRichSite(t)
	code, page := get(t, http.DefaultClient, site+"/r/acme/app/team")
	// 48 KB: the app design's Team page (#194) adds the agents as cards and
	// the lane, hours and budget pictures; the folds stay placeholders.
	if code != http.StatusOK || len(page) > 48<<10 {
		t.Fatalf("first load: %d, %d bytes (want under 48 KB)", code, len(page))
	}
	for _, id := range []string{"older-agents", "paused-agents"} {
		if !strings.Contains(page, `hx-get="/r/acme/app/team/fold?part=`+id+`" hx-trigger="toggle once"`) {
			t.Errorf("%s isn't a fold that fills when opened", id)
		}
	}
	for _, not := range []string{`aria-label="Resume octo/watch"`, `aria-label="Pause octo/agent-14"`} {
		if strings.Contains(page, not) {
			t.Errorf("a closed fold's contents are in the page: %s", not)
		}
	}
	for id, want := range map[string]string{
		"paused-agents": `aria-label="Resume octo/watch"`,
		"older-agents":  `aria-label="Pause octo/agent-14"`,
	} {
		if code, part := getHX(t, http.DefaultClient, site+"/r/acme/app/team/fold?part="+id); code != http.StatusOK || !strings.Contains(part, want) || strings.Contains(part, "<html") {
			t.Errorf("%s part: %d, lacks %q:\n%s", id, code, want, part)
		}
	}
}

// #6055: a fold the address names (?open=) still shows its contents, and
// without script the part goes to that address.
func TestTeamFoldOpenedByAddress(t *testing.T) {
	t.Parallel()

	site := teamRichSite(t)
	_, page := get(t, http.DefaultClient, site+"/r/acme/app/team?open=older-agents")
	i := strings.Index(page, `<details id="older-agents" open>`)
	if i < 0 || !strings.Contains(page[i:], `aria-label="Pause octo/agent-14"`) {
		t.Fatalf("?open=older-agents didn't open just that fold with its contents")
	}
	_, page = get(t, http.DefaultClient, site+"/r/acme/app/team?open=nonsense")
	if strings.Contains(page, ` open>`) && strings.Contains(page, `id="older-agents" open`) {
		t.Fatalf("an unknown ?open= opened a fold")
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(site + "/r/acme/app/team/fold?part=older-agents")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/team?open=older-agents#older-agents" {
		t.Fatalf("without htmx: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, _ := getHX(t, http.DefaultClient, site+"/r/acme/app/team/fold?part=nonsense"); code != http.StatusNotFound {
		t.Fatalf("an unknown part answered %d", code)
	}
}
