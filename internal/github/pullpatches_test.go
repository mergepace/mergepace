package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// prSeq hands each test its own pull request number: the patch cache is
// keyed by server address and number, and a server address can be reused.
var prSeq atomic.Int64

func nextPR() int { return int(prSeq.Add(1)) }

type patchHost struct {
	mu    sync.Mutex
	reads map[int]int // page → requests
	n304  int
	files int // total files the fake lists
	fail  int // status to fail with, 0 none
}

func newPatchHost(t *testing.T, h *patchHost, patchFor func(i int) string) *Client {
	t.Helper()
	h.reads = map[int]int{}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		h.mu.Lock()
		h.reads[page]++
		fail := h.fail
		h.mu.Unlock()
		if fail != 0 {
			http.Error(w, "SECRET-PATCH-TEXT", fail)
			return
		}
		etag := fmt.Sprintf(`"p%d"`, page)
		if r.Header.Get("If-None-Match") == etag {
			h.mu.Lock()
			h.n304++
			h.mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		lo, hi := (page-1)*100, page*100
		if hi > h.files {
			hi = h.files
		}
		var parts []string
		for i := lo; i < hi; i++ {
			parts = append(parts, fmt.Sprintf(`{"filename":"f%d.go","status":"modified","changes":2,"patch":%q}`, i, patchFor(i)))
		}
		w.Header().Set("ETag", etag)
		if page*100 < h.files {
			w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=%d>; rel="next"`, "http://x", page+1))
		}
		fmt.Fprint(w, "["+strings.Join(parts, ",")+"]")
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: quiet}
}

func TestPullPatchesAddedLines(t *testing.T) {
	t.Parallel()
	patch := "@@ -1,3 +1,4 @@\n a\n-b\n+B\n+C\n c\n@@ -10 +11,2 @@\n x\n+y\n\\ No newline at end of file"
	h := &patchHost{files: 1}
	c := newPatchHost(t, h, func(int) string { return patch })
	got, err := c.PullPatches(context.Background(), "o", "r", nextPR())
	if err != nil {
		t.Fatal(err)
	}
	want := []codehost.AddedLine{{Line: 2, Text: "B"}, {Line: 3, Text: "C"}, {Line: 12, Text: "y"}}
	if !got.Complete || len(got.Files) != 1 || got.Files[0].Cut || !reflect.DeepEqual(got.Files[0].Added, want) {
		t.Fatalf("got %+v, want added %v", got, want)
	}
}

func TestPullPatchesCut(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"filename":"big.go","status":"modified","changes":900},
		{"filename":"gone.go","status":"removed","changes":3},
		{"filename":"moved.go","status":"renamed","changes":0},
		{"filename":"short.go","status":"modified","changes":5,"patch":"@@ -1,2 +1,5 @@\n a\n+b"}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: quiet}
	got, err := c.PullPatches(context.Background(), "o", "r", nextPR())
	if err != nil {
		t.Fatal(err)
	}
	cuts := []bool{true, false, false, true}
	for i, f := range got.Files {
		if f.Cut != cuts[i] {
			t.Errorf("%s: cut %v, want %v", f.Path, f.Cut, cuts[i])
		}
	}
}

func TestPullPatchesOver300(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		files    int
		complete bool
		n        int
	}{{300, true, 300}, {301, false, 300}, {250, true, 250}} {
		h := &patchHost{files: c.files}
		cl := newPatchHost(t, h, func(int) string { return "@@ -0,0 +1 @@\n+x" })
		// 300 exactly: the fake sends no Link on page 3.
		got, err := cl.PullPatches(context.Background(), "o", "r", nextPR())
		if err != nil {
			t.Fatal(err)
		}
		if got.Complete != c.complete || len(got.Files) != c.n {
			t.Errorf("%d files: complete %v, %d read; want %v, %d", c.files, got.Complete, len(got.Files), c.complete, c.n)
		}
		if h.reads[4] != 0 {
			t.Errorf("%d files: read a fourth page", c.files)
		}
	}
}

func TestPullPatchesNotModified(t *testing.T) {
	t.Parallel()
	h := &patchHost{files: 120}
	c := newPatchHost(t, h, func(int) string { return "@@ -0,0 +1 @@\n+x" })
	pr := nextPR()
	first, err := c.PullPatches(context.Background(), "o", "r", pr)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.PullPatches(context.Background(), "o", "r", pr)
	if err != nil {
		t.Fatal(err)
	}
	if h.n304 != 2 || !reflect.DeepEqual(first, second) || len(second.Files) != 120 {
		t.Fatalf("304s %d, equal %v, %d files", h.n304, reflect.DeepEqual(first, second), len(second.Files))
	}
}

// No error holds patch text, and nothing is put in the shared answer cache.
func TestPullPatchesErrorsHoldNoText(t *testing.T) {
	t.Parallel()
	h := &patchHost{files: 1, fail: http.StatusInternalServerError}
	c := newPatchHost(t, h, func(int) string { return "" })
	_, err := c.PullPatches(context.Background(), "o", "r", nextPR())
	var ge *Error
	if !errors.As(err, &ge) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err %v", err)
	}

	bad := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"filename":"a","patch":"SECRET-PATCH-TEXT" 1}]`)
	}))
	defer bad.Close()
	c2 := &Client{BaseURL: bad.URL, HTTP: githubtest.HTTP(bad), Log: quiet}
	if _, err := c2.PullPatches(context.Background(), "o", "r", nextPR()); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err %v", err)
	}

	h2 := &patchHost{files: 1}
	c3 := newPatchHost(t, h2, func(int) string { return "@@ -0,0 +1 @@\n+SECRET-PATCH-TEXT" })
	if _, err := c3.PullPatches(context.Background(), "o", "r", nextPR()); err != nil {
		t.Fatal(err)
	}
	if etag, body := c3.cachedFor(context.Background(), "/repos/o/r/pulls/1/files?per_page=100&page=1"); etag != "" || len(body) != 0 {
		t.Error("patch text went into the shared answer cache")
	}
}

// Each file carries the host's line counts and a rename's old name, so
// rules can count lines per file and see the old name change too.
func TestParsePatchPageCountsAndRename(t *testing.T) {
	t.Parallel()
	got, err := parsePatchPage([]byte(`[
		{"filename":"new.go","previous_filename":"old.go","status":"renamed","additions":3,"deletions":2,"changes":5,"patch":"@@ -1 +1 @@\n-a\n+b"},
		{"filename":"big.bin","status":"modified","additions":7,"deletions":1,"changes":8},
		{"filename":"same.go","previous_filename":"same.go","status":"modified","additions":-1,"deletions":0,"changes":0,"patch":""}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []codehost.FilePatch{
		{Path: "new.go", Previous: "old.go", Additions: 3, Deletions: 2, Added: []codehost.AddedLine{{Line: 1, Text: "b"}}},
		{Path: "big.bin", Additions: 7, Deletions: 1, Cut: true},
		{Path: "same.go"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
