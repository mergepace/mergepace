package bitbucket

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

const treeBase = "/2.0/repositories/acme/app"

func entry2(path, typ string) map[string]any { return map[string]any{"path": path, "type": typ} }

func TestTreeDefaultBranchAndHead(t *testing.T) {
	t.Parallel()
	sha := hx('a')
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case treeBase + "/refs/branches/feat/x":
			jsonOut(w, map[string]any{"target": map[string]any{"hash": sha}})
		case treeBase + "/refs/branches/bad":
			jsonOut(w, map[string]any{"target": map[string]any{"hash": "nope"}})
		default:
			return false
		}
		return true
	}
	a, _ := setup(t, f)
	ctx := t.Context()
	if b, err := a.DefaultBranch(ctx, "acme", "app"); err != nil || b != "main" {
		t.Fatalf("DefaultBranch = %q, %v", b, err)
	}
	if h, err := a.BranchHead(ctx, "acme", "app", "feat/x"); err != nil || h != sha {
		t.Fatalf("BranchHead = %q, %v", h, err)
	}
	if _, err := a.BranchHead(ctx, "acme", "app", "bad"); err == nil {
		t.Error("a head that isn't a commit was accepted")
	}
	if _, err := a.BranchHead(ctx, "acme", "app", "a..b"); err == nil {
		t.Error("a branch with .. was accepted")
	}
	f.status = map[string]int{"/2.0/repositories/acme/app": 500}
	if _, err := a.DefaultBranch(ctx, "acme", "app"); err == nil {
		t.Error("a 500 was not an error")
	}
}

func TestTreePathsPages(t *testing.T) {
	t.Parallel()
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != treeBase+"/src/"+hx('a')+"/" {
			return false
		}
		q := r.URL.Query()
		if q.Get("max_depth") == "" || q.Get("pagelen") != "100" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}
		if q.Get("page") == "2" {
			jsonOut(w, map[string]any{"values": []any{entry2("src/b.go", "commit_file"), entry2("mod", "commit_submodule")}})
			return true
		}
		q.Set("page", "2")
		jsonOut(w, map[string]any{
			"values": []any{entry2("src", "commit_directory"), entry2("src/a.go", "commit_file")},
			"next":   "https://" + r.Host + r.URL.Path + "?" + q.Encode(),
		})
		return true
	}
	a, _ := setup(t, f)
	paths, complete, err := a.TreePaths(t.Context(), "acme", "app", hx('a'))
	if err != nil || !complete || strings.Join(paths, ",") != "src,src/a.go,src/b.go" {
		t.Fatalf("TreePaths = %v, %v, %v", paths, complete, err)
	}
}

func TestTreePathsCutAtMax(t *testing.T) {
	t.Parallel()
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, treeBase+"/src/") {
			return false
		}
		var vals []any
		for i := 0; i < 100; i++ {
			vals = append(vals, entry2(fmt.Sprintf("f%d", i), "commit_file"))
		}
		// Every page has a next page: a tree that never ends.
		q := r.URL.Query()
		q.Set("page", fmt.Sprint(len(r.URL.RawQuery)))
		jsonOut(w, map[string]any{"values": vals, "next": "https://" + r.Host + r.URL.Path + "?" + q.Encode()})
		return true
	}
	a, _ := setup(t, f)
	paths, complete, err := a.TreePaths(t.Context(), "acme", "app", hx('a'))
	if err != nil || complete || len(paths) == 0 {
		t.Fatalf("TreePaths = %d paths, complete %v, %v", len(paths), complete, err)
	}
	if len(paths) > maxTreeEntries {
		t.Errorf("%d paths, over the cap", len(paths))
	}
}

func TestTreePathsCutAtMaxEntries(t *testing.T) {
	t.Parallel()
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, treeBase+"/src/") {
			return false
		}
		var vals []any
		for i := 0; i < maxTreeEntries+5; i++ {
			vals = append(vals, entry2(fmt.Sprintf("f%d", i), "commit_file"))
		}
		jsonOut(w, map[string]any{"values": vals})
		return true
	}
	a, _ := setup(t, f)
	paths, complete, err := a.TreePaths(t.Context(), "acme", "app", hx('a'))
	if err != nil || complete || len(paths) != maxTreeEntries {
		t.Fatalf("TreePaths = %d paths, complete %v, %v", len(paths), complete, err)
	}
}

