package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/route"
)

// A repository's change page names a revert by its number in its own host's
// words, and the main host's words stay as they are (#1618).
func TestRevertsInTheHostsWords(t *testing.T) {
	t.Parallel()
	forge := &codehost.Info{Title: "Forge", Nouns: codehost.Nouns{Change: "merge request", ChangePrefix: "!"}}
	for text, want := range map[string]string{
		"Undoes #12":                           "Undoes !12",
		"This pull request reverts #12.":       "This merge request reverts !12.",
		"Pull request #51 reverts this merge.": "Merge request !51 reverts this merge.",
		"Held back by #41":                     "Held back by #41", // a task
		"Opened on GitHub, waiting for tests.": "Opened on Forge, waiting for tests.",
	} {
		if got := stepInWordsOf(forge, text); got != want {
			t.Errorf("%q, want %q", got, want)
		}
		if got := stepInWordsOf(nil, text); got != text {
			t.Errorf("the main host's %q became %q", text, got)
		}
	}
}

// treesThere is another host's reader that has a repository's files and no
// labels.
type treesThere struct {
	route.Source
	codehost.TreeReader
}

func (h treesThere) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	return h.TreeReader.DefaultBranch(ctx, owner, name)
}

func (treesThere) OpenChanges(context.Context, string, string) ([]codehost.Change, error) {
	return nil, nil
}

// Add a task offers the folders of a repository on another code host, though
// that host fills no labels picker, and promises that a reload helps only where
// folders can be read at all.
func TestAddATaskFoldersThere(t *testing.T) {
	t.Parallel()
	const repo = "forge.example:acme/web"
	app := newTaskPageTest(t, "write").app
	app.pickerHost = nil
	app.Router = &route.Router{}
	for name, tc := range map[string]struct {
		src     route.Source
		folders int
		says    string
	}{
		"lists them":      {treesThere{TreeReader: &pickerFake{head: "c1", paths: []string{"web", "web/a.css"}}}, 1, `name="paths_pick" value="web/**"`},
		"has none to ask": {onlyReads{}, 0, "can't list this repository's folders, so type them."},
	} {
		app.Router.SourceOf = func(string) route.Source { return tc.src }
		v := &taskListView{Folders: app.topFolders(t.Context(), repo), NoFolders: app.folderSource(repo) == nil}
		v.FoldersOK = len(v.Folders) > 0
		if len(v.Folders) != tc.folders || app.pickerSource(repo) != nil {
			t.Errorf("%s: folders %+v", name, v.Folders)
		}
		var b strings.Builder
		if err := app.pageTemplates("work").ExecuteTemplate(&b, "taskfields", v.FormFor(repo, "add", "", taskForm{})); err != nil {
			t.Fatal(err)
		}
		if body := b.String(); !strings.Contains(body, tc.says) || strings.Contains(body, "Reload in a minute") {
			t.Errorf("%s: want %q in:\n%s", name, tc.says, body)
		}
	}
}
