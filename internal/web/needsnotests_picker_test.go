package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// Rules › More › "Needs no tests" (#3913): folders picked from the tree,
// "Looser:" first when adding, saved at once with Undo when removing.

// noTestsTree is a repository tree with a folder that may need no tests
// (docs/), one deeper (docs/guide/api/), and one holding risky files
// (.github/).
func noTestsTree() *pickerFake {
	return &pickerFake{head: "h1", paths: []string{"docs/a.md", "docs/guide/api/b.md", ".github/workflows/ci.yml", "web/app.ts"}}
}

// noTestsFold is the "Needs no tests" fold of page.
func noTestsFold(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="more-no-tests"`)
	if i < 0 {
		t.Fatalf("no Needs no tests fold:\n%s", page)
	}
	j := strings.Index(page[i:], "</details>\n")
	if j < 0 {
		t.Fatalf("the fold doesn't end:\n%s", page[i:])
	}
	// The fold holds one <details> of its own ("Type a folder").
	k := strings.Index(page[i+j+1:], "</details>\n")
	return page[i : i+j+1+k]
}

// noTestsSend posts a "Needs no tests" action with patterns, from the Rules
// page as it is now.
func noTestsSend(t *testing.T, c *http.Client, site, action string, extra url.Values, patterns ...string) (*http.Response, string) {
	t.Helper()
	v := url.Values{"action": {action}, "v": {rulesVersionOn(t, getPageWith(t, c, site))}, "pattern": patterns}
	for k, x := range extra {
		v[k] = x
	}
	return sendMerge(t, c, site, v)
}

// getPageWith is the Rules page as client c sees it now.
func getPageWith(t *testing.T, c *http.Client, site string) string {
	t.Helper()
	_, b := get(t, c, site+"/r/acme/app/rules?open=more")
	return b
}

var noTestsConfirm = regexp.MustCompile(`id="no-tests-looser"(?s:.*?)name="confirm" value="([^"]*)"`)

func noTestsSaved(app *Server) []string {
	if p := savedMerge(app); p != nil {
		return p.NeedsNoTests
	}
	return nil
}

func withNoTests(p mergerule.Policy, list []string) mergerule.Policy {
	p.NeedsNoTests = list
	return p
}
