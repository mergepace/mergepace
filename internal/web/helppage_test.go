package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/help/helptest"
)

// helpAt is when the lines say they were done; only drawn, never compared
// with a clock.
var helpAt = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// helpActs is the operator log in memory, for the web's wiring of Help
// from Mergepace.
type helpActs struct {
	*fakeLaunchers
	*helptest.Acts
}

// Help from Mergepace on the server: octo sees what was done in their own
// account's workspace, never in acme's, which they can open but aren't an
// admin of; the line names no operator; Settings links to the page; and
// it works with reports off (#865).
func TestHelpFromMergepaceWiring(t *testing.T) {
	t.Setenv(help.ReportsEnv, "")
	t.Setenv(help.SupportEnv, "")
	base := fakeOAuth(t)
	t.Cleanup(base.Close)
	// fakeOAuth, with octo's own account's repository listed beside acme's.
	mine := githubtest.Routes{"/user/installations/7/repositories": `{"repositories":[{"full_name":"acme/app"},{"full_name":"octo/tools"}]}`}
	proxy := githubtest.Proxy(base)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := mine[r.URL.Path]; ok {
			mine.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	db := &helpActs{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, Acts: &helptest.Acts{Lines: map[string][]store.WorkspaceAct{
		"octo": {{ID: 1, At: helpAt, What: "Paused the workspace", Why: "Runs failing for hours."}},
		"acme": {{ID: 2, At: helpAt, What: "Blocked the workspace", Why: "acme's secret reason"}},
	}}}
	site, _, _ := signinAppWith(t, gh, func(app *Server, _ *auth.Sessions) { app.Launch.Store = db })
	browser, _ := signIn(t, site, "good")

	code, body := getStatus(t, browser, site.URL+help.FromPath)
	for _, want := range []string{"<h1>Help from Mergepace</h1>", "What whoever runs this server did in octo", "Whoever runs this server paused the workspace.", "“Runs failing for hours.”"} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("code %d: %q missing in %.2000s", code, want, body)
		}
	}
	for _, never := range []string{"acme&#39;s secret reason", "acme's secret reason", "Blocked the workspace", "in acme", "Your reports"} {
		if strings.Contains(body, never) {
			t.Errorf("%q shown in %.2000s", never, body)
		}
	}
	if asked := db.Asked(); len(asked) != 1 || asked[0] != "octo" {
		t.Errorf("lines read: %q, want octo's only", asked)
	}
	// Settings has it in its row Help, whose panel lists it.
	if _, body := getStatus(t, browser, site.URL+"/settings"); !strings.Contains(body, `href="/settings?open=help"`) {
		t.Errorf("no way to it on Settings in %.2000s", body)
	}
	if _, body := getStatus(t, browser, site.URL+"/settings?open=help"); !strings.Contains(panelOf(body), `href="`+help.FromPath+`"`) {
		t.Errorf("no link in Settings' help in %.2000s", panelOf(body))
	}
	// Signed out: how to sign in, and nothing about any workspace.
	code, body = getStatus(t, noFollowT(t), site.URL+help.FromPath)
	if strings.Contains(body, "paused the workspace") || strings.Contains(body, "did in octo") {
		t.Errorf("signed out: code %d, %.800s", code, body)
	}
}
