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

// A repository clears the box the organization's on ticked: its own off is
// saved, and the page then shows off from this repository.
func TestRulesRerunRepositoryTurnsOffWhatOrganizationTurnsOn(t *testing.T) {
	t.Parallel()
	site, _, _, fl, _ := levelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.RerunFailedOnMain, levels.Entry{Value: true})
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("rerun_failed_on_main", "no")
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusSeeOther || strings.Contains(body, "Looser:") {
		t.Fatalf("turning off: %d %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "unchanged") {
		t.Fatalf("answered nothing changed: %s", loc)
	}
	saves := fl.savesMade()
	if len(saves) == 0 {
		t.Fatalf("nothing saved")
	}
	var got any
	for _, sv := range saves {
		for _, ch := range sv.changes {
			if ch.Setting == levels.RerunFailedOnMain {
				got = ch.Value
			}
		}
	}
	if got != false {
		t.Errorf("saved %v, want the repository's own off", got)
	}
	v2 := openRules(t, c, site.URL)
	if v2.Get("rerun_failed_on_main_shown") != "no" {
		t.Errorf("page still shows on: %v", v2)
	}
}
