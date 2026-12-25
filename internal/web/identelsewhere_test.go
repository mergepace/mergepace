package web

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/route"
)

// The main host's client gives hostsource.Files the main host's files.
var _ hostsource.MainFiles = (*github.Client)(nil)

// identReader is a reader on another host that knows its repository's ID, or
// says why it doesn't.
type identReader struct {
	route.Source
	id  string
	err error
}

func (r identReader) Ident(context.Context) (string, string, error) {
	return "forge.example", r.id, r.err
}

// A repository on another code host has the ID it has there. When that can't be
// read it has none: the main host is never asked, though it could have one by
// the same name.
func TestRepositoryIDFromItsOwnHost(t *testing.T) {
	t.Parallel()
	s := &Server{Now: time.Now, GitHub: &github.Client{BaseURL: "https://api.github.com"}, Router: &route.Router{}}
	s.RepoIDs = &github.RepoIDs{Fetch: func(_ context.Context, owner, _ string) (string, error) {
		if owner != "acme" {
			t.Errorf("the main host was asked for %s's repository", owner)
		}
		return "1", nil
	}}
	s.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/app":
			return identReader{id: "70"}
		case "forge.example:acme/lost":
			return identReader{err: errors.New("no connection")}
		case "forge.example:acme/plain":
			return onlyReads{}
		}
		return nil
	}
	type at struct{ host, id string }
	for repo, want := range map[string]at{
		"acme/app":                 {"github.com", "1"},
		"forge.example:acme/app":   {"forge.example", "70"},
		"forge.example:acme/lost":  {},
		"forge.example:acme/plain": {},
	} {
		ctx := context.Background()
		var now, kept, page at
		now.host, now.id = s.CurrentRepoID(ctx, repo)
		page.host, page.id = s.cachedRepoID(ctx, repo)
		read := s.readRepoID(keptIDsOnly(ctx), repo)
		kept = at{read.host, read.id}
		if now != want || kept != want || page != want || !read.byID {
			t.Errorf("%s: %+v now, %+v kept, %+v on the page; want %+v", repo, now, kept, page, want)
		}
	}
}
