package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// #3050, #3310: each connection's Change form holds Remove, which asks
// first and lists what stops, role by role. An admin's press removes it as
// the API does (event recorded), over htmx the row's place says so, and
// without script the Agents page loads. Write access is refused and sees no
// Change; a key can't use the page address.
func TestAgentsLauncherRemove(t *testing.T) {
	t.Parallel()
	site, app, _, browser, set := runsAsSite(t)
	exists := func(id string) bool {
		t.Helper()
		_, found, err := app.findLauncher(context.Background(), "acme/app", id)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	const path = "/r/acme/app/agents/launcher-remove"

	// The row has Change, not Remove; Remove is in the form Change loads.
	_, body := getTeam(t, browser, site.URL+"/r/acme/app/agents")
	// Change loads on a toggle, a click on its summary, or when it is
	// already open at load, so it never stays on Loading (#61); Remove is
	// also on the row itself, a plain form that needs no panel.
	if !strings.Contains(body, `hx-get="/r/acme/app/agents/launcher-change?launcher=l-3"`) || !strings.Contains(body, `hx-trigger="toggle once, click from:find summary once"`) {
		t.Errorf("the row doesn't offer Change that loads on every way of opening it")
	}
	// Remove arrives when the row's More fold opens, not with the page (#61).
	if strings.Contains(body, `action="`+path+`"`) || !strings.Contains(body, `hx-get="/r/acme/app/agents/launcher-more?launcher=l-3" hx-trigger="toggle from:closest details once, click from:closest details once" hx-sync="this:drop"`) {
		t.Errorf("the row doesn't load its Remove when More is opened")
	}
	if code, part := getHX(t, browser, site.URL+"/r/acme/app/agents/launcher-more?launcher=l-3"); code != http.StatusOK || !strings.Contains(part, `action="`+path+`"`) || !strings.Contains(part, `id="remove-l-3"`) {
		t.Errorf("More's Remove, without the Change panel: %d\n%s", code, part)
	}
	for id, wants := range map[string][]string{
		"l-3": {"Builders stop starting: no other connection starts them.", "Runs already going finish."},
		"l-1": {"Reviewers stop starting through it; 1 other connection still starts them."},
	} {
		code, form := getHX(t, browser, site.URL+"/r/acme/app/agents/launcher-change?launcher="+id)
		form = html.UnescapeString(form)
		if code != http.StatusOK || !strings.Contains(form, `action="`+path+`"`) || !strings.Contains(form, "Remove this connection") {
			t.Fatalf("%s's form: %d\n%s", id, code, form)
		}
		for _, w := range wants {
			if !strings.Contains(form, w) {
				t.Errorf("%s's Remove lacks %q", id, w)
			}
		}
	}
	if strings.Contains(body, "delete its scheduled task or close it where it runs") {
		t.Error("the old hint is still on the page")
	}

	if code, _ := postPage(t, browser, site.URL, path, url.Values{"launcher": {"l-9"}}); code != http.StatusNotFound {
		t.Fatalf("unknown launcher: %d", code)
	}

	// Write access only: refused, nothing removed, no button.
	set("write")
	if code, _ := postPage(t, browser, site.URL, path, url.Values{"launcher": {"l-1"}}); code != http.StatusForbidden || !exists("l-1") {
		t.Fatalf("write access: %d, exists %v", code, exists("l-1"))
	}
	_, body = getTeam(t, browser, site.URL+"/r/acme/app/agents")
	if strings.Contains(body, path) || strings.Contains(body, "/agents/launcher-change") {
		t.Error("a person without admin access sees Remove or Change")
	}
	if _, form := getHX(t, browser, site.URL+"/r/acme/app/agents/launcher-change?launcher=l-1"); strings.Contains(form, path) || !strings.Contains(form, "Only the admins") {
		t.Errorf("a person without admin access gets the form:\n%s", form)
	}
	if code, part := getHX(t, browser, site.URL+"/r/acme/app/agents/launcher-more?launcher=l-1"); code != http.StatusOK || strings.Contains(part, path) {
		t.Errorf("a person without admin access gets Remove: %d\n%s", code, part)
	}
	set("admin")

	// A key on the page address.
	req, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader("launcher=l-1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized) || !exists("l-1") {
		t.Fatalf("a key: %d, exists %v", resp.StatusCode, exists("l-1"))
	}

	// Over htmx: the row's place says what stopped.
	hx, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader("launcher=l-3"))
	hx.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hx.Header.Set("Origin", site.URL)
	hx.Header.Set("HX-Request", "true")
	resp, err = browser.Do(hx)
	if err != nil {
		t.Fatal(err)
	}
	buf := new(strings.Builder)
	b := make([]byte, 4096)
	for n, _ := resp.Body.Read(b); n > 0; n, _ = resp.Body.Read(b) {
		buf.Write(b[:n])
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(html.UnescapeString(buf.String()), "Mergepace stops starting builder agents through this connection.") || exists("l-3") {
		t.Fatalf("htmx remove: %d %q, exists %v", resp.StatusCode, buf.String(), exists("l-3"))
	}
	var recorded bool
	for _, e := range app.Events.Recent("acme/app", 50) {
		if e.Kind == events.LauncherRemoved && e.Launcher == "l-3" && e.Agent == "octo" {
			recorded = true
		}
	}
	if !recorded {
		t.Error("the removal isn't recorded with who pressed")
	}

	// Without script: back to the Agents page, the row gone.
	if code, _ := postPage(t, browser, site.URL, path, url.Values{"launcher": {"l-1"}}); code != http.StatusSeeOther || exists("l-1") {
		t.Fatalf("remove: %d, exists %v", code, exists("l-1"))
	}
	if !exists("l-2") {
		t.Error("another launcher went too")
	}
}
