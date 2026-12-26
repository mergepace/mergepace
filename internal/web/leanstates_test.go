package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// The pages of docs/design/lean, in each state of its rule 10, and what holds
// on all of them: no fold for what found no place, and no row the feature
// list doesn't know.

// catchAll is a fold's name that says nothing about what is in it.
var catchAll = regexp.MustCompile(`(?i)^(more|customi[sz]e|advanced)\b`)

var (
	foldRe     = regexp.MustCompile(`(?s)<summary\b[^>]*>(.*?)</summary>`)
	foldTagRe  = regexp.MustCompile(`(?s)<[^>]*>|\{\{-?\s*(?:if|else|end|range|with|template|define|/\*).*?\}\}`)
	foldSayRe  = regexp.MustCompile(`(?s)\{\{.*?\}\}`) // a value the page fills in
	rowPanelRe = regexp.MustCompile(`<a class="mp-feature"[^>]*>`)
	rowAskRe   = regexp.MustCompile(`hx-get="[^"]*/panel/([^"?]+)`)
	rowIDRe    = regexp.MustCompile(` id="feature-([^"]+)"`)
)

// catchAllFolds are the folds of page that are named More, Customize or
// Advanced.
func catchAllFolds(page string) []string {
	var out []string
	for _, m := range foldRe.FindAllStringSubmatch(page, -1) {
		name := strings.Join(strings.Fields(html.UnescapeString(foldSayRe.ReplaceAllString(foldTagRe.ReplaceAllString(m[1], ""), "3"))), " ")
		if catchAll.MatchString(name) {
			out = append(out, name)
		}
	}
	return out
}

// unlistedRows are the rows of page whose feature isn't in the feature list.
func unlistedRows(page string) []string {
	var out []string
	for _, tag := range rowPanelRe.FindAllString(page, -1) {
		m := rowAskRe.FindStringSubmatch(tag) // the panel it opens, else its name
		if m == nil {
			m = rowIDRe.FindStringSubmatch(tag)
		}
		if m == nil {
			continue
		}
		id, err := url.PathUnescape(html.UnescapeString(m[1]))
		if _, ok := featureAt(id); err != nil || !ok {
			out = append(out, id)
		}
	}
	return out
}

func TestNoCatchAllFoldInATemplate(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil || len(files) < 20 {
		t.Fatalf("%d templates, %v", len(files), err)
	}
	for _, f := range files {
		if filepath.Base(f) == "rules.html" {
			continue // the old Rules page, which no address draws any more
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range catchAllFolds(string(b)) {
			t.Errorf("%s has a fold named %q: say what is in it, or give it a row", f, name)
		}
	}
	for _, f := range featurelist.All() {
		if catchAll.MatchString(f.Name) && !strings.Contains(f.Name, " ") || catchAll.MatchString(f.Section) {
			t.Errorf("feature %s is named %q in %q", f.ID, f.Name, f.Section)
		}
	}
}

// The checks themselves see what they are for.
func TestLeanChecksSeeAFault(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"<summary>More</summary>", `<summary class="x"><h2>Advanced: keys</h2></summary>`, "<summary>\n Customize the rules</summary>", "<summary>{{if .Open}}More{{end}}: what happened</summary>"} {
		if len(catchAllFolds(bad)) != 1 {
			t.Errorf("%s isn't seen", bad)
		}
	}
	if got := catchAllFolds("<summary>10 earlier steps</summary><summary>Moreover</summary><summary>{{len .}} more need you</summary>"); got != nil {
		t.Errorf("%q aren't catch-alls", got)
	}
	bad := `<a class="mp-feature" id="feature-nowhere" href="#">x</a><a class="mp-feature" id="feature-speed" hx-get="/r/a/b/panel/speed">x</a><a class="mp-feature" hx-get="/r/a/b/panel/lost">x</a>`
	if got := unlistedRows(bad); !slices.Equal(got, []string{"nowhere", "lost"}) {
		t.Errorf("rows not in the list: %q", got)
	}
}

