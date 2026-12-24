package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// onlyReads is a reader with only the parts every code host has.
type onlyReads struct{ route.Source }

// The pickers of a repository on another code host never read the main one,
// which could have a repository of another owner by that name.
func TestPickersReadTheRepositorysOwnHost(t *testing.T) {
	t.Parallel()
	own := new(github.Client)
	s := &Server{GitHub: new(github.Client), Router: &route.Router{}}
	s.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/app":
			return own
		case "forge.example:acme/plain":
			return onlyReads{}
		}
		return nil
	}
	for repo, want := range map[string]route.Pickers{
		"acme/app": s.GitHub, "forge.example:acme/app": own, "forge.example:acme/plain": nil,
	} {
		if got := s.pickerSource(repo); got != want {
			t.Errorf("%s: the pickers read %v, want %v", repo, got, want)
		}
	}
}

// Pages ask the router for the repository's own reader (Router.SrcOf); one
// that uses Router.Src would read a repository on another code host from the
// wrong one.
func TestPagesReadThroughSrcOf(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	src := regexp.MustCompile(`\bRouter\.Src\b`)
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
				t.Errorf("%s:%d: use Router.SrcOf(repo), not Router.Src", f, i+1)
			}
		}
	}
}
