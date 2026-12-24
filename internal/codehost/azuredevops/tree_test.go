package azuredevops

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

const (
	treeHead = "abcdef0123456789abcdef0123456789abcdef01"
	treeOwn  = "acme/Web App"
)

// treeFake answers the reads of project "Web App", repository "api".
// big > 0 makes the tree that many files; pages splits it by continuation
// token.
type treeFake struct {
	big     int
	pages   bool
	itemsN  atomic.Int32
	wrongOK bool // answer a file read with the sign-in page (203)
}

func (f *treeFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("api-version") != apiVersion {
		http.Error(w, "api-version", http.StatusBadRequest)
		return
	}
	const base = "/acme/Web%20App/_apis/git/repositories/"
	p := r.URL.EscapedPath()
	q := r.URL.Query()
	switch {
	case p == base+"api":
		fmt.Fprint(w, `{"id":"`+repoID+`","defaultBranch":"refs/heads/trunk"}`)
	case p == base+"empty":
		fmt.Fprint(w, `{"id":"`+repoID+`"}`)
	case p == base+"api/refs":
		fmt.Fprint(w, `{"value":[{"name":"refs/heads/main-old","objectId":"`+strings.Repeat("1", 40)+`"},{"name":"refs/heads/main","objectId":"`+strings.ToUpper(treeHead)+`"}]}`)
	case p == base+"broken/refs":
		http.Error(w, "boom", http.StatusInternalServerError)
	case p == base+"api/items" && q.Get("recursionLevel") == "Full":
		f.itemsN.Add(1)
		if q.Get("scopePath") != "/" || q.Get("versionDescriptor.versionType") != "commit" || q.Get("versionDescriptor.version") != treeHead {
			http.Error(w, "query", http.StatusBadRequest)
			return
		}
		f.tree(w, q)
	case p == base+"broken/items":
		http.Error(w, "boom", http.StatusInternalServerError)
	case p == base+"odd/items":
		fmt.Fprint(w, `{"count":1}`)
	case p == base+"api/items" && q.Get("$format") == "octetStream":
		if f.wrongOK {
			w.WriteHeader(http.StatusNonAuthoritativeInfo)
			return
		}
		switch q.Get("path") {
		case "/CODEOWNERS":
			fmt.Fprint(w, "* @dev\n")
		case "/big.bin":
			w.Write(make([]byte, maxFileBytes+1))
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *treeFake) tree(w http.ResponseWriter, q url.Values) {
	items := []string{`{"path":"/","isFolder":true}`, `{"path":"/src","isFolder":true}`, `{"path":"/src/a.go","isFolder":false}`}
	for i := 0; i < f.big; i++ {
		items = append(items, fmt.Sprintf(`{"path":"/f/%05d","isFolder":false}`, i))
	}
	if f.pages {
		tok := q.Get("continuationToken")
		switch tok {
		case "":
			items = items[:3]
			w.Header().Set(continuationHeader, "two")
		case "two":
			items = []string{`{"path":"/README.md","isFolder":false}`}
		}
	}
	fmt.Fprint(w, `{"count":`+fmt.Sprint(len(items))+`,"value":[`+strings.Join(items, ",")+`]}`)
}

func treeAdapter(t *testing.T, f *treeFake) *Adapter {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return newAdapter(t, srv)
}

func TestDefaultBranchAndBranchHead(t *testing.T) {
	t.Parallel()
	a := treeAdapter(t, &treeFake{})
	ctx := t.Context()
	if b, err := a.DefaultBranch(ctx, treeOwn, "api"); err != nil || b != "trunk" {
		t.Fatalf("DefaultBranch = %q, %v", b, err)
	}
	if _, err := a.DefaultBranch(ctx, treeOwn, "empty"); !errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("a repository with no branch: err = %v", err)
	}
	// Only the branch itself, not another that starts the same way.
	if h, err := a.BranchHead(ctx, treeOwn, "api", "main"); err != nil || h != treeHead {
		t.Fatalf("BranchHead = %q, %v", h, err)
	}
	if _, err := a.BranchHead(ctx, treeOwn, "api", "mai"); !errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("a branch that isn't there: err = %v", err)
	}
	if _, err := a.BranchHead(ctx, treeOwn, "broken", "main"); err == nil || errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("a 500 must be an error, got %v", err)
	}
}

func TestTreePathsOnePageAndMoreThanOne(t *testing.T) {
	t.Parallel()
	for _, pages := range []bool{false, true} {
		a := treeAdapter(t, &treeFake{pages: pages})
		paths, complete, err := a.TreePaths(t.Context(), treeOwn, "api", strings.ToUpper(treeHead))
		if err != nil || !complete {
			t.Fatalf("pages=%v: complete=%v err=%v", pages, complete, err)
		}
		want := []string{"src", "src/a.go"}
		if pages {
			want = append(want, "README.md")
		}
		if strings.Join(paths, ",") != strings.Join(want, ",") {
			t.Fatalf("pages=%v: paths = %v, want %v", pages, paths, want)
		}
	}
}

