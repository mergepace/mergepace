package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// Folders a migration and the code made from its schema sit in (#920).
const (
	linkedMigrations = "backend/migrations"
	linkedGenerated  = "backend/db"
	linkedLine       = linkedMigrations + " + " + linkedGenerated
)

// A pull request that changes one folder of a group waits for fresh tests
// after a merge that changed another of its group; an empty list, the
// default, changes nothing; a list that can't be read links every folder
// (#920).
func TestFreshBaseLinkedFolders(t *testing.T) {
	t.Parallel()
	const migration, generated = linkedMigrations + "/0042_users.sql", linkedGenerated + "/gen/users.go"
	for name, c := range map[string]struct {
		server, own []string // the server's list, the repository's own (nil: the server's)
		files       []string // what #42 changes
		theirs      []string // what main gained
		held        bool
		dirs        []string
	}{
		"empty list":               {files: []string{generated}, theirs: []string{"added " + migration}, dirs: []string{linkedGenerated + "/gen"}},
		"in one group":             {server: []string{linkedLine}, files: []string{generated}, theirs: []string{"added " + migration}, held: true, dirs: []string{linkedGenerated, linkedGenerated + "/gen", linkedMigrations}},
		"the repository's own":     {own: []string{linkedLine}, files: []string{generated}, theirs: []string{"added " + migration}, held: true, dirs: []string{linkedGenerated, linkedGenerated + "/gen", linkedMigrations}},
		"own list emptied":         {server: []string{linkedLine}, own: []string{}, files: []string{generated}, theirs: []string{"added " + migration}, dirs: []string{linkedGenerated + "/gen"}},
		"outside the group":        {server: []string{linkedLine}, files: []string{"web/app.ts"}, theirs: []string{"added " + migration}, dirs: []string{"web"}},
		"a glob":                   {server: []string{"backend/*/*.sql + backend/db"}, files: []string{generated}, theirs: []string{"added " + migration}, held: true, dirs: []string{"backend/*/*.sql", linkedGenerated, linkedGenerated + "/gen"}},
		"a doc there changes none": {server: []string{linkedLine}, files: []string{generated}, theirs: []string{"added " + linkedMigrations + "/README.md"}, dirs: []string{linkedGenerated, linkedGenerated + "/gen", linkedMigrations}},
		"can't be read":            {server: []string{linkedGenerated}, files: []string{"web/app.ts"}, theirs: []string{"modified api/server.go"}, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := standaloneSite(t, false, nil, c.files, c.theirs...)
			app.Settings.Base.Merging.LinkedFolders = c.server
			if c.own != nil {
				st := app.Settings.For("acme/app")
				st.LinkedFolders = &c.own
				if err := app.Settings.Set(st); err != nil {
					t.Fatal(err)
				}
			}
			ans := decided42(t, app)
			if held := app.freshHold(ans, false); held != c.held {
				t.Fatalf("held %v, want %v: %q, folders %q", held, c.held, ans.brake, ans.dirs)
			}
			if c.dirs != nil && (!slices.Equal(ans.dirs, c.dirs) || ans.dirsAll) {
				t.Fatalf("folders %q %v, want %q", ans.dirs, ans.dirsAll, c.dirs)
			}
			if c.dirs == nil && !ans.dirsAll {
				t.Fatalf("folders %q, want every folder", ans.dirs)
			}
		})
	}
}

// Two pull requests in folders of one group never go through on the same
// tests: the second waits for the first, as in one folder (#920). (Not
// migrations here: those are risky files, which #42's rules don't allow.)
func TestFreshTakeLinkedFolders(t *testing.T) {
	t.Parallel()
	for name, linked := range map[string]bool{"in one group": true, "empty list": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := standaloneSite(t, false, nil, []string{"schema/users.yml"}, "modified api/server.go")
			if linked {
				app.Settings.Base.Merging.LinkedFolders = []string{"schema + gen"}
			}
			first := decided42(t, app)
			second := *first
			second.PR, second.Head = 43, "def456"
			second.facts.Files = []string{"gen/models.go"}
			second.dirs, second.dirsAll = prDirs(second.facts.Files, false, nil, nil)
			if app.freshHold(first, false) {
				t.Fatalf("#42 first: held %q", first.brake)
			}
			if held := app.freshHold(&second, false); held != linked {
				t.Fatalf("#43 held %v, want %v: %q, folders %q", held, linked, second.brake, second.dirs)
			}
			if linked && second.brake != "Waiting: #42 merges first" {
				t.Fatalf("#43: %q", second.brake)
			}
		})
	}
}

