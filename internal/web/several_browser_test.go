package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// TestSeveralBrowser turns token counts on for several repositories in a real
// browser, at 390 and 1280 px (e2e/several.mjs): the lines ask one after the
// other, one that fails holds up no other, and one without an answer can be
// tried again (#1696). It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestSeveralBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	o, _ := severalSite(t)
	h := o.app.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = o.signedIn(r)
		if r.Header.Get("Origin") == "http://"+r.Host { // as at the site's public address
			r.Header.Set("Origin", o.app.Auth.PublicURL())
		}
		r.Host = "localhost"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	runE2E(t, "several.mjs", "E2E_BASE="+srv.URL)
}
