package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestCompareCommits(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/app/compare/aaa...bbb" && r.URL.Query().Get("per_page") == "100":
			io.WriteString(w, `{"status":"ahead","ahead_by":2,
				"commits":[{"sha":"c1"},{"sha":"c2"}],
				"files":[{"filename":"internal/web/a.go"},{"filename":"docs/new.md","previous_filename":"docs/old.md"}]}`)
		case r.URL.Path == "/repos/acme/app/compare/aaa...big":
			var files []string
			for i := range compareFilesMax {
				files = append(files, fmt.Sprintf(`{"filename":"f%d.go"}`, i))
			}
			io.WriteString(w, `{"status":"ahead","ahead_by":1,"commits":[{"sha":"c3"}],"files":[`+strings.Join(files, ",")+`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.CompareCommits(context.Background(), "acme", "app", "aaa", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "ahead" || got.AheadBy != 2 || !slices.Equal(got.Commits, []string{"c1", "c2"}) || !got.FilesComplete {
		t.Fatalf("got %+v", got)
	}
	if !slices.Equal(got.Files, []string{"internal/web/a.go", "docs/new.md", "docs/old.md"}) {
		t.Fatalf("files %v, want both names of the renamed one", got.Files)
	}
	big, err := c.CompareCommits(context.Background(), "acme", "app", "aaa", "big")
	if err != nil || big.FilesComplete {
		t.Fatalf("a full page of files must count as maybe cut short: complete %v, err %v", big.FilesComplete, err)
	}
	if _, err := c.CompareCommits(context.Background(), "acme", "app", "aaa", "gone"); err == nil {
		t.Fatal("a refused read must be an error")
	}
}

// #5061: the compare gives each file's patch as a patch ID, its merge
// base, and leaves a file whose patch and blob are both missing unread.
func TestCompareCommitsPatches(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/compare/main...aaa":
			io.WriteString(w, `{"status":"ahead","ahead_by":1,"merge_base_commit":{"sha":"mb1"},"commits":[{"sha":"aaa"}],
				"files":[{"filename":"a.go","status":"modified","sha":"b1","patch":"@@ -1,2 +1,2 @@\n x\n-old\n+new"},
					{"filename":"logo.png","status":"modified","sha":"b2"},
					{"filename":"new.md","previous_filename":"old.md","status":"renamed","sha":"b3"},
					{"filename":"gone.bin","status":"removed","sha":"b4"}]}`)
		case "/repos/acme/app/compare/main...bbb":
			io.WriteString(w, `{"status":"ahead","ahead_by":3,"merge_base_commit":{"sha":"mb2"},"commits":[{"sha":"bbb"}],
				"files":[{"filename":"a.go","status":"modified","sha":"b9","patch":"@@ -40,2 +40,2 @@ func f()\n x\n-old\n+new"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	a, err := c.CompareCommits(context.Background(), "acme", "app", "main", "aaa")
	if err != nil {
		t.Fatal(err)
	}
	if a.MergeBase != "mb1" {
		t.Errorf("merge base %q, want mb1", a.MergeBase)
	}
	if a.Patches["a.go"] == "" || a.Patches["logo.png"] == "" || a.Patches["new.md"] == "" || a.Patches["new.md"] != a.Patches["old.md"] {
		t.Errorf("patches %v: want an ID for a patch, for a blob and for both names of a rename", a.Patches)
	}
	if id, ok := a.Patches["gone.bin"]; !ok || id != "" {
		t.Errorf("a removed file with no patch must be listed and unread, got %q, %v", id, ok)
	}
	b, err := c.CompareCommits(context.Background(), "acme", "app", "main", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if b.Patches["a.go"] != a.Patches["a.go"] {
		t.Errorf("the same change at other line numbers must have the same patch ID: %q vs %q", a.Patches["a.go"], b.Patches["a.go"])
	}
}

// Added lists only the files the commits surely add (#498): not a changed,
// removed, renamed or copied one, nor a path a rename also took away, a
// submodule pointer, or a file whose patch GitHub left out.
func TestCompareCommitsAdded(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"status":"ahead","ahead_by":1,"commits":[{"sha":"c1"}],"files":[
			{"filename":"n/added.md","status":"added","patch":"@@ -0,0 +1 @@\n+x"},
			{"filename":"n/changed.md","status":"modified","patch":"@@ -1 +1 @@\n-x\n+y"},
			{"filename":"n/removed.md","status":"removed","patch":"@@ -1 +0,0 @@\n-x"},
			{"filename":"n/new.md","previous_filename":"n/old.md","status":"renamed"},
			{"filename":"n/old.md","status":"added","patch":"@@ -0,0 +1 @@\n+x"},
			{"filename":"n/copy.md","status":"copied","patch":"@@ -0,0 +1 @@\n+x"},
			{"filename":"n/lib","status":"added","patch":"@@ -0,0 +1 @@\n+Subproject commit 0123456789012345678901234567890123456789"},
			{"filename":"n/shot.png","status":"added","sha":"b1"},
			{"filename":"n/nostatus.md","patch":"@@ -0,0 +1 @@\n+x"}]}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.CompareCommits(context.Background(), "acme", "app", "aaa", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Added, []string{"n/added.md"}) {
		t.Fatalf("added %q, want only n/added.md", got.Added)
	}
}
