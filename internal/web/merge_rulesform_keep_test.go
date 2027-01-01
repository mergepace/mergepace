package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// A list typed in a box (splitList) splits at commas and line ends only, so a name with
// spaces is one entry, and a list the page drew reads back the same (#1790).
func TestRulesFormListKeepsSpaces(t *testing.T) {
	t.Parallel()
	got := splitList(" my folder/, docs/**\nneeds review\r\n\n, ,web ")
	if want := []string{"my folder/", "docs/**", "needs review", "web"}; !slices.Equal(got, want) {
		t.Fatalf("words = %q, want %q", got, want)
	}
	for _, list := range [][]string{{"my folder/**", "a b/c.go"}, {"x"}} {
		if back := splitList(strings.Join(list, "\n")); !slices.Equal(back, list) {
			t.Errorf("%q reads back as %q", list, back)
		}
	}
}

// customizeWithFiles is Customize on a site whose repository has files, kept
// once the page has read them.
func customizeWithFiles(t *testing.T, files ...string) (site string, app *Server, c *http.Client, page string) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	app.pickerHost = &pickerFake{head: "h1", paths: files}
	c = noFollow()
	page = customizePage(t, c, srv.URL)
	if _, ok := app.trees().Cached("acme/app"); !ok {
		t.Fatal("the page didn't keep the repository's files")
	}
	return srv.URL, app, c, page
}

// A folder typed with a space in its name is one pattern, the folder, never
// two: the merge rules refuse a pattern with a space in words (nothing is
// saved), where the box split it into "my" and "folder/" before.
func TestRulesFormFolderWithASpace(t *testing.T) {
	t.Parallel()
	site, app, c, page := customizeWithFiles(t, "my folder/a.go", "my folder/b.go", "web/app.ts")
	before := savedMerge(app)
	_, b := postCustomize(t, c, site, customizeFields(t, page), "add:only")
	v := customizeFields(t, b)
	n := v.Get("n")
	v.Set("r"+n+"_only_typed", "my folder/")
	_, b = postCustomize(t, c, site, v, "preview")
	w := customizeFields(t, b)
	if got := w["r"+n+"_only"]; !slices.Equal(got, []string{"my folder/**"}) {
		t.Fatalf("typed as %q, want one pattern", got)
	}
	resp, b := postCustomize(t, c, site, w, "save")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "without spaces or commas") {
		t.Fatalf("save: %d\n%s", resp.StatusCode, b)
	}
	if !samePolicy(savedMerge(app), before) {
		t.Fatal("a pattern with a space was saved")
	}
	if w := customizeFields(t, b); !slices.Equal(w["r"+n+"_only"], []string{"my folder/**"}) {
		t.Fatalf("the refused save lost the pattern: %q", w["r"+n+"_only"])
	}
}

// What a typed line covers is counted from the kept files while typing, with
// no read of the code host; one that covers nothing is refused with its text
// kept in the box, and nothing is saved.
func TestRulesFormCountsTypedFiles(t *testing.T) {
	t.Parallel()
	site, app, c, page := customizeWithFiles(t, "internal/ledger/post.go", "internal/ledger/undo.go", "web/app.ts")
	_, b := postCustomize(t, c, site, customizeFields(t, page), "add:touches")
	v := customizeFields(t, b)
	n := v.Get("n")
	if !strings.Contains(b, `id="count-`+n+`-touches"`) || !strings.Contains(b, `"action":"count:`+n+`:touches"`) && !strings.Contains(b, `&#34;action&#34;:&#34;count:`+n+`:touches&#34;`) {
		t.Fatalf("the box doesn't count while typing:\n%s", b)
	}
	app.pickerHost = nil // a count never asks the code host
	for typed, want := range map[string]string{
		"internal/ledger":              "Covers 2 files now.",
		"web/app.ts, internal/ledger/": "web/app.ts: Covers 1 file now. internal/ledger/**: Covers 2 files now.",
		"internal/legder":              "internal/legder/** covers no file in this repository.",
		"**/billing":                   "",
	} {
		w := url.Values{}
		for k, vals := range v {
			w[k] = vals
		}
		w.Set("r"+n+"_touches_typed", typed)
		resp, got := postCustomize(t, c, site, w, "count:"+n+":touches")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(got, `<p class="`) || !strings.Contains(got, `id="count-`+n+`-touches"`) || !strings.Contains(got, want) {
			t.Errorf("%q counts %d %q, want %q", typed, resp.StatusCode, got, want)
		}
	}
	// Save refuses a line that covers nothing, and keeps it as typed.
	before := savedMerge(app)
	v.Set("r"+n+"_touches_typed", "internal/legder")
	resp, b := postCustomize(t, c, site, v, "save")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "Nothing was saved. Line "+n+": internal/legder/** covers no file") {
		t.Fatalf("save of a line that covers nothing: %d\n%s", resp.StatusCode, b)
	}
	if w := customizeFields(t, b); w.Get("r"+n+"_touches_typed") != "internal/legder" {
		t.Fatalf("the typed text wasn't kept: %q", w.Get("r"+n+"_touches_typed"))
	}
	if !samePolicy(savedMerge(app), before) {
		t.Fatal("a refused line was saved")
	}
	// A redraw keeps it too; spelled right, it goes in the line.
	_, b = postCustomize(t, c, site, v, "preview")
	if w := customizeFields(t, b); w.Get("r"+n+"_touches_typed") != "internal/legder" || !strings.Contains(b, `aria-invalid="true"`) {
		t.Fatalf("a redraw lost the refused text:\n%s", b)
	}
	v.Set("r"+n+"_touches_typed", "internal/ledger")
	_, b = postCustomize(t, c, site, v, "preview")
	if w := customizeFields(t, b); w.Get("r"+n+"_touches_typed") != "" || !slices.Contains(w["r"+n+"_touches"], "internal/ledger/**") {
		t.Fatalf("a right name didn't go in the line: %v", w)
	}
}

