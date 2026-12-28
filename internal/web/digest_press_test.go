package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// #2982: the digest card's Save, Send a test and Stop sending swap only the
// card: the answer is the card alone (200, never kept: it may show the
// signing secret once), a refused press says why inside it.
func TestDigestPressSwapsOnlyTheCard(t *testing.T) {
	t.Parallel()
	srv, _, db, c, _, recv := digestSite(t)
	_, page := get(t, c, srv.URL+"/settings?repo=acme/app&open=told")
	if want := `hx-post="/r/acme/app/digest/settings" hx-target="#digest" hx-swap="outerHTML" hx-sync="this:drop" action="/r/acme/app/digest/settings" data-browser-zone>`; !strings.Contains(page, want) {
		t.Fatalf("the digest form isn't swapped in place:\n%s", page)
	}
	press := func(v url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/digest/settings", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "digest")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	cardOnly := func(resp *http.Response, b string) bool {
		return isPartialAnswer(resp, b, `<section class="card settings" id="digest"`)
	}
	resp, b := press(url.Values{"action": {"save"}, "option:url": {"https://10.0.0.1/x"}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}})
	if !cardOnly(resp, b) || !strings.Contains(b, "private or local address") || len(db.rows) != 0 {
		t.Fatalf("refused: %d\n%s", resp.StatusCode, b)
	}
	resp, b = press(url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}})
	if !cardOnly(resp, b) || !strings.Contains(b, "Mergepace shows it only this once") || !strings.Contains(b, `id="digest-secret"`) {
		t.Fatalf("save: %d\n%s", resp.StatusCode, b)
	}
	resp, b = press(url.Values{"action": {"test"}})
	if !cardOnly(resp, b) || !strings.Contains(b, "Sent a test message") {
		t.Fatalf("test: %d\n%s", resp.StatusCode, b)
	}
	resp, b = press(url.Values{"action": {"remove"}})
	if !cardOnly(resp, b) || !strings.Contains(b, "The daily message is off") || len(db.rows) != 0 {
		t.Fatalf("stop: %d\n%s", resp.StatusCode, b)
	}
}