// leanPages are the pages of the design's table that a repository, a
// workspace and a person have.
var leanPages = []string{
	"/r/acme/app/today", "/r/acme/app/tasks", "/r/acme/app/agents", "/r/acme/app/knowledge", "/r/acme/app/merging", "/r/acme/app/report",
	"/needs", "/settings?repo=acme/app", "/w/acme", "/w/acme/defaults", "/w/acme/people", "/w/acme/settings",
}

// Every page, drawn in every world of the press test, has one title, names no
// fold More, Customize or Advanced, and every row on it is in the feature
// list. The repository's pages have rows whoever looks.
func TestEveryPageInEveryState(t *testing.T) {
	t.Parallel()
	for _, w := range pressWorlds() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			srv, c := w.make(t)
			drawn, rows := 0, 0
			for _, p := range leanPages {
				code, page := openPage(t, c, srv.URL, p)
				if code >= 500 && code != http.StatusServiceUnavailable {
					t.Errorf("%s answered %d", p, code)
				}
				if code != http.StatusOK {
					if len(strings.Fields(wordsOf(page))) < 5 {
						t.Errorf("%s answered %d with no words", p, code)
					}
					continue
				}
				drawn++
				if n := strings.Count(page, "<h1"); n != 1 {
					t.Errorf("%s has %d titles, want 1", p, n)
				}
				for _, name := range catchAllFolds(page) {
					t.Errorf("%s has a fold named %q", p, name)
				}
				for _, id := range unlistedRows(page) {
					t.Errorf("%s has a row %q that isn't in internal/featurelist", p, id)
				}
				rows += len(rowPanelRe.FindAllString(page, -1))
			}
			if w.name != "signed out" && (drawn < 6 || rows < 20) {
				t.Errorf("only %d pages and %d rows were drawn", drawn, rows)
			}
		})
	}
}

// With a code host that never answers, every page of a repository shows its
// frame at once: its title or its tab, and that it is being checked.
func TestEveryPageShowsAFrameWhileTheHostIsSilent(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _, _ := homeFastSiteRepo(t)
	for _, p := range leanPages[:6] {
		for _, at := range []string{p, p + "?open=speed"} {
			code, page := fetch(t, c, srv.URL+at)
			if code != http.StatusOK || !strings.Contains(page, checkingLine) || !strings.Contains(page, `aria-current="page"`) && !strings.HasSuffix(p, "/report") {
				t.Errorf("%s: %d, want its frame and that it is checking\n%.600s", at, code, wordsOf(page))
			}
			if strings.Contains(page, `class="mp-panel"`) || rowPanelRe.MatchString(page) {
				t.Errorf("%s shows the repository before the person's access is known", at)
			}
		}
	}
}

// pausedWorld, awayWorld and lockedWorld change signedInWorld's site.
func pausedWorld(t *testing.T, app *Server) {
	changeWorld(t, app, func(st *settings.Settings) error {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now().Add(-time.Hour)}
		return nil
	})
}

func awayWorld(t *testing.T, app *Server) {
	changeWorld(t, app, func(st *settings.Settings) error {
		now := time.Now()
		return settings.SetAway(st, "octo", now.Add(72*time.Hour), settings.AwayChoices{PauseNewWork: true}, now)
	})
}

func changeWorld(t *testing.T, app *Server, change func(*settings.Settings) error) {
	t.Helper()
	var bad error
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { bad = change(st) }); err != nil || bad != nil {
		t.Fatal(err, bad)
	}
}

// lockedValues are what lockedWorld's workspace has locked.
var lockedValues = map[levels.Setting]any{levels.MaxPerHour: 10, levels.ReviewRounds: 2, levels.MaxOpenPerFolder: 2, levels.ClaimMinutes: 60}

