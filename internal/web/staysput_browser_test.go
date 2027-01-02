package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// TestPagesStayPutBrowser opens Rules and Agents in a real browser
// (e2e/staysput.mjs): a value saved far down Rules leaves the page where it
// is and says so on screen, with an Undo that works there; and Rules keeps its
// contents when a small part of it answers before the page's own refresh; and a
// side panel takes the keyboard, keeps it and gives it back. Home, while the
// person's list is checked, is the full page's layout: nothing on it moves
// when the full page takes its place (#1982). It runs only with
// MERGEPACE_E2E=1 (e2e/README.md).
func TestPagesStayPutBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	team, _ := limitsLevelsSite(t)
	rules, app, _, c := signedInMergeSite(t)
	get(t, c, rules.URL+"/r/acme/app/agents")
	app.WaitTeamReads()
	panel, papp, _, _, pc := undoSite(t)
	agentSeen(t, papp, "octo/builder") // with nobody here the page shows one thing, and no rows
	home := homeWaitingSite(t)
	runE2E(t, "staysput.mjs", "E2E_PANEL_BASE="+panel.URL, "E2E_PANEL_COOKIE="+cookieLine(panel.URL, pc), "E2E_BASE="+team.srv.URL, "E2E_COOKIE="+cookieLine(team.srv.URL, team.c),
		"E2E_RULES_BASE="+rules.URL, "E2E_RULES_COOKIE="+cookieLine(rules.URL, c), "E2E_HOME_BASE="+home.URL)
}

// homeWaitingSite serves Home as it is while the person's saved list is
// checked (homeChecking) at /, and the full page that takes its place at
// /home/part, in the order the waiting page showed (keepOrder). The script
// holds the second answer back while it measures the first.
func homeWaitingSite(t *testing.T) *httptest.Server {
	t.Helper()
	s, _ := orgSite(t)
	saved := []string{"acme/web", "beta/api", "acme/app", "acme/site"}
	at := time.Now().Add(-time.Minute)
	place := func(repo string) (crumb, bool) {
		owner, _, _ := strings.Cut(repo, "/")
		return crumb{owner, "/w/" + owner}, true
	}
	full := func() orgData {
		o := orgData{Several: true, Updated: at, All: 4, Total: 4, Shown: 4, View: orgView{Show: orgShowAll, Page: 1}, Groups: []orgGroup{
			{Name: "beta", Link: "/w/beta", all: []string{"beta/api"}, Rows: []orgRow{{Name: "beta/api", Link: "/r/beta/api", hasData: true, red: true, agents: 1}}},
			{Name: "acme", Link: "/w/acme", Invite: "/w/acme/people?open=people", all: []string{"acme/app", "acme/web", "acme/site"}, Rows: []orgRow{
				{Name: "acme/app", Link: "/r/acme/app", hasData: true, needs: 2, agents: 2},
				{Name: "acme/site", Link: "/r/acme/site", hasData: true, Going: "All good", Tone: toneGreen},
				{Name: "acme/web", Link: "/r/acme/web", hasData: true, Going: "All good", Tone: toneGreen}}},
		}}
		keepOrder(&o, saved)
		return o
	}
	mux := http.NewServeMux()
	mux.Handle("/static/", s.Handler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		o := homeChecking(orgViewOf(r.URL.Query()), repoList{repos: saved, saved: true, rereading: true, at: at}, place)
		o.Several = true
		s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Your workspaces", Repos: saved, Org: &o}))
	})
	mux.HandleFunc("GET /home/part", func(w http.ResponseWriter, r *http.Request) {
		o := full()
		s.render(w, "home", "org", s.page(r, pageData{Repos: saved, Org: &o}))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}
