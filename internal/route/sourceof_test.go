package route

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// otherHost is a reader with only the parts every code host has.
type otherHost struct{ Source }

// TestEachRepositoryFromItsOwnHost: two repositories on two code hosts are
// each read from their own, and what only the first host can do (issues) is
// not used for the other.
func TestEachRepositoryFromItsOwnHost(t *testing.T) {
	t.Parallel()
	const there = "forge.example:acme/app"
	other := baseFake()
	other.open, other.files = []github.PullRequest{{Number: 77}}, map[int][]string{77: {"api/openapi.yaml"}}
	r := newRouter(t, baseFake())
	r.SourceOf = func(repo string) Source {
		if strings.HasPrefix(repo, "forge.example:") {
			return otherHost{other}
		}
		return nil
	}
	for _, c := range []struct {
		repo   string
		issues bool
	}{{"acme/app", true}, {there, false}} {
		if got := len(r.sources(c.repo, r.Config)) == 1; got != c.issues {
			t.Errorf("%s: reads issues %v, want %v", c.repo, got, c.issues)
		}
		st, err := r.Status(context.Background(), c.repo)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range st.InFlight {
			found = found || f.PR == 77
		}
		if found == c.issues {
			t.Errorf("%s: shows the other host's pull request %v, want %v", c.repo, found, !c.issues)
		}
	}
}

// Every read asks for the repository's own reader (SrcOf): one that uses Src
// itself would read a repository on another code host from the wrong one.
func TestOnlySrcOfReadsSrc(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	src := regexp.MustCompile(`\br\.Src\b`)
	uses := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if code, _, _ := strings.Cut(line, "//"); src.MatchString(code) {
				if uses++; uses > 1 {
					t.Errorf("%s:%d: use r.SrcOf(repo), not r.Src", f, i+1)
				}
			}
		}
	}
	if uses != 1 {
		t.Errorf("r.Src is used %d times, want once, in SrcOf", uses)
	}
}