// samePolicy says whether a and b are both unsaved or the same rules.
func samePolicy(a, b *mergerule.Policy) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameRules(*a, *b)
}

// A Save refused because the rules changed meanwhile keeps everything typed
// and picked, beside the rules as saved now; saving it then still asks about
// what gets looser first.
func TestRulesFormStaleKeepsEdits(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	p, _ := mergerule.Preset("people_approve")
	saveLines(t, app, p)
	v.Set("default_then", mergerule.AgentMerges) // looser than people approve
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Your changes are still below") || !strings.Contains(b, "The rules as saved now") {
		t.Fatalf("stale: %d\n%s", resp.StatusCode, b)
	}
	w := customizeFields(t, b)
	if w.Get("default_then") != mergerule.AgentMerges {
		t.Fatalf("the pick was lost: %q", w.Get("default_then"))
	}
	if got := savedMerge(app); got == nil || got.Default != p.Default {
		t.Fatalf("stale save saved %+v", got)
	}
	// Save again: what gets looser is asked first, nothing saved.
	resp, b = postCustomize(t, c, srv.URL, w, "save")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet.") {
		t.Fatalf("looser without the question: %d\n%s", resp.StatusCode, b)
	}
	if got := savedMerge(app); got == nil || got.Default != p.Default {
		t.Fatalf("saved looser without its Looser lines: %+v", got)
	}
}

// After Remove, the removed line keeps its place with Put it back, holding
// the focus, so nothing puts the next line's Remove under the pointer; Put it
// back brings the line back where it was.
func TestRulesFormRemoveKeepsPlace(t *testing.T) {
	t.Parallel()
	srv, _, _ := mergeSite(t)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	name2, name3 := v.Get("r2_name"), v.Get("r3_name")
	_, b := postCustomize(t, c, srv.URL, v, "remove:2")
	place, next := strings.Index(b, `id="line-removed"`), strings.Index(b, `id="line-2"`)
	if place < 0 || next < place || !strings.Contains(b, `id="line-removed" tabindex="-1" data-focus`) || !strings.Contains(b, `value="restore"`) {
		t.Fatalf("the removed line's place isn't kept:\n%s", b)
	}
	if strings.Count(b, "data-focus") != 1 {
		t.Fatalf("the focus isn't only on the removed line's place:\n%s", b)
	}
	w := customizeFields(t, b)
	if w.Get("r2_name") != name3 {
		t.Fatalf("line 2 is %q, want %q", w.Get("r2_name"), name3)
	}
	_, b = postCustomize(t, c, srv.URL, w, "restore")
	if w := customizeFields(t, b); w.Get("r2_name") != name2 || w.Get("r3_name") != name3 || !strings.Contains(b, "No changes") {
		t.Fatalf("Put it back: %v", w)
	}
	if strings.Contains(b, `id="line-removed"`) {
		t.Fatal("the removed place is still drawn after Put it back")
	}
}

// Try it takes a pull request merged in the last 30 days and says it is a
// try that changes nothing; one merged before is refused in words.
func TestTryItMergedPull(t *testing.T) {
	t.Parallel()
	srv, _, h := mergeSite(t)
	h.mu.Lock()
	h.state, h.mergedAt = "closed", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	writes := len(h.writes)
	h.mu.Unlock()
	c := noFollow()
	_, b := get(t, c, srv.URL+"/r/acme/app/merging/rules?pr=42")
	if !strings.Contains(b, "Pull request #42 (merged): the saved rules would") || !strings.Contains(b, "This was a try: nothing changed.") {
		t.Fatalf("a merged pull request can't be tried:\n%s", b)
	}
	h.mu.Lock()
	if len(h.writes) != writes {
		t.Errorf("a try wrote to the code host: %q", h.writes[writes:])
	}
	h.mu.Unlock()
	_, b = get(t, c, srv.URL+"/r/acme/app/merging/rules?pr=43")
	if !strings.Contains(b, "Pull request #43 (merged): It was merged more than 30 days ago.") {
		t.Fatalf("an old merged pull request:\n%s", b)
	}
	if !strings.Contains(b, "A try: it checks the saved rules") {
		t.Fatal("Try it doesn't say it is a try")
	}
}
