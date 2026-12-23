package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// noteFolder is a folder of release notes below a folder that holds code
// (freshSite's docs/guide), so a file there counts unless it stands alone.
const noteFolder = "docs/guide/notes"

// changed is a compare answer: main (or the pull request) changes files,
// each written "status path".
func changed(files ...string) string {
	list := make([]string, len(files))
	for i, f := range files {
		status, name, _ := strings.Cut(f, " ")
		list[i] = `{"filename":"` + name + `","status":"` + status + `","patch":"@@ -0,0 +1 @@\n+x"}`
	}
	return `{"status":"ahead","ahead_by":1,"commits":[{"sha":"aaaaaaaaaaaaaaaa1"}],"files":[` + strings.Join(list, ",") + `]}`
}

// splitCompare answers the compare that starts at main (what the pull
// request changes) with own, "" failing it; everything else goes to next.
type splitCompare struct {
	next http.RoundTripper
	own  string
}

func (c splitCompare) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.Contains(r.URL.Path, "/compare/main...") {
		return c.next.RoundTrip(r)
	}
	if c.own == "" {
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(c.own)), Request: r}, nil
}

// standaloneSite is freshSite where #42 changes own and main gained theirs
// (each "status path"; own nil: what #42 adds can't be read), with
// noteFolder's new files standing alone when on.
func standaloneSite(t *testing.T, on bool, own []string, files []string, theirs ...string) *Server {
	t.Helper()
	app, h := freshSite(t)
	list := make([]string, len(files))
	for i, f := range files {
		list[i] = `{"filename":"` + f + `"}`
	}
	h.mu.Lock()
	h.files, h.compare = "["+strings.Join(list, ",")+"]", changed(theirs...)
	h.mu.Unlock()
	answer := ""
	if own != nil {
		answer = changed(own...)
	}
	client := *app.GitHub.HTTP
	client.Transport = splitCompare{next: client.Transport, own: answer}
	app.GitHub.HTTP = &client
	if on {
		app.Settings.Base.Merging.StandaloneFolders = []string{noteFolder}
	}
	return app
}

// decided42 is the decision for #42, which the rules allow.
func decided42(t *testing.T, app *Server) *mergeAnswer {
	t.Helper()
	app.forgetMerge("acme/app")
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.Allowed {
		t.Fatalf("#42: allowed %v, %v", ans.Allowed, err)
	}
	return &ans
}

// A file added directly in a listed folder counts for no folder, on main
// and in the pull request; every other file counts as before (#498).
func TestFreshBaseStandaloneFolders(t *testing.T) {
	t.Parallel()
	const mine, other, code = noteFolder + "/mine.md", noteFolder + "/other.md", "web/app.ts"
	many := make([]string, 300) // as many as the code host lists: maybe cut short
	for i := range many {
		many[i] = "added " + noteFolder + "/" + strings.Repeat("n", i+1) + ".md"
	}
	for name, c := range map[string]struct {
		off    bool
		own    []string // what #42 changes, with statuses; nil: unread
		files  []string
		theirs []string
		held   bool
		dirs   []string
	}{
		"each adds a note":               {own: []string{"added " + mine}, files: []string{mine}, theirs: []string{"added " + other}},
		"off":                            {off: true, own: []string{"added " + mine}, files: []string{mine}, theirs: []string{"added " + other}, held: true, dirs: []string{noteFolder}},
		"and both change a package":      {own: []string{"added " + mine, "modified " + code}, files: []string{mine, code}, theirs: []string{"added " + other, "modified web/b.ts"}, held: true, dirs: []string{"web"}},
		"and both add to a package":      {own: []string{"added " + mine, "added " + code}, files: []string{mine, code}, theirs: []string{"added " + other, "added web/b.ts"}, held: true, dirs: []string{"web"}},
		"both change a note":             {own: []string{"modified " + mine}, files: []string{mine}, theirs: []string{"modified " + other}, held: true, dirs: []string{noteFolder}},
		"main changes one, #42 adds one": {own: []string{"added " + mine}, files: []string{mine}, theirs: []string{"modified " + other}},
		"both remove a note":             {own: []string{"removed " + mine}, files: []string{mine}, theirs: []string{"removed " + other}, held: true, dirs: []string{noteFolder}},
		"added further down":             {own: []string{"added " + noteFolder + "/x/a.md"}, files: []string{noteFolder + "/x/a.md"}, theirs: []string{"added " + noteFolder + "/x/b.md"}, held: true, dirs: []string{noteFolder + "/x"}},
		"#42's new files unread":         {files: []string{mine}, theirs: []string{"modified " + other}, held: true, dirs: []string{noteFolder}},
		"#42's new files maybe cut":      {own: append(many[1:], "added "+mine), files: []string{mine}, theirs: []string{"modified " + other}, held: true, dirs: []string{noteFolder}},
		"main's changes maybe cut":       {own: []string{"added " + mine}, files: []string{mine}, theirs: many, held: true},
		"main says nothing of the files": {own: []string{"modified " + mine}, files: []string{mine}, theirs: []string{" " + other}, held: true, dirs: []string{noteFolder}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := standaloneSite(t, !c.off, c.own, c.files, c.theirs...)
			ans := decided42(t, app)
			if held := app.freshHold(ans, false); held != c.held {
				t.Fatalf("held %v, want %v: %q", held, c.held, ans.brake)
			}
			if !slices.Equal(ans.dirs, c.dirs) || ans.dirsAll {
				t.Fatalf("folders %q %v, want %q", ans.dirs, ans.dirsAll, c.dirs)
			}
		})
	}
}

