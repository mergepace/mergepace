package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
)

// The repository pages' addresses (UI redesign, new work item 17): one per
// tab, with the old addresses leading to them.

func TestOldAddressesRedirect(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.mu.Lock()
	app.jobs["j1"] = &job{ID: "j1", Repo: "acme/app", Days: 14, Started: time.Now(), Done: true, Progress: "Done"}
	app.mu.Unlock()
	c := noFollow()
	for from, to := range map[string]string{
		"/r/acme/app/history":                                             "/r/acme/app/report",
		"/r/acme/app/history?days=3":                                      "/r/acme/app/report?days=3",
		"/r/acme/app/history?days=14&x=1":                                 "/r/acme/app/report?days=14&x=1",
		"/r/acme/app/settings":                                            "/r/acme/app/rules",
		"/r/acme/app/settings?saved=1":                                    "/r/acme/app/rules?saved=settings",
		"/r/acme/app/settings?cleared=1":                                  "/r/acme/app/rules?cleared=1",
		"/r/acme/app/settings/merge":                                      "/r/acme/app/rules",
		"/r/acme/app/settings/merge?saved=1":                              "/r/acme/app/rules?saved=rules",
		"/r/acme/app/settings/merge?required=1":                           "/r/acme/app/rules?required=1",
		"/r/acme/app/settings/merge?pr=42":                                "/r/acme/app/rules?pr=42",
		"/r/acme/app/settings/merge?pr=42&saved=1":                        "/r/acme/app/rules?pr=42&saved=rules",
		"/connect?repo=acme/app":                                          "/r/acme/app/agents",
		"/connect?repo=" + url.QueryEscape("https://github.com/acme/app"): "/r/acme/app/agents",
		"/connect":                 "/",
		"/connect?repo=not+a+repo": "/",
		"/agents?repo=acme/app":    "/r/acme/app/agents",
		"/replay/j1":               "/r/acme/app/report?days=14",
	} {
		resp, err := c.Get(site.URL + from)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != to {
			t.Errorf("%s: %d %q, want 302 to %q", from, resp.StatusCode, resp.Header.Get("Location"), to)
		}
	}
	// A replay's status and data stay where they are.
	for _, path := range []string{"/replay/j1/status", "/replay/j1/json"} {
		if code, _ := get(t, c, site.URL+path); code != http.StatusOK && code != http.StatusNotFound {
			t.Errorf("%s: %d", path, code)
		}
	}
	if code, _ := get(t, c, site.URL+"/replay/j1/status"); code != http.StatusOK {
		t.Errorf("/replay/j1/status: %d, want 200", code)
	}
	if code, _ := get(t, c, site.URL+"/replay/nope"); code != http.StatusNotFound {
		t.Errorf("unknown replay: %d, want 404", code)
	}
}

func TestRepositoryTabs(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	c := noFollow()
	tabs := []struct{ name, href string }{{"Today", "/r/acme/app/today"}, {"Work", "/r/acme/app/tasks"}, {"Agents", "/r/acme/app/agents"}, {"Merging", "/r/acme/app/merging"}}
	for _, tc := range []struct{ path, current, h1 string }{
		{"/r/acme/app/today", "Today", ""},
		{"/r/acme/app/merging", "Merging", "Merging"},
		{"/r/acme/app/agents", "Agents", "Agents"},
		{"/r/acme/app/report", "", "Report"},
	} {
		code, body := get(t, c, site.URL+tc.path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", tc.path, code, body)
		}
		h1 := `<h1>` + tc.h1 + `</h1>`
		if tc.h1 == "" {
			h1 = `<h1` // Today: the answer card is the h1 (docs/design/app, "Today")
		}
		for _, want := range []string{h1, `href="https://github.com/acme/app" rel="noopener noreferrer">Open on GitHub ↗</a>`, `<nav aria-label="Repository">`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %s", tc.path, want)
			}
		}
		if strings.Count(body, "<h1") != 1 {
			t.Errorf("%s: %d <h1>, want 1", tc.path, strings.Count(body, "<h1"))
		}
		nav := body[strings.Index(body, `<nav aria-label="Repository">`):]
		nav = nav[:strings.Index(nav, "</nav>")]
		for _, tab := range tabs {
			cur := `<a href="` + tab.href + `" aria-current="page">` + tab.name + `</a>`
			plain := `<a href="` + tab.href + `" >` + tab.name + `</a>`
			if tab.name == tc.current {
				if !strings.Contains(nav, cur) {
					t.Errorf("%s: %s isn't the current tab:\n%s", tc.path, tab.name, nav)
				}
			} else if !strings.Contains(nav, plain) {
				t.Errorf("%s: no plain %s tab:\n%s", tc.path, tab.name, nav)
			}
		}
		if tc.current == "" && strings.Contains(nav, "aria-current") {
			t.Errorf("%s: a tab is current:\n%s", tc.path, nav)
		}
	}
	// Each page links to the new addresses only (the shared header, in
	// layout.html, changed in #32).
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/merging", "/r/acme/app/agents", "/r/acme/app/report"} {
		_, body := get(t, c, site.URL+path)
		body = mainOf(body)
		for _, old := range []string{`href="/r/acme/app/settings`, `/history`, `href="/connect`, `action="/r/acme/app/settings/merge"` + ` method="get"`} {
			if strings.Contains(body, old) {
				t.Errorf("%s still links to %s", path, old)
			}
		}
	}
	// The Overview links to the Report, which has every section.
	if _, body := get(t, c, site.URL+"/r/acme/app/today"); !strings.Contains(body, `href="/r/acme/app/report?days=7"`) || strings.Contains(body, "report/part") {
		t.Error("Overview doesn't link to the Report, or loads a summary of it")
	}
	if _, body := getReport(t, c, site.URL+"/r/acme/app/report?days=3"); !strings.Contains(body, `hx-get="/r/acme/app/report/part?days=3&amp;full=1"`) {
		t.Error("Report doesn't load the full report for 3 days")
	}
}

