package web

import (
	"os"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
)

// TestPagesStayPutBrowser opens Rules and Agents in a real browser
// (e2e/staysput.mjs): a value saved far down Rules leaves the page where it
// is and says so on screen, with an Undo that works there; and Rules keeps its
// contents when a small part of it answers before the page's own refresh; and a
// side panel takes the keyboard, keeps it and gives it back. It
// runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestPagesStayPutBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	team, _ := limitsLevelsSite(t)
	rules, app, _, c := signedInMergeSite(t)
	app.rulesFlights.keep = -1
	app.rulesWait = noWait // the first answer is the saved rules, which ask for the rest
	get(t, c, rules.URL+"/r/acme/app/agents")
	app.WaitTeamReads()
	panel, papp, _, _, pc := undoSite(t)
	if _, err := papp.SeenAgents.Store.NoteAgent(t.Context(), "acme/app", agents.Agent{Name: "octo/builder", Via: agents.ViaKey, FirstSeen: time.Now(), LastSeen: time.Now()}); err != nil {
		t.Fatal(err) // with nobody here the page shows one thing, and no rows
	}
	runE2E(t, "staysput.mjs", "E2E_PANEL_BASE="+panel.URL, "E2E_PANEL_COOKIE="+cookieLine(panel.URL, pc), "E2E_BASE="+team.srv.URL, "E2E_COOKIE="+cookieLine(team.srv.URL, team.c),
		"E2E_RULES_BASE="+rules.URL, "E2E_RULES_COOKIE="+cookieLine(rules.URL, c))
}
