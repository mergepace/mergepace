package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// ownList is a RepoListStore holding one person's list.
type ownList struct {
	repos []string
	at    time.Time
}

func (l ownList) SaveRepoList(context.Context, string, []string, time.Time) error { return nil }
func (l ownList) DeleteRepoList(context.Context, string) error                    { return nil }
func (l ownList) RepoList(_ context.Context, key string) ([]string, time.Time, bool, error) {
	return l.repos, l.at, key == "u1" && !l.at.IsZero(), nil
}

// myReposSite is a server installed on repositories of three owners, for a
// person who may write in acme/app and read the rest: other/public because
// anyone may, other/private because they were let in. asked lists the
// repositories whose permission was asked for.
func myReposSite(t *testing.T) (app *Server, asked func() []string) {
	t.Helper()
	repos := map[string]struct {
		perm    string
		private bool
	}{"acme/app": {"write", true}, "acme/site": {"read", false}, "other/public": {"read", false}, "other/private": {"read", true}}
	var mu sync.Mutex
	var seen []string
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/app/installations":
			io.WriteString(w, `[{"id":7,"account":{"login":"acme","id":50}}]`)
		case path == "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case path == "/installation/repositories":
			var all []string
			for name, repo := range repos {
				all = append(all, fmt.Sprintf(`{"full_name":%q,"private":%v}`, name, repo.private))
			}
			io.WriteString(w, `{"total_count":4,"repositories":[`+strings.Join(all, ",")+`]}`)
		default:
			name, rest, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"), "/")
			short, tail, _ := strings.Cut(rest, "/")
			name += "/" + short
			repo, ok := repos[name]
			switch {
			case !ok:
				http.NotFound(w, r)
			case tail == "installation":
				io.WriteString(w, `{"id":7}`)
			case tail == "collaborators/octo/permission":
				mu.Lock()
				seen = append(seen, name)
				mu.Unlock()
				fmt.Fprintf(w, `{"permission":%q,"user":{"id":1,"login":"octo"}}`, repo.perm)
			case tail == "":
				fmt.Fprintf(w, `{"id":9,"full_name":%q,"private":%v,"default_branch":"main","owner":{"id":50}}`, name, repo.private)
			default:
				http.NotFound(w, r)
			}
		}
	}))
	t.Cleanup(gh.Close)
	a := ghapp.New(1, testAppKey(t), gh.URL)
	a.HTTP = githubtest.HTTP(gh)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: a.RepoToken}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.App = a
	return app, func() []string {
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(seen)
		return slices.Clone(seen)
	}
}

func myReposNames(t *testing.T, app *Server) []string {
	t.Helper()
	list, skipped, err := app.visibleRepos(context.WithValue(t.Context(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1}))
	if err != nil || skipped != 0 {
		t.Fatalf("skipped %d, err %v", skipped, err)
	}
	var names []string
	for _, one := range list {
		names = append(names, one["repo"])
	}
	slices.Sort(names)
	return names
}

// my_repos lists a person's own repositories: a public one they may only
// read, as anyone may, isn't theirs.
func TestMyReposLeavesOutPublicRepositoriesAnyoneReads(t *testing.T) {
	t.Parallel()
	app, _ := myReposSite(t)
	if got, want := myReposNames(t, app), []string{"acme/app", "other/private"}; !slices.Equal(got, want) {
		t.Errorf("my_repos = %v, want %v", got, want)
	}
}

// With the person's own recent list, only its repositories and their
// owners' are asked about, and a public one on that list is listed.
func TestMyReposAsksOnlyAboutTheirOwners(t *testing.T) {
	t.Parallel()
	app, asked := myReposSite(t)
	app.KeepRepoLists(ownList{repos: []string{"acme/site"}, at: app.Now().Add(-time.Hour)})
	if got, want := myReposNames(t, app), []string{"acme/app", "acme/site"}; !slices.Equal(got, want) {
		t.Errorf("my_repos = %v, want %v", got, want)
	}
	if got, want := asked(), []string{"acme/app", "acme/site"}; !slices.Equal(got, want) {
		t.Errorf("asked about %v, want %v", got, want)
	}
}

// A list too old to go by leaves nothing out: every repository is asked
// about.
func TestMyReposOldListAsksAboutAll(t *testing.T) {
	t.Parallel()
	app, asked := myReposSite(t)
	app.KeepRepoLists(ownList{repos: []string{"acme/site"}, at: app.Now().Add(-ownListFor)})
	if got, want := myReposNames(t, app), []string{"acme/app", "acme/site", "other/private"}; !slices.Equal(got, want) {
		t.Errorf("my_repos = %v, want %v", got, want)
	}
	if got := asked(); len(got) != 4 {
		t.Errorf("asked about %v, want all four", got)
	}
}

// roleOfConnected is a reader on another code host that gives the person a
// role in its repository.
type roleOfConnected struct {
	route.Source
	role codehost.Role
}

func (r roleOfConnected) Role(context.Context, int64) (codehost.Role, error) { return r.role, nil }

// A connected repository on another code host is on the person's own list
// though the App isn't installed there: my_repos lists it, with the role its
// host gives them.
func TestMyReposListsConnectedRepositories(t *testing.T) {
	t.Parallel()
	app, _ := myReposSite(t)
	app.KeepRepoLists(ownList{repos: []string{"forge.example:acme/mine", "forge.example:acme/theirs"}, at: app.Now().Add(-time.Hour)})
	app.Router = &route.Router{}
	app.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/mine":
			return roleOfConnected{role: codehost.RoleMember}
		case "forge.example:acme/theirs":
			return roleOfConnected{role: codehost.RoleNone}
		}
		return nil
	}
	if got, want := myReposNames(t, app), []string{"forge.example:acme/mine"}; !slices.Equal(got, want) {
		t.Errorf("my_repos = %v, want %v", got, want)
	}
}
