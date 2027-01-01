package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// The Add an agent panel, opened from the first setup, leads back to step 2
// and, once an agent is connected, on to "how careful"; opened any other
// way it has neither.
func TestAddAgentPanelFromFirstSetup(t *testing.T) {
	t.Parallel()

	site, app, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	code, _, body := panelHX(t, browser, site.URL, http.MethodGet, "/r/acme/app/panel/addagent?from=start", nil)
	if code != http.StatusOK || !strings.Contains(body, "Back to step 2") || strings.Contains(body, "Next: how careful") {
		t.Fatalf("no agent connected yet: %d\n%s", code, body)
	}
	app.Events.Add(events.Event{At: app.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1"})
	if _, _, body := panelHX(t, browser, site.URL, http.MethodGet, "/r/acme/app/panel/addagent?from=start", nil); !strings.Contains(body, `href="/start?repo=acme%2Fapp&step=careful">Next: how careful`) {
		t.Fatalf("an agent is connected\n%s", body[:min(len(body), 1500)])
	}
	if _, _, body := panelHX(t, browser, site.URL, http.MethodGet, "/r/acme/app/panel/addagent", nil); strings.Contains(body, "Back to step 2") {
		t.Fatalf("opened from elsewhere\n%s", body)
	}
}
