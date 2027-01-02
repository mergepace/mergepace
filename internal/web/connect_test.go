package web

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// The "Claude Code, in the cloud" section shows only when task routing is on.
func TestConnectCloudSectionNeedsAPI(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	for _, on := range []bool{true, false} {
		store, _ := lease.Open("")
		cfg := config.Default()
		app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if on {
			app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
			app.APIToken = "shared"
		}
		srv := serveApp(t, app)
		code, body := getTeam(t, srv.Client(), srv.URL+"/r/acme/app/agents")
		srv.Close()
		if code != 200 {
			t.Fatalf("api on=%v: status %d", on, code)
		}
		// In the cloud: one routine Mergepace starts, or GitHub's events,
		// whose steps say routine, not task.
		for _, way := range []string{"Make one routine on claude.ai", "start it on GitHub events", `id="routine-line"`, "In each routine, open the menu"} {
			if got := strings.Contains(body, way); got != on {
				t.Errorf("api on=%v: %q shown = %v", on, way, got)
			}
		}
		// The steps are on the page itself; no link to the project's
		// private repository (#1881).
		if strings.Contains(body, "claude-code-github.md") || strings.Contains(body, privateRepo) {
			t.Errorf("api on=%v: section links to docs people can't open", on)
		}
	}
}
