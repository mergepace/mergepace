package web

import (
	"io"
	"net/http"
	"testing"
)

// #6056: (Trusted CI statuses, the fourth, is tested with its own fixtures in rules_ci_test.go.) The Rules page's folds with a form of their own start closed
// without their contents, and fill when opened.

// rulesPartInside is what each lazy fold holds once it is drawn.
var rulesPartInside = map[string]string{
	"no-tests": `id="no-tests-list"`,
	"tasks":    `id="source-github"`,
}

func rulesFoldGet(t *testing.T, site, part string, hx bool) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/rules/fold?part="+part, nil)
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// #6056: Rules' More starts closed and fills when it is opened, through the
// shared lazyfold (#6055).
