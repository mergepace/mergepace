package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// #4136: a launcher's row is named by what it starts, has one pill and one
// visible action (Test); Pause and Change sit folded under More.
func TestLauncherRowsFoldPauseAndChange(t *testing.T) {
	t.Parallel()

	_, u, db := launcherServer(t)
	const repo = "acme/app"
	for _, id := range []string{"l-a", "l-b", "l-c", "l-d", "l-e", "l-f", "l-g", "l-h"} {
		role := launcher.RoleBuilder
		if id > "l-d" {
			role = launcher.RoleReviewer
		}
		db.saved[id] = launcher.Launcher{ID: id, Repo: repo, Kind: "made", Role: role}
	}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	// Each connection is one row in a panel: all under Connections, and those
	// that start a job in that job's own. The page draws none.
	const row = `<div class="agent-row" id="launcher-`
	_, page := get(t, http.DefaultClient, site+"/r/acme/app/agents")
	if n := strings.Count(page, row); n != 0 {
		t.Errorf("the page draws %d launcher rows beside its panels", n)
	}
	for _, id := range []string{"builders", "reviewers"} {
		if n := strings.Count(getPanel(t, http.DefaultClient, site, id), row); n != 4 {
			t.Errorf("%d launcher rows under %s, want its 4", n, id)
		}
	}
	parts := strings.Split(getPanel(t, http.DefaultClient, site, "connections"), row)
	if len(parts) != 9 {
		t.Fatalf("%d launcher rows, want 8", len(parts)-1)
	}
	var rows []string
	for _, p := range parts[1:] {
		more := strings.Index(p, `<details class="conn-more">`)
		if more < 0 {
			t.Fatalf("no More fold:\n%s", p)
		}
		end := strings.Index(p, "\n  </div>")
		if end < more {
			t.Fatalf("row doesn't end:\n%s", p)
		}
		rows = append(rows, p[:end])
	}
	for _, r := range rows {
		if n := strings.Count(r, `class="ui-pill`); n != 1 {
			t.Errorf("%d pills in a launcher row, want 1:\n%s", n, r)
		}
		visible := regexp.MustCompile(`(?s)<details class="conn-more">.*`).ReplaceAllString(r, "")
		if n := strings.Count(visible, "<button"); n != 1 || !strings.Contains(visible, ">Test</button>") {
			t.Errorf("a launcher row shows %d buttons outside More, want only Test:\n%s", n, visible)
		}
		more := r[strings.Index(r, `<details class="conn-more">`):]
		if !strings.Contains(more, ">Pause</button>") || !strings.Contains(more, "Change<span") {
			t.Errorf("Pause and Change aren't under More:\n%s", more)
		}
	}
}
