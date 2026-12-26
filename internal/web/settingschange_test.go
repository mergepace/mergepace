package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// pressSettings presses a ".mergepace.yml change" button as the signed-in
// person and answers the redirect, not the page it leads to.
func pressSettings(t *testing.T, browser *http.Client, site, change string) (int, string) {
	t.Helper()
	c := *browser
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u := site + "/r/acme/app/settings-change?change=" + change + "&back=" + url.QueryEscape("/settings?repo=acme/app&open=setup")
	req, _ := http.NewRequest(http.MethodPost, u, nil)
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// #3024: one press opens the pull request, merged into the file that is
// already there, and takes the person to it; pressed again, the same one.
func TestSettingsChangeOpensThePullRequest(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	old := "# Our rules\nmerge:\n  # keep\n  preset: careful # why\n"
	f := newFakeChanges(map[string]string{config.FileName: old})
	app.ChangeHost = f
	code, to := pressSettings(t, browser, site.URL, "start-event")
	if code != http.StatusSeeOther || to != "https://github.com/acme/app/pull/41" {
		t.Fatalf("press: %d %q", code, to)
	}
	got := f.file("mergepace/start-event", config.FileName)
	for _, want := range []string{"# Our rules", "# keep", "preset: careful # why", "start_event: true"} {
		if !strings.Contains(got, want) {
			t.Errorf("the pull request's file lacks %q:\n%s", want, got)
		}
	}
	if f.file("main", config.FileName) != old {
		t.Error("the default branch was written")
	}
	if code, to = pressSettings(t, browser, site.URL, "start-event"); code != http.StatusSeeOther || to != "https://github.com/acme/app/pull/41" {
		t.Fatalf("again: %d %q", code, to)
	}
}

// No file yet: the pull request adds it with just the lines. A setting
// already on needs no pull request.
func TestSettingsChangeNoFileAndAlreadyOn(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	if code, to := pressSettings(t, browser, site.URL, "create-label"); code != http.StatusSeeOther || !strings.HasSuffix(to, "/pull/41") {
		t.Fatalf("press: %d %q", code, to)
	}
	if got := f.file("mergepace/create-label", config.FileName); got != config.CreateLabelLines {
		t.Fatalf("new file: %q", got)
	}
	f = newFakeChanges(map[string]string{config.FileName: "alerts:\n  issue: true\n"})
	app.ChangeHost = f
	code, to := pressSettings(t, browser, site.URL, "status-issue")
	if code != http.StatusSeeOther || to != "/settings?repo=acme/app&open=setup" || len(f.written()) != 0 {
		t.Fatalf("already on: %d %q %q", code, to, f.written())
	}
}

// A value the person set is never changed, a file that can't be read is
// never guessed at, and a refused write says so: the redirect carries why.
func TestSettingsChangeFallsBack(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	for name, tc := range map[string]struct {
		file, why string
		refuse    int
	}{
		"another value": {file: "launch:\n  start_event: false\n", why: "now=false&why=set"},
		"invalid yaml":  {file: "launch: [oops\n", why: "why=yaml"},
		"no write":      {file: "merge: {}\n", why: "why=write", refuse: http.StatusForbidden},
	} {
		f := newFakeChanges(map[string]string{config.FileName: tc.file})
		f.refuse = tc.refuse
		app.ChangeHost = f
		code, to := pressSettings(t, browser, site.URL, "start-event")
		u, _ := url.Parse(to)
		if code != http.StatusSeeOther || u.Path != "/settings" || u.Query().Get("open") != "setup" || !strings.Contains(u.RawQuery, "change=start-event") || !strings.Contains(u.RawQuery, tc.why) {
			t.Errorf("%s: %d %q", name, code, to)
		}
		if f.file("main", config.FileName) != tc.file {
			t.Errorf("%s: the default branch was written", name)
		}
		for _, w := range f.written() {
			if strings.HasPrefix(w, "put") && tc.refuse == 0 {
				t.Errorf("%s: wrote %q", name, w)
			}
		}
	}
}

// Only admins press it, and "back" never leaves the repository's pages.
func TestSettingsChangeAdminsOnlyAndBack(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "write", nil, "", 20, 12, 12)
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	if code, _ := pressSettings(t, browser, site.URL, "start-event"); code != http.StatusForbidden || len(f.written()) != 0 {
		t.Fatalf("a writer pressed: %d %q", code, f.written())
	}
	for back, want := range map[string]string{
		"/":                                   "/",
		"/r/acme/app/agents?x=1":              "/r/acme/app/agents?x=1",
		"https://evil.example/":               "/settings?repo=acme/app&open=setup",
		"//evil.example":                      "/settings?repo=acme/app&open=setup",
		"/r/acme/app//evil.example":           "/settings?repo=acme/app&open=setup",
		"/settings?repo=other/app&open=setup": "/settings?repo=acme/app&open=setup",
	} {
		if got := settingsBack("acme/app", back); got != want {
			t.Errorf("back %q: %q, want %q", back, got, want)
		}
	}
	if code, _ := pressSettings(t, browser, site.URL, "nonsense"); code != http.StatusBadRequest {
		t.Errorf("unknown change: %d", code)
	}
}

// An htmx press (the buttons post with hx-post) is sent on with
// HX-Redirect, so the browser leaves for the pull request on the code host.
func TestSettingsChangeHTMXPressRedirects(t *testing.T) {
	t.Parallel()
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 12, 12)
	app.ChangeHost = newFakeChanges(map[string]string{config.FileName: "merge:\n  preset: careful\n"})
	u := site.URL + "/r/acme/app/settings-change?change=start-event&back=" + url.QueryEscape("/settings?repo=acme/app&open=setup")
	req, _ := http.NewRequest(http.MethodPost, u, nil)
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("HX-Redirect"); resp.StatusCode != http.StatusOK || got != "https://github.com/acme/app/pull/41" {
		t.Fatalf("htmx press: %d, HX-Redirect %q", resp.StatusCode, got)
	}
}
