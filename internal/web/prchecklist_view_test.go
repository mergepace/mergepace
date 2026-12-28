package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/store"
)

// The pull request checklist's two panels on Knowledge (#6112, part of #6108).

var checklistVersionRe = regexp.MustCompile(`action="/r/acme/app/settings/merge"[^>]*><input type="hidden" name="action" value="checklist_save"><input type="hidden" name="v" value="([^"]*)"`)

// checklistPage is Knowledge with panel id open.
func checklistPage(t *testing.T, c *http.Client, site, id string) string {
	t.Helper()
	_, page := get(t, c, site+"/r/acme/app/knowledge?open="+id)
	return page
}

// checklistForm is a panel's own post: every field as the page shows it.
func checklistForm(t *testing.T, page, action string, on map[string]bool, lists url.Values) url.Values {
	t.Helper()
	m := checklistVersionRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no checklist panel:\n%s", page)
	}
	v := url.Values{"action": {action}, "v": {m[1]}}
	for k, yes := range on {
		if yes {
			v.Set(k, "1")
		}
	}
	for _, k := range []string{"code_files", "test_files", "docs_files", "change_note_files"} {
		v.Set(k, lists.Get(k))
	}
	return v
}

// allOn are the three lines on, and the lists as the defaults show them.
func allOn() (map[string]bool, url.Values) {
	o := config.Default().PRChecklistInForce()
	return map[string]bool{"tests": true, "docs": true, "change_note": true}, url.Values{
		"code_files": {strings.Join(o.CodeFiles, "\n")}, "test_files": {strings.Join(o.TestFiles, "\n")},
		"docs_files": {strings.Join(o.DocsFiles, "\n")}, "change_note_files": {strings.Join(o.NoteFiles, "\n")}}
}

