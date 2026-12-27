package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// hxRulesPost posts a form as htmx does from the Rules page's Save: it
// targets the page body (HX-Target), and does not follow a redirect.
func hxRulesPost(t *testing.T, c *http.Client, site, path string, v url.Values) (*http.Response, string) {
	t.Helper()
	return hxBodyPost(t, c, site, path, rulesBodyID, v)
}

// hxBodyPost is a press that swaps the page's body, the element called target.
func hxBodyPost(t *testing.T, c *http.Client, site, path, target string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", target)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}
