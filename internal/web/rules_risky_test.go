package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// foundPaths has a dependency file, a migrations folder and a lockfile for
// each of two ecosystems, so the risky-files line has something to fold.
var foundPaths = []string{"README.md", "Gemfile", "Gemfile.lock", "db/migrate/1_a.rb", "package.json", "package-lock.json", "src/app.ts"}

// found returns the risky files block of a page, for failure messages.
func found(body string) string {
	i := strings.Index(body, `id="found-risky"`)
	if i < 0 {
		return body
	}
	return body[i:min(len(body), i+3000)]
}

func sendFound(t *testing.T, site string, action, pattern, version string, confirm bool) (*http.Response, string) {
	t.Helper()
	v := url.Values{"repo": {"acme/app"}, "action": {action}, "pattern": {pattern}, "v": {version}}
	if confirm {
		v.Set("confirm", "1")
	}
	return sendForm(t, noFollow(), site, v)
}

// moreSettings splits the Rules page into what shows with "More settings"
// closed and what sits under it, by counting <details> depth.
func moreSettings(t *testing.T, page string) (outside, inside, openTag string) {
	t.Helper()
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings"`)
	if i < 0 {
		t.Fatalf("no More settings:\n%s", page)
	}
	j := strings.Index(page[i:], ">") + i + 1
	depth, k := 1, j
	for depth > 0 {
		o, c := strings.Index(page[k:], "<details"), strings.Index(page[k:], "</details>")
		if c < 0 {
			t.Fatal("More settings is not closed")
		}
		if o >= 0 && o < c {
			depth++
			k += o + len("<details")
		} else {
			depth--
			k += c + len("</details>")
		}
	}
	return page[:i] + page[k:], page[j:k], page[i:j]
}

var (
	scriptOrStyle = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>`)
	anyTag        = regexp.MustCompile(`(?s)<[^>]*>`)
)

// Today's "And N more under What changed here" lands on that panel (#3783),
// which lists them.
func TestChangesLinkFromToday(t *testing.T) {
	t.Parallel()
	v := &sinceLastView{Repo: "acme/app", More: 2}
	rows := v.Rows()
	if at := rows[len(rows)-1].Href; at != changesAt("acme/app") {
		t.Errorf("more leads to %q", at)
	}
	rl := &recentLevels{list: []store.RecentChange{{Setting: levels.Label, By: store.ServerWho, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), After: "ready"}}}
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	_, page := get(t, noFollow(), url+changesAt("acme/app"))
	if !strings.Contains(panelOf(page), "Task label: not set") {
		t.Errorf("the panel doesn't list the change:\n%s", panelOf(page))
	}
}

func moreOpenTag(page string) string {
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings"`)
	if i < 0 {
		return ""
	}
	return page[i : i+strings.Index(page[i:], ">")]
}