func TestTreePathsDeepFolderIncomplete(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat("d/", treeDepth-1) + "d"
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		jsonOut(w, map[string]any{"values": []any{entry2(deep, "commit_directory")}})
		return strings.HasPrefix(r.URL.Path, treeBase+"/src/")
	}
	a, _ := setup(t, f)
	if _, complete, err := a.TreePaths(t.Context(), "acme", "app", hx('a')); err != nil || complete {
		t.Fatalf("complete = %v, %v; a folder at the depth limit may hold more", complete, err)
	}
}

func TestTreePathsErrors(t *testing.T) {
	t.Parallel()
	for name, serve := range map[string]func(w http.ResponseWriter, r *http.Request){
		"500":      func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"not json": func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>") },
		"other host": func(w http.ResponseWriter, r *http.Request) {
			jsonOut(w, map[string]any{"next": "https://evil.example/x"})
		},
	} {
		f := &fake{}
		f.extra = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasPrefix(r.URL.Path, treeBase+"/src/") {
				return false
			}
			serve(w, r)
			return true
		}
		a, _ := setup(t, f)
		if _, complete, err := a.TreePaths(t.Context(), "acme", "app", hx('a')); err == nil || complete {
			t.Errorf("%s: err = %v, complete = %v; want an error", name, err, complete)
		}
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case treeBase + "/src/" + hx('a') + "/docs/a b.md":
			fmt.Fprint(w, "hello")
		case treeBase + "/src/" + hx('a') + "/boom":
			w.WriteHeader(500)
		case treeBase + "/src/" + hx('a') + "/big":
			fmt.Fprint(w, strings.Repeat("x", 2<<20))
		case treeBase + "/src/" + hx('a') + "/gone":
			w.WriteHeader(404)
		default:
			return false
		}
		return true
	}
	a, _ := setup(t, f)
	ctx := t.Context()
	body, found, err := a.ReadFile(ctx, "acme", "app", hx('a'), "docs/a b.md")
	if err != nil || !found || string(body) != "hello" {
		t.Fatalf("ReadFile = %q, %v, %v", body, found, err)
	}
	if _, found, err := a.ReadFile(ctx, "acme", "app", hx('a'), "gone"); err != nil || found {
		t.Errorf("missing file: found %v, err %v; want not found, no error", found, err)
	}
	if _, found, err := a.ReadFile(ctx, "acme", "app", hx('a'), "boom"); err == nil || found {
		t.Errorf("500: found %v, err %v; want an error", found, err)
	}
	if _, found, err := a.ReadFile(ctx, "acme", "app", hx('a'), "big"); err == nil || found {
		t.Errorf("too big: found %v, err %v; want an error", found, err)
	}
}

func TestTreeRefusesBadNames(t *testing.T) {
	t.Parallel()
	f := &fake{}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		t.Errorf("a bad name reached the API: %s", r.URL.Path)
		return false
	}
	a, _ := setup(t, f)
	ctx := t.Context()
	n := f.callCount()
	for _, o := range [][2]string{{"..", "app"}, {"acme", "../x"}, {"", "app"}, {"acme", ""}, {"a/b", "app"}, {"acme", "a?b"}} {
		if _, err := a.DefaultBranch(ctx, o[0], o[1]); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("DefaultBranch(%q, %q) err = %v", o[0], o[1], err)
		}
		if _, err := a.BranchHead(ctx, o[0], o[1], "main"); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("BranchHead(%q, %q) err = %v", o[0], o[1], err)
		}
		if _, _, err := a.TreePaths(ctx, o[0], o[1], hx('a')); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("TreePaths(%q, %q) err = %v", o[0], o[1], err)
		}
		if _, _, err := a.ReadFile(ctx, o[0], o[1], hx('a'), "x"); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ReadFile(%q, %q) err = %v", o[0], o[1], err)
		}
	}
	for _, p := range []string{"", "../x", "a/../b", "/a", "a//b", "./a"} {
		if _, _, err := a.ReadFile(ctx, "acme", "app", hx('a'), p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ReadFile path %q err = %v", p, err)
		}
	}
	if _, _, err := a.ReadFile(ctx, "acme", "app", "a..b", "x"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ReadFile ref a..b err = %v", err)
	}
	if _, _, err := a.TreePaths(ctx, "acme", "app", "../x"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("TreePaths commit ../x err = %v", err)
	}
	if got := f.callCount(); got != n {
		t.Errorf("%d calls reached the API for bad names", got-n)
	}
}