// The fold shows the defaults; a change to a list saves at once and only
// that list becomes the repository's own; turning a line off asks "Looser:"
// first and saves only with those lines back; "Use what is set above" clears it.
func TestChecklistFoldSaves(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	c := noFollow()
	if page := checklistPage(t, c, srv.URL, "z_listfiles"); !strings.Contains(page, "**/*_test.*") {
		t.Fatalf("no patterns:\n%s", page)
	}
	page := checklistPage(t, c, srv.URL, "r2")
	for _, want := range []string{`data-panel="r2"`, `name="tests" value="1" checked`, `name="docs" value="1" checked`, `name="change_note" value="1" checked`, "nothing waits for it"} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %q:\n%s", want, page)
		}
	}
	on, lists := allOn()
	// A list changed: saved at once, and only that list is the repository's.
	lists.Set("change_note_files", "CHANGELOG*")
	resp, page := sendMerge(t, c, srv.URL, checklistForm(t, page, checklistSave, on, lists))
	st, _ := app.Settings.Get("acme/app")
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "Saved: ") || !strings.Contains(page, "Undo</button>") ||
		st.PRChecklist == nil || !slices.Equal(st.PRChecklist.ChangeNoteFiles, []string{"CHANGELOG*"}) ||
		st.PRChecklist.TestFiles != nil || st.PRChecklist.Tests != nil {
		t.Fatalf("list: %d %s, saved %+v", resp.StatusCode, resp.Header.Get("Location"), st.PRChecklist)
	}
	page = checklistPage(t, c, srv.URL, "r2")
	if !strings.Contains(page, "CHANGELOG*") || !strings.Contains(page, "Use what is set above") {
		t.Fatalf("after saving:\n%s", page)
	}
	// The same form again changes nothing.
	resp, b := sendMerge(t, c, srv.URL, checklistForm(t, page, checklistSave, on, lists))
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, levelUnchanged) {
		t.Fatalf("same again: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Turning the tests line off is looser: asked first.
	on["tests"] = false
	form := checklistForm(t, page, checklistSave, on, lists)
	resp, b = sendMerge(t, c, srv.URL, form)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "ui-looser") || !strings.Contains(b, "Looser: the pull request checklist no longer reminds about") {
		t.Fatalf("looser: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.PRChecklist.Tests != nil {
		t.Fatalf("saved before the yes button: %+v", st.PRChecklist)
	}
	m := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindAllStringSubmatch(b, -1)
	if len(m) < 1 {
		t.Fatalf("no confirm in the answer:\n%s", b)
	}
	if resp, _ := sendMerge(t, c, srv.URL, withConfirm(form, "Looser: something else.")); resp.StatusCode != http.StatusConflict {
		t.Fatalf("wrong confirm: %d", resp.StatusCode)
	}
	resp, _ = sendMerge(t, c, srv.URL, withConfirm(form, html.UnescapeString(m[len(m)-1][1])))
	st, _ = app.Settings.Get("acme/app")
	if resp.StatusCode != http.StatusOK || st.PRChecklist.Tests == nil || *st.PRChecklist.Tests || st.PRChecklist.Docs == nil || !*st.PRChecklist.Docs {
		t.Fatalf("the yes button: %d, saved %+v", resp.StatusCode, st.PRChecklist)
	}
	// Back to what the levels above give.
	page = checklistPage(t, c, srv.URL, "r2")
	resp, _ = sendMerge(t, c, srv.URL, checklistForm(t, page, checklistReset, on, lists))
	if st, _ = app.Settings.Get("acme/app"); resp.StatusCode != http.StatusOK || st.PRChecklist != nil {
		t.Fatalf("reset: %d, saved %+v", resp.StatusCode, st.PRChecklist)
	}
}

func withConfirm(v url.Values, confirm string) url.Values {
	out := url.Values{}
	for k, x := range v {
		out[k] = x
	}
	out.Set("confirm", confirm)
	return out
}

// A list Mergepace can't use, or a page that is out of date, saves nothing.
func TestChecklistFoldRefuses(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	c := noFollow()
	page := checklistPage(t, c, srv.URL, "r2")
	on, lists := allOn()
	lists.Set("docs_files", strings.Repeat("docs/**\n", 0)+strings.Join(manyPatterns(prchecks.MaxPatterns+1), "\n"))
	resp, b := sendMerge(t, c, srv.URL, checklistForm(t, page, checklistSave, on, lists))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "Nothing was saved.") {
		t.Fatalf("too many: %d\n%s", resp.StatusCode, b)
	}
	// A stale version.
	_, lists = allOn()
	lists.Set("code_files", "**/*.go")
	form := checklistForm(t, page, checklistSave, on, lists)
	form.Set("v", "old")
	if resp, b := sendMerge(t, c, srv.URL, form); resp.StatusCode != http.StatusConflict || !strings.Contains(b, panelStale) {
		t.Fatalf("stale: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.PRChecklist != nil {
		t.Fatalf("saved %+v", st.PRChecklist)
	}
}

func manyPatterns(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "d" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + "/" + strings.Repeat("y", i/26) + "**"
	}
	return out
}

// A level above that locks the checklist refuses a change below it.
func TestChecklistLockedAbove(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
		levels.PRChecklist: {Value: prchecks.Settings{}, Lock: levels.Locked}}}}
	chain := store.StoredChain{Org: org, Repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo}}}
	off := false
	err := heldAllowed(chain, server, []store.Change{{Setting: levels.PRChecklist, Op: store.SetValue, Value: prchecks.Settings{Tests: &off}}})
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("a locked checklist changed below: %v", err)
	}
}

// Fields the form leaves as they are in force stay inherited.
func TestApplyChecklistFormKeepsInherited(t *testing.T) {
	t.Parallel()
	was := prchecks.Settings{}.InForce()
	on, lists := allOn()
	form := checklistView{Tests: on["tests"], Docs: on["docs"], ChangeNote: on["change_note"],
		Code: lists.Get("code_files"), TestFiles: lists.Get("test_files"), DocsFiles: lists.Get("docs_files"), Notes: lists.Get("change_note_files")}
	if got := applyChecklistForm(&prchecks.Settings{}, was, form); got != nil {
		t.Fatalf("an unchanged form set %+v", got)
	}
	form.Docs = false
	got := applyChecklistForm(&prchecks.Settings{}, was, form)
	if got == nil || got.Docs == nil || *got.Docs || got.CodeFiles != nil {
		t.Fatalf("docs off: %+v", got)
	}
	if l := checklistLooser(was, got.InForce()); len(l) != 1 || !strings.Contains(l[0], "docs") {
		t.Fatalf("looser lines: %v", l)
	}
	if l := checklistLooser(got.InForce(), was); len(l) != 0 {
		t.Fatalf("turning a line on is not looser: %v", l)
	}
}