func TestTreePathsStopsAtTheCap(t *testing.T) {
	t.Parallel()
	f := &treeFake{big: maxTreeEntries + 10}
	a := treeAdapter(t, f)
	paths, complete, err := a.TreePaths(t.Context(), treeOwn, "api", treeHead)
	if err != nil || complete || len(paths) != maxTreeEntries {
		t.Fatalf("len=%d complete=%v err=%v", len(paths), complete, err)
	}
}

func TestTreePathsBodyCutShortIsIncomplete(t *testing.T) {
	t.Parallel()
	// Under the cap in entries, but more bytes than Mergepace reads.
	f := &treeFake{big: 30000}
	a := treeAdapter(t, f)
	// Far longer than the test needs, so a slow runner can't turn the
	// cut body into a timeout; only a broken run reaches it.
	a.http.HTTP.Timeout = 10 * time.Minute
	a.http.Timeout = 10 * time.Minute
	paths, complete, err := a.TreePaths(t.Context(), treeOwn, "api", treeHead)
	if err != nil || complete || len(paths) == 0 || len(paths) > maxTreeEntries {
		t.Fatalf("len=%d complete=%v err=%v", len(paths), complete, err)
	}
}

func TestTreePathsFailsClosed(t *testing.T) {
	t.Parallel()
	a := treeAdapter(t, &treeFake{})
	for _, name := range []string{"broken", "odd"} {
		if p, c, err := a.TreePaths(t.Context(), treeOwn, name, treeHead); err == nil || c || p != nil {
			t.Fatalf("%s: paths=%v complete=%v err=%v, want an error", name, p, c, err)
		}
	}
	// Not a commit ID: refused before any call.
	if _, _, err := a.TreePaths(t.Context(), treeOwn, "api", "main"); !errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()
	a := treeAdapter(t, &treeFake{})
	ctx := t.Context()
	body, found, err := a.ReadFile(ctx, treeOwn, "api", treeHead, ".././CODEOWNERS")
	if err == nil && found {
		t.Fatalf("a path with .. must be refused, got %q", body)
	}
	body, found, err = a.ReadFile(ctx, treeOwn, "api", treeHead, "CODEOWNERS")
	if err != nil || !found || string(body) != "* @dev\n" {
		t.Fatalf("found file: %q %v %v", body, found, err)
	}
	if body, found, err = a.ReadFile(ctx, treeOwn, "api", treeHead, "nothing"); err != nil || found || body != nil {
		t.Fatalf("missing file: %q %v %v", body, found, err)
	}
	if _, found, err = a.ReadFile(ctx, treeOwn, "api", treeHead, "big.bin"); err == nil || found {
		t.Fatalf("a file over the cap must be an error: found=%v err=%v", found, err)
	}
	if _, found, err = a.ReadFile(ctx, treeOwn, "broken", treeHead, "CODEOWNERS"); err == nil || found {
		t.Fatalf("a 500 must be an error: found=%v err=%v", found, err)
	}
}

func TestReadFileSignInPageIsAnError(t *testing.T) {
	t.Parallel()
	a := treeAdapter(t, &treeFake{wrongOK: true})
	if _, found, err := a.ReadFile(t.Context(), treeOwn, "api", treeHead, "CODEOWNERS"); err == nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
}

func TestOwnerAndNameAreCheckedBeforeAnyCall(t *testing.T) {
	t.Parallel()
	f := &treeFake{}
	a := treeAdapter(t, f)
	ctx := t.Context()
	bad := [][2]string{
		{"acme/../x", "api"}, {"acme/Web App/..", "api"}, {"", "api"}, {"acme", "api"}, {"acme/", "api"},
		{"other/Web App", "api"}, {"acme/Web App/extra", "api"},
		{treeOwn, ""}, {treeOwn, ".."}, {treeOwn, "a/b"}, {treeOwn, "../api"}, {treeOwn, "a\\b"},
	}
	for _, c := range bad {
		o, n := c[0], c[1]
		if _, err := a.DefaultBranch(ctx, o, n); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("DefaultBranch(%q, %q): err = %v", o, n, err)
		}
		if _, err := a.BranchHead(ctx, o, n, "main"); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("BranchHead(%q, %q): err = %v", o, n, err)
		}
		if _, _, err := a.TreePaths(ctx, o, n, treeHead); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("TreePaths(%q, %q): err = %v", o, n, err)
		}
		if _, _, err := a.ReadFile(ctx, o, n, treeHead, "x"); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ReadFile(%q, %q): err = %v", o, n, err)
		}
	}
	if f.itemsN.Load() != 0 {
		t.Fatal("a refused name reached the API")
	}
}
