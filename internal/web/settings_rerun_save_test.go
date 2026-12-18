package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// Saving the Rules page without touching "Run main's failed jobs again once"
// keeps a repository following the level above: the box is compared with the
// value the page showed, not with the repository's own value (#29).
func TestRulesRerunUnchangedSaveFollowsLevels(t *testing.T) {
	t.Parallel()
	site, _, _, fl, _ := levelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.RerunFailedOnMain, levels.Entry{Value: true})
	c := noFollow()
	v := openRules(t, c, site.URL)
	if v.Get("rerun_failed_on_main_shown") != "yes" || !strings.Contains(strings.Join(v["rerun_failed_on_main"], ","), "yes") {
		t.Fatalf("the page doesn't show the organization's on: %v", v)
	}
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusSeeOther || strings.Contains(body, "Looser:") {
		t.Fatalf("unchanged save: %d %s", resp.StatusCode, body)
	}
	if len(fl.savesMade()) != 0 {
		t.Errorf("an unchanged save pinned the repository's own value: %v", fl.savesMade())
	}
}