// The rule that one pull request waits for another in the same folder gives
// the same answer (#498).
func TestFreshTakeStandaloneFolders(t *testing.T) {
	t.Parallel()
	const mine, theirs, code = noteFolder + "/mine.md", noteFolder + "/theirs.md", "web/app.ts"
	for name, c := range map[string]struct {
		on     bool
		files  []string
		status string
		held   bool
	}{
		"each adds a note":            {true, []string{mine}, "added ", false},
		"off":                         {false, []string{mine}, "added ", true},
		"each changes a note":         {true, []string{mine}, "modified ", true},
		"and both add to one package": {true, []string{mine, code}, "added ", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var own []string
			for _, f := range append([]string{theirs}, c.files...) {
				own = append(own, c.status+f)
			}
			app := standaloneSite(t, c.on, own, c.files, "modified api/server.go")
			first := decided42(t, app)
			// #43 is #42's twin with its own note.
			second := *first
			second.PR, second.Head = 43, "def456"
			second.facts.Files = slices.Clone(first.facts.Files)
			second.facts.Files[0] = theirs
			if app.freshHold(first, false) {
				t.Fatalf("#42 first: held %q", first.brake)
			}
			if held := app.freshHold(&second, false); held != c.held {
				t.Fatalf("#43 held %v, want %v: %q, folders %q", held, c.held, second.brake, second.dirs)
			}
			if c.held && second.brake != "Waiting: #42 merges first" {
				t.Fatalf("#43: %q", second.brake)
			}
		})
	}
}

// Without the setting, nothing more is read than before it existed.
func TestStandaloneFoldersReadNothingWhenOff(t *testing.T) {
	t.Parallel()
	app, h := freshSite(t, "api/server.go")
	if ans := decided42(t, app); app.freshHold(ans, false) {
		t.Fatalf("held %q", ans.brake)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.compareReads != 1 {
		t.Fatalf("%d compares read, want 1", h.compareReads)
	}
}

// A lock on the merge rules above the repository holds its list: locked,
// the server's; "only stricter", the folders the server lists too; settings
// that can't be read, none (#498).
func TestStandaloneFoldersUnderLevels(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(fl *fakeLevels)
		want []string
	}{
		"nothing above": {func(*fakeLevels) {}, []string{"changes", "notes"}},
		"organization, open": {func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
		}, []string{"changes", "notes"}},
		"locked": {func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Locked})
		}, []string{"changes", "server"}},
		"only stricter": {func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Stricter})
		}, []string{"changes"}},
		"can't be read": {func(fl *fakeLevels) { fl.setFail(true) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, app, _, fl, _ := levelsSite(t)
			app.Settings.Base.Merging.StandaloneFolders = []string{"changes", "server"}
			st := app.Settings.For("acme/app")
			st.StandaloneFolders = &[]string{"changes", "notes"}
			if err := app.Settings.Set(st); err != nil {
				t.Fatal(err)
			}
			c.set(fl)
			app.LevelsChanged()
			if got := standaloneFolders(context.Background(), app, "acme/app"); !slices.Equal(got, c.want) {
				t.Fatalf("in force %q, want %q", got, c.want)
			}
		})
	}
	t.Run("locked by the server", func(t *testing.T) {
		t.Parallel()
		h := mergeHold{lock: &levels.Ref{Kind: levels.Server}}
		if got := h.standalone([]string{"notes"}, []string{"server"}); !slices.Equal(got, []string{"server"}) {
			t.Fatalf("in force %q, want the server's", got)
		}
	})
}
