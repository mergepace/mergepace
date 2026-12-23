package bitbucket

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// One read of the list, after the redirect Bitbucket answers with first.
func TestChangedPathsIsOneRead(t *testing.T) {
	t.Parallel()
	f := &fake{}
	a, id := ctxRepo(t, f)
	before := f.callCount()
	got, err := a.ChangedPaths(context.Background(), id, 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.go", "old/b.go", "new/b.go", "c.go"} // both names of a rename, each once
	if !slices.Equal(got, want) {
		t.Errorf("paths = %v, want %v", got, want)
	}
	if n := f.callCount() - before; n != 2 {
		t.Errorf("made %d calls, want 2: the redirect and one page", n)
	}
	if q := f.queries[len(f.queries)-1]; !strings.Contains(q, "pagelen=500") {
		t.Errorf("query %q doesn't ask for the largest page", q)
	}
}

func TestChangedPathsNeverReadsASecondPage(t *testing.T) {
	t.Parallel()
	f := &fake{pageLen: 2}
	a, id := ctxRepo(t, f)
	before := f.callCount()
	got, err := a.ChangedPaths(context.Background(), id, 7)
	if err != nil {
		t.Fatal(err)
	}
	// The host cut the list at its first page: replay counts what it is given.
	if want := []string{"a.go", "old/b.go", "new/b.go"}; !slices.Equal(got, want) {
		t.Errorf("paths = %v, want %v", got, want)
	}
	if n := f.callCount() - before; n != 2 {
		t.Errorf("made %d calls, want 2: the redirect and one page", n)
	}
}

func TestChangedPathsFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := "/2.0/repositories/" + wsUUID + "/" + repoUUID + "/pullrequests/"
	for _, st := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		a, id := ctxRepo(t, &fake{status: map[string]int{base + "7/diffstat": st}})
		got, err := a.ChangedPaths(ctx, id, 7)
		if err == nil || got != nil {
			t.Errorf("%d: got %v, %v; want an error", st, got, err)
		}
		if st != http.StatusInternalServerError && !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("%d: %v, want ErrNotFound", st, err)
		}
	}
	for name, body := range map[string]string{
		"not JSON":      `<html>oops</html>`,
		"no list":       `{"pagelen":500}`,
		"a wrong list":  `{"values":"x"}`,
		"an empty body": ``,
	} {
		f := &fake{}
		f.extra = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != base+"7/diffstat" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
			return true
		}
		a, id := ctxRepo(t, f)
		if got, err := a.ChangedPaths(ctx, id, 7); err == nil || got != nil {
			t.Errorf("%s: got %v, %v; want an error", name, got, err)
		}
	}
	a, id := ctxRepo(t, &fake{})
	for _, n := range []int{0, -1} {
		if _, err := a.ChangedPaths(ctx, id, n); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ChangedPaths(%d): %v", n, err)
		}
	}
	if _, err := a.ChangedPaths(ctx, repoUUID+"x", 7); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a repository that isn't known: %v", err)
	}
}
