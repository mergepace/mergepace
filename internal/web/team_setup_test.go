package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// #2993: "Set up my team" offers Setup's "Add the usage report" as its
// usage step while runs don't report, posting to the same address.
func TestSetUpMyTeamOffersUsageReport(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	app.ChangeHost = newFakeChanges(map[string]string{})
	_, b := getTeam(t, browser, site.URL+"/r/acme/app/agents?team=small_team")
	inOrder(t, b, "What it costs:", "Usage reports", `action="/r/acme/app/setup/usage-report"`, ">Add the usage report</button>", ">Save</button>")
	// Pressed there: the step answers in place with the pull request.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/setup/usage-report", strings.NewReader("from=team"))
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := string(pb); resp.StatusCode != http.StatusOK || !strings.HasPrefix(got, `<div class="agent-row" id="team-usage">`) ||
		!strings.Contains(got, `pull request #41 ↗</a>. Merge it on GitHub.`) {
		t.Fatalf("pressed on the team: %d\n%s", resp.StatusCode, got)
	}
	// Reported enough: no usage step.
	site, app, browser = usageSetupApp(t, "admin", nil, "", 20, 20, 0)
	app.ChangeHost = newFakeChanges(map[string]string{})
	if _, b = getTeam(t, browser, site.URL+"/r/acme/app/agents?team=small_team"); strings.Contains(b, "Add the usage report") {
		t.Fatalf("usage step on a done row:\n%s", b)
	}
}