func TestReportPart(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.mu.Lock()
	app.jobs["j1"] = &job{ID: "j1", Repo: "acme/app", Days: 7, Started: time.Now(), Done: true, Progress: "Done", Report: &replay.Report{DefaultBranch: "main"}}
	app.mu.Unlock()
	c := noFollow()
	_, summary := get(t, c, site.URL+"/r/acme/app/report/part?days=7")
	if !strings.Contains(summary, `href="/r/acme/app/report?days=7">Full report</a>`) || strings.Contains(summary, "Download as JSON") {
		t.Errorf("summary part:\n%s", summary)
	}
	_, full := get(t, c, site.URL+"/r/acme/app/report/part?days=7&full=1")
	if !strings.Contains(full, `id="report-body"`) || !strings.Contains(full, `id="feature-rp1"`) || strings.Contains(full, "Full report") {
		t.Errorf("full part:\n%s", full)
	}
}

func TestHomeAlwaysLists(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	c := noFollow()
	u, _ := url.Parse(site.URL)
	c.Jar.SetCookies(u, []*http.Cookie{{Name: lastRepoCookie, Value: "acme/app"}})
	// Opening a repository remembers it; home still shows the list.
	get(t, c, site.URL+"/r/acme/app/today")
	code, body := get(t, c, site.URL+"/")
	if code != http.StatusOK || !strings.Contains(body, "<h1>All repositories</h1>") {
		t.Fatalf("home with a remembered repository: %d\n%s", code, body)
	}
}

func TestFormTooLarge(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	for _, path := range []string{"/r/acme/app/settings", "/r/acme/app/settings/merge"} {
		req, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader("label="+strings.Repeat("x", 300<<10)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site.URL)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(b), "The form is too large. Reload the page and try again.") {
			t.Errorf("%s: %d %q", path, resp.StatusCode, b)
		}
	}
}

func TestEscapedAPIAddressIsNotFound(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/api%2Fv1%2Fnext", http.StatusNotFound},
		{http.MethodGet, "/api%2Fv1%2Fnext", http.StatusNotFound},
		{http.MethodGet, "/api/v1/next", http.StatusMethodNotAllowed},
	} {
		req, _ := http.NewRequest(tc.method, site.URL+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		err = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != tc.want || err != nil {
			t.Errorf("%s %s: %d (%v), want %d", tc.method, tc.path, resp.StatusCode, err, tc.want)
		}
	}
}

// Review on 120cd9b, finding 1: ?days= takes a whole number from 1 to 30
// (so a replay started with another period lands on its own report), and 7
// otherwise.
func TestReportDays(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.mu.Lock()
	app.jobs["j5"] = &job{ID: "j5", Repo: "acme/app", Days: 5, Started: time.Now(), Progress: "Reading"}
	app.mu.Unlock()
	c := noFollow()
	for q, want := range map[string]int{"5": 5, "3": 3, "14": 14, "30": 30, "1": 7, "10": 7, "0": 7, "31": 7, "x": 7, "-3": 7, "": 7} {
		_, report := getReport(t, c, site.URL+"/r/acme/app/report?days="+q)
		if !strings.Contains(report, fmt.Sprintf(`hx-get="/r/acme/app/report/part?days=%d&amp;full=1`, want)) {
			t.Errorf("report?days=%s: want the last %d days", q, want)
		}
		// The Overview has no history of its own: the week's numbers are on
		// the Report (#2928).
		_, overview := get(t, c, site.URL+"/r/acme/app?days="+q)
		if strings.Contains(overview, "report/part") {
			t.Errorf("overview ?days=%s loads a report summary", q)
		}
	}
	resp, err := c.Get(site.URL + "/replay/j5")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || to != "/r/acme/app/report?days=5" {
		t.Errorf("/replay/j5: %d %q, want 302 to /r/acme/app/report?days=5", resp.StatusCode, to)
	}
}

// An Overview left open across a deploy still polls the old history
// address: it gets the report part, not the whole page.
func TestOldHistoryPoll(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	req, _ := http.NewRequest(http.MethodGet, site.URL+"/r/acme/app/history?days=7&full=1", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || to != "/r/acme/app/report/part?days=7&full=1" {
		t.Fatalf("htmx poll: %d %q, want 302 to the report part", resp.StatusCode, to)
	}
}
