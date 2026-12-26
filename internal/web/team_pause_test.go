package web

import (
	"context"
	"html"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// levelsStore is a launcher store that also has launchers from the
// repository's organization and project, as store.DB does (#4423): what
// "Pause here" saves lives apart from the launchers.
type levelsStore struct {
	*startsDB
	mu         sync.Mutex
	levels     []launcher.Launcher
	pausedHere map[string]bool
}

func (f *levelsStore) LaunchersInForceHere(context.Context, store.LauncherRepo) (store.LauncherLevelsHere, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return store.LauncherLevelsHere{Launchers: slices.Clone(f.levels), PausedHere: maps.Clone(f.pausedHere)}, nil
}

func (f *levelsStore) SetPausedHere(_ context.Context, _ store.LauncherRepo, id, _ string, paused bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.ContainsFunc(f.levels, func(l launcher.Launcher) bool { return l.ID == id }) {
		return false, store.ErrPauseHereNotInForce
	}
	if f.pausedHere == nil {
		f.pausedHere = map[string]bool{}
	}
	if paused {
		f.pausedHere[id] = true
	} else {
		delete(f.pausedHere, id)
	}
	return true, nil
}

func (f *levelsStore) isPausedHere(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pausedHere[id]
}

// #4423: an inherited launcher on Team says where it comes from and offers
// Pause here, then Resume here; one paused at its own level says so and has
// no button; a non-admin sees no button and a POST is refused.
func TestTeamPauseHere(t *testing.T) {
	t.Parallel()
	site, app, db, browser, set := runsAsSite(t)
	ls := &levelsStore{startsDB: db, levels: []launcher.Launcher{
		{ID: "o-1", Repo: "acme", Level: launcher.LevelOrg, Kind: "claude_code_task", Role: launcher.RoleBuilder, Tier: "standard"},
		{ID: "p-1", Repo: "acme", Level: launcher.LevelShared, Kind: "claude_code_task", Role: launcher.RoleReviewer, Tier: "standard", Paused: true},
	}}
	app.Launch.Store = ls
	const pauseHere, resumeHere = "/r/acme/app/agents/launcher-pause-here", "/r/acme/app/agents/launcher-resume-here"
	page := func() string {
		t.Helper()
		_, body := getTeam(t, browser, site.URL+"/r/acme/app/agents")
		return html.UnescapeString(body)
	}

	p := page()
	// A shared launcher (once a project's, #806) is its organization's too.
	for _, w := range []string{"From the workspace", "Paused in the workspace", `action="` + pauseHere + `"`} {
		if !strings.Contains(p, w) {
			t.Errorf("Team lacks %q", w)
		}
	}
	if n := strings.Count(p, `action="`+pauseHere+`"`); n != 1 {
		t.Errorf("%d Pause here buttons, want one (none on the launcher paused at its level)", n)
	}
	if strings.Contains(p, `name="launcher" value="o-1"`) && strings.Contains(p, `action="/r/acme/app/agents/test"`) {
		_, row, _ := strings.Cut(p, `id="launcher-o-1"`)
		row, _, _ = strings.Cut(row, `id="launcher-`)
		if strings.Contains(row, "agents/test") || strings.Contains(row, "launcher-change") {
			t.Errorf("an inherited launcher's row offers Test or Change")
		}
	}

	post := func(path, id string) int {
		t.Helper()
		code, _ := postPage(t, browser, site.URL, path, url.Values{"launcher": {id}})
		return code
	}
	if code := post(pauseHere, "o-1"); code != http.StatusSeeOther || !ls.isPausedHere("o-1") {
		t.Fatalf("pause here: %d, paused %v", code, ls.isPausedHere("o-1"))
	}
	p = page()
	if !strings.Contains(p, "Resume here") || !strings.Contains(p, `action="`+resumeHere+`"`) || !strings.Contains(p, "Paused here") {
		t.Errorf("after Pause here the row doesn't offer Resume here:\n%s", p)
	}
	if code := post(resumeHere, "o-1"); code != http.StatusSeeOther || ls.isPausedHere("o-1") {
		t.Fatalf("resume here: %d", code)
	}
	if code := post(pauseHere, "l-3"); code != http.StatusConflict {
		t.Errorf("a launcher that isn't inherited: %d, want 409", code)
	}

	// Write access only: the POST is refused, and a page read as a
	// non-admin has no button.
	set("write")
	if code := post(pauseHere, "o-1"); code != http.StatusForbidden || ls.isPausedHere("o-1") {
		t.Errorf("write access: %d, paused %v", code, ls.isPausedHere("o-1"))
	}

	site2, app2, db2, browser2, set2 := runsAsSite(t)
	app2.Launch.Store = &levelsStore{startsDB: db2, levels: ls.levels}
	set2("write")
	_, body := getTeam(t, browser2, site2.URL+"/r/acme/app/agents")
	if p := html.UnescapeString(body); !strings.Contains(p, "From the workspace") || strings.Contains(p, "Pause here") {
		t.Errorf("a non-admin's Team page should show where it is from and no Pause here:\n%s", p)
	}
}
