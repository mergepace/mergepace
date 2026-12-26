package web

import (
	"context"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// sizedStarts is startsDB with the sizes Mergepace reads from usage
// reports (#1395).
type sizedStarts struct {
	*startsDB
	read map[string]string
}

func (d *sizedStarts) TiersRead(context.Context, []string) (map[string]string, error) {
	return d.read, nil
}

// #1395: the agent plan counts a connection with no saved size by the size
// Mergepace reads for it.
func TestAgentPlanUsesReadSizes(t *testing.T) {
	t.Parallel()
	app, _, fl := launcherServer(t)
	fl.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "made", Role: launcher.RoleBuilder}
	app.Launch.Store = &lighterDB{fakeLaunchers: fl, read: map[string]string{"l-1": "strong"}}
	agents, _ := app.launchersAndTiers(context.Background(), "acme/app")
	if len(agents) != 1 || len(agents[0].Tiers) != 1 || agents[0].Tiers[0] != "strong" {
		t.Fatalf("plan agents %+v, want one builder covering strong", agents)
	}
}

// #1395: Setup's reviewer button names a connection by the size read.
func TestReviewerButtonUsesReadSizes(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := runsAsSite(t)
	l := db.saved["l-1"]
	l.Tier = ""
	db.saved["l-1"] = l
	app.Launch.Store = &sizedStarts{startsDB: db, read: map[string]string{"l-1": "strong"}}
	code, body := postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil)
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), "Done: Reviewer connection · strong now runs as octo") {
		t.Fatalf("press: %d\n%s", code, body)
	}
}
