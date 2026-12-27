package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// pickChange posts a pick of answer name from Change who may merge
// (page=change) with version v, plus extra fields.
func pickChange(t *testing.T, c *http.Client, site, name, v string, extra ...string) (*http.Response, string) {
	t.Helper()
	f := url.Values{"action": {"answer:" + name}, "v": {v}, "page": {changeMergePage}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return sendMerge(t, c, site, f)
}

// htmlText is s as the page writes it.
func htmlText(s string) string { return html.EscapeString(s) }

// changePreview is the page's "What changes if you pick …" section.
func changePreview(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="change-preview"`)
	if i < 0 {
		t.Fatalf("no preview:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}
