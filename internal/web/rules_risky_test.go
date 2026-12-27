package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// foundPaths has a dependency file, a migrations folder and a lockfile for
// each of two ecosystems, so the risky-files line has something to fold.
var foundPaths = []string{"README.md", "Gemfile", "Gemfile.lock", "db/migrate/1_a.rb", "package.json", "package-lock.json", "src/app.ts"}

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