func lockedWorld(_ *testing.T, app *Server) {
	fl := newAPILevels()
	for set, v := range lockedValues {
		fl.putWorkspace(set, v, levels.Locked)
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
}

// A value the workspace locked shows in its panel with why, and nothing in
// the panel can change it.
func TestLockedFromAbove(t *testing.T) {
	t.Parallel()
	srv, c := signedInWorld("locked", "admin", lockedWorld).make(t)
	panel := getPanel(t, c, srv.URL, "speed")
	wantIn(t, "locked panel", panel, `name="merge.max_per_hour" value="10" checked disabled`, "workspace")
	form := panelForm(panel)
	form.Set("merge.max_per_hour", "30")
	_, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/panel/speed", form)
	wantIn(t, "a post anyway", body, `name="merge.max_per_hour" value="10" checked disabled`)
	wantNotIn(t, "a post anyway", body, "Saved")
}

// needsPages are Needs you with things on it, and what shows the same number.
var needsPages = []phonePage{
	{"Needs you with items", "/needs", false},
	{"Today with items", "/r/acme/app/today", true},
	{"Home with items", "/", false},
}

// stateWorlds are the states the browser looks at (e2e/phone.mjs), beside the
// busy and the signed-in passes: the pages, and each row's panel by keyboard.
var stateWorlds = map[string][]string{
	"reader":                  {"/r/acme/app/agents", "/r/acme/app/knowledge", "/r/acme/app/merging", "/r/acme/app/tasks"},
	"GitHub is down":          {"/r/acme/app/today", "/r/acme/app/tasks", "/r/acme/app/agents", "/r/acme/app/merging", "/needs"},
	"locked by the workspace": {"/r/acme/app/agents", "/r/acme/app/merging"},
	"everything paused":       {"/r/acme/app/today", "/r/acme/app/agents"},
	"away":                    {"/r/acme/app/today"},
	"no sign-in, new":         {"/r/acme/app/today", "/r/acme/app/tasks", "/r/acme/app/knowledge", "/r/acme/app/merging", "/settings?repo=acme/app"},
}

// TestStatesBrowser is the browser pass on each state, and on Needs you with
// items on it.
func TestStatesBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	t.Run("things need you", func(t *testing.T) {
		srv, _, c := stuckNeedsSite(t, 3)
		browserPass(t, srv.URL, needsPages, "E2E_COOKIE="+cookieLine(srv.URL, c))
	})
	for _, w := range pressWorlds() {
		paths := stateWorlds[w.name]
		if paths == nil {
			continue
		}
		t.Run(w.name, func(t *testing.T) {
			srv, c := w.make(t)
			var pages []phonePage
			for _, p := range paths {
				pages = append(pages, phonePage{w.name + p[strings.LastIndex(p, "/"):], p, !strings.HasPrefix(p, "/needs")})
			}
			browserPass(t, srv.URL, pages, "E2E_COOKIE="+cookieLine(srv.URL, c))
		})
	}
}

// Every state has a world, so a renamed world doesn't drop out of the pass.
func TestStateWorldsExist(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	for _, w := range pressWorlds() {
		names[w.name] = true
	}
	for name := range stateWorlds {
		if !names[name] {
			t.Errorf("no world is named %q", name)
		}
	}
}

// TestEveryRowBrowser presses each row of the settings pages in a real browser
// (e2e/rows.mjs): open it by keyboard, pick another choice, save, open it
// again, undo.
func TestEveryRowBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"), builderAgent("l-b"))
	agentSeen(t, j.app, "octo/builder")
	pages, _ := json.Marshal([]string{"/r/acme/app/tasks", "/r/acme/app/agents", "/r/acme/app/knowledge", "/r/acme/app/merging"})
	runE2E(t, "rows.mjs", "E2E_BASE="+j.srv.URL, "E2E_COOKIE="+cookieLine(j.srv.URL, j.c), "E2E_PAGES="+string(pages), fmt.Sprintf("E2E_LEAST=%d", 15))
}
