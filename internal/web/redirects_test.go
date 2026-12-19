package web

import (
	"net/http"
	"testing"
)

// Old addresses go to the app's new pages (docs/design/app, "Getting
// around"). The ones whose new page isn't built yet (the Work board, the
// task page, Settings) move with that page's issue (#191, #192, #198).
func TestOldRoutesRedirect(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	c := noFollow()
	for from, to := range map[string]string{
		"/r/acme/app":            "/r/acme/app/today",
		"/r/acme/app?x=1":        "/r/acme/app/today?x=1",
		"/r/acme/app/agents":     "/r/acme/app/team",
		"/r/acme/app/agents?x=1": "/r/acme/app/team?x=1",
	} {
		resp, err := c.Get(site.URL + from)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusMovedPermanently && resp.StatusCode != http.StatusSeeOther {
			t.Errorf("%s: %d, want a redirect", from, resp.StatusCode)
			continue
		}
		if got := resp.Header.Get("Location"); got != to {
			t.Errorf("%s goes to %q, want %q", from, got, to)
		}
	}
}