// The levels above bind the list as they bind the folders that stand alone:
// locked, the server's; "only stricter", the server's with the repository's
// added; levels or settings that can't be read, every folder (#920).
func TestLinkedFoldersUnderLevels(t *testing.T) {
	t.Parallel()
	const own, server = "api + gen", linkedLine
	for name, c := range map[string]struct {
		set   func(fl *fakeLevels)
		want  []string
		every bool
	}{
		"nothing above": {set: func(*fakeLevels) {}, want: []string{own}},
		"locked": {set: func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Locked})
		}, want: []string{server}},
		"only stricter": {set: func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Stricter})
		}, want: []string{server, own}},
		"can't be read": {set: func(fl *fakeLevels) { fl.setFail(true) }, every: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, app, _, fl, _ := levelsSite(t)
			app.Settings.Base.Merging.LinkedFolders = []string{server}
			st := app.Settings.For("acme/app")
			st.LinkedFolders = &[]string{own}
			if err := app.Settings.Set(st); err != nil {
				t.Fatal(err)
			}
			c.set(fl)
			app.LevelsChanged()
			got := linkedFolders(context.Background(), app, "acme/app")
			if got.Every() != c.every {
				t.Fatalf("every folder %v, want %v", got.Every(), c.every)
			}
			if c.every {
				return
			}
			dirs, _ := widenLinked(got, []string{"api/x.go"}, []string{"api"}, false)
			wantGen := slices.Contains(c.want, own)
			if slices.Contains(dirs, "gen") != wantGen {
				t.Fatalf("api's group in force %v, want %v (%q)", slices.Contains(dirs, "gen"), wantGen, dirs)
			}
			dirs, _ = widenLinked(got, []string{linkedMigrations + "/1.sql"}, []string{linkedMigrations}, false)
			if slices.Contains(dirs, linkedGenerated) != slices.Contains(c.want, server) {
				t.Fatalf("the server's group: %q, want in force %v", dirs, slices.Contains(c.want, server))
			}
		})
	}
	t.Run("locked by the server", func(t *testing.T) {
		t.Parallel()
		h := mergeHold{lock: &levels.Ref{Kind: levels.Server}}
		if got := h.linkedLines([]string{own}, []string{server}); !slices.Equal(got, []string{server}) {
			t.Fatalf("in force %q, want the server's", got)
		}
		if !(mergeHold{unread: true}).linked([]string{own}, nil).Every() {
			t.Fatal("levels unread: want every folder")
		}
	})
}

// On Rules › Merge safety: empty by default; a group added saves at once
// (stricter); one removed asks "Looser:" first; a list that can't be used
// is refused; under a lock it is shown and can't be changed (#920).
func TestRulesLinkedFolders(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	page := func() string { _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); return b }
	form := func(from, lines string) url.Values {
		v := pageForm(t, from)
		v.Set("action", "save")
		v.Set("linked_folders", lines)
		return v
	}
	saved := func() []string { return app.Settings.Config("acme/app").Merging.LinkedFolders }

	empty := page()
	if !strings.Contains(empty, "Folders that belong together") || pageForm(t, empty).Get("linked_folders") != "" {
		t.Fatalf("not on the page, or not empty by default:\n%s", empty)
	}
	if resp, b := sendMerge(t, c, srv.URL, form(empty, " backend/migrations/ +backend/db\r\n")); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a group added: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); !slices.Equal(got, []string{linkedLine}) {
		t.Fatalf("saved %q, want %q", got, linkedLine)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge != nil {
		t.Errorf("only the folders changed, but the server's rules were saved as the repository's own")
	}
	if !strings.Contains(page(), "1 group of folders that count as one") {
		t.Errorf("the row doesn't say the group is on")
	}
	if resp, b := sendMerge(t, c, srv.URL, form(page(), "backend/db")); resp.StatusCode < 400 || !strings.Contains(b, "Nothing was saved") || !strings.Contains(b, "names one folder") {
		t.Fatalf("one folder on a line: %d\n%s", resp.StatusCode, b)
	}
	resp, b := sendMerge(t, c, srv.URL, form(page(), ""))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(html.UnescapeString(b), "Looser: the folders in "+linkedLine+" no longer count as one") {
		t.Fatalf("a group removed: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); !slices.Equal(got, []string{linkedLine}) {
		t.Fatalf("removed unconfirmed: %q", got)
	}
	if resp, b := sendMergeConfirmed(t, c, srv.URL, form(page(), "")); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); len(got) != 0 {
		t.Fatalf("removed, still %q", got)
	}
}

// Under a lock on the merge rules the list in force is shown and can't be
// changed, on the page or by a post (#920).
func TestRulesLinkedFoldersLocked(t *testing.T) {
	t.Parallel()
	srv, app, _, fl, _ := levelsSite(t)
	app.Settings.Base.Merging.LinkedFolders = []string{linkedLine}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Locked})
	app.LevelsChanged()
	page := html.UnescapeString(getPage(t, srv.URL))
	if !regexp.MustCompile(`<textarea[^>]*name="linked_folders"[^>]* disabled>` + regexp.QuoteMeta(linkedLine) + `</textarea>`).MatchString(page) {
		t.Fatalf("not shown as locked:\n%s", page)
	}
	v := pageForm(t, page)
	v.Set("action", "save")
	v.Set("linked_shown", linkedLine)
	v.Set("linked_folders", "")
	if resp, b := sendMergeConfirmed(t, noFollow(), srv.URL, v); resp.StatusCode < 400 || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("under the lock: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.LinkedFolders != nil {
		t.Fatalf("saved %q under the lock", *st.LinkedFolders)
	}
}
