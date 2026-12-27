package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/replay"
)

// Test helpers shared by several test files.

// forgetPerms drops the server's kept access answers, so the next request
// asks the code host again.
func forgetPerms(app *Server) {
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
}

// holdForRefusals makes the server hold the person for too many refused
// changes, as refusedLimit fresh refusals just now would, and forgets the
// kept answers so the next change is checked fresh. It returns the time
// the refusals were made at, so a test can expect the message they give.
func holdForRefusals(s *Server, login string, id int64) time.Time {
	now := s.Now()
	times := make([]time.Time, refusedLimit)
	for i := range times {
		times[i] = now
	}
	s.permMu.Lock()
	s.perms = permsFrom(map[string]permEntry{refusedKey(login, id): {refused: times}})
	s.permMu.Unlock()
	return now
}

// postPage sends a form from the pages (same origin) and returns the
// status and body, without following a redirect.
func postPage(t *testing.T, c *http.Client, site, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// leadsTo checks that path of site answers with a redirect (303) to to.
func leadsTo(t *testing.T, c *http.Client, site, path, to string) {
	t.Helper()
	resp, err := c.Get(site + path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != to {
		t.Fatalf("%s: %d to %q, want 303 to %q", path, resp.StatusCode, resp.Header.Get("Location"), to)
	}
}

// pressSignOut presses a Sign out or Disconnect of the signed-in panel as a
// browser without script does: the answer is a redirect to the page (so a
// reload doesn't send the form again), followed here. The status returned is
// the press's own, the text the page's.
func pressSignOut(t *testing.T, c *http.Client, site string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+signOutBrowserPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSeeOther {
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, "/settings?open=signin&signed-out=") {
			t.Fatalf("redirected to %q, want its panel with signed-out=…", loc)
		}
		_, page := get(t, c, site+loc)
		return resp.StatusCode, page
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// onlyAdminsSave checks that a person with write access can't save setting
// name as value with Rules' form, and that nothing is saved.
func onlyAdminsSave(t *testing.T, name, value string) {
	t.Helper()
	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")

	v := url.Values{"repo": {"acme/app"}, "action": {saveAllAction}, "label": {"agent-ready"}, "min_agents": {"1"},
		"target_merge_hours": {"2"}, "claim_minutes": {"120"}, "handout": {"1"}, name: {value}}
	if resp, _ := sendForm(t, browser, site.URL, v); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved without admin access")
	}
}

// agentSeen notes agent name of acme/app as seen just now, on its own key.
func agentSeen(t *testing.T, app *Server, name string) {
	t.Helper()
	now := time.Now()
	if _, err := app.SeenAgents.Store.NoteAgent(t.Context(), "acme/app", agents.Agent{Name: name, Via: agents.ViaKey, FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
}

// weekReport is the text of acme/app's Report of the last 7 days, with
// usage as its saved numbers.
func weekReport(t *testing.T, usage UsageStore) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = usage
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	return html.UnescapeString(body)
}

// textAfter is page's text after start, up to end; no start on page fails.
func textAfter(t *testing.T, page, start, end string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, start)
	if !ok {
		t.Fatalf("no %s on the page:\n%s", start, page)
	}
	text, _, _ := strings.Cut(rest, end)
	return text
}
