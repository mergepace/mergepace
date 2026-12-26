package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// roleLevels is acme in workspace FABRIKAM, which uses acme/app and
// acme/secret.
type roleLevels struct {
	*orgPageLevels
	names []string
}

func (l roleLevels) WorkspaceRepoNames(_ context.Context, id string) ([]string, error) {
	if id != fabrikamID {
		return nil, workspaces.ErrNotFound
	}
	return slices.Clone(l.names), nil
}

// Someone given Viewer who can open none of the workspace's repositories sees
// each one's name and numbers on its Home, with no link to it (#1432); with no
// role, the workspace isn't there; and someone with access on the code host
// but no role isn't shown the names of the ones they can't open.
func TestViewerSeesEveryRepository(t *testing.T) {
	t.Parallel()
	f := newOrgPageStore()
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam"}, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	ps := newPeopleSite(t, func(s *Server) {
		db := roleLevels{&orgPageLevels{pageLevels: unkept(s.levelsStore()).(*projectPageLevels).pageLevels, orgPageStore: f}, []string{"acme/app", "acme/secret"}}
		s.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return db })
	})
	ps.makeBlind("cat")
	if code, _ := ps.page("cat", http.MethodGet, "/w/acme", nil); code != http.StatusNotFound {
		t.Fatalf("no role: %d, want 404", code)
	}
	code, page := ps.page("ana", http.MethodGet, "/w/acme", nil)
	if code != http.StatusOK || strings.Contains(page, "acme/secret") {
		t.Errorf("a member of acme with no role here: %d, named acme/secret: %v", code, strings.Contains(page, "acme/secret"))
	}

	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"cat","role":"`+store.GrantViewer+`"}`); code != http.StatusOK {
		t.Fatalf("give cat viewer: %d %v", code, out)
	}
	code, page = ps.page("cat", http.MethodGet, "/w/acme", nil)
	page = html.UnescapeString(page)
	if code != http.StatusOK {
		t.Fatalf("a Viewer: %d", code)
	}
	wantIn(t, "a Viewer's Home", page, "2 repositories. You see them through your role here.", "Seen through your role", "acme/app", "acme/secret", roleReposWhat)
	wantNotIn(t, "a Viewer's Home", page, `href="/r/acme/app`, `href="/r/acme/secret`, "Make a project")
}

// The titles of a repository's ready tasks come with it, from what is kept:
// nothing is read for the page.
func TestByRoleShowsTaskTitles(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app" {
			fmt.Fprint(w, `{"full_name":"acme/app","default_branch":"main"}`)
			return
		}
		if r.URL.Path != "/repos/acme/app/issues" || r.URL.Query().Get("page") > "1" {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `[{"number":7,"title":"Make the bell quieter","body":"Paths: web/bell.ts","state":"open","labels":[{"name":"agent-ready"}],"user":{"login":"ana"},"author_association":"OWNER"}]`)
	}))
	t.Cleanup(gh.Close)
	leases, _ := lease.Open("")
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: config.Default(), Now: time.Now}
	h := &workspaceHome{}
	fillByRole(t.Context(), app, h, []string{"acme/app"})
	if len(h.ByRole) != 1 || len(h.ByRole[0].Tasks) != 0 {
		t.Fatalf("before any read: %+v", h.ByRole)
	}
	if res, err := app.Router.Next(t.Context(), "acme/app", "builder"); true {
		t.Logf("res: %+v", res)
		t.Logf("next: %v", err) // only its read of the tasks counts here
	}
	kept := app.Router.CachedTasks("acme/app")
	h = &workspaceHome{}
	fillByRole(t.Context(), app, h, []string{"acme/app"})
	if len(kept) == 0 || len(h.ByRole[0].Tasks) != min(len(kept), roleTasksShown) || !strings.Contains(h.ByRole[0].Tasks[0], kept[0].Title) {
		t.Errorf("titles %+v, want those of %+v", h.ByRole[0].Tasks, kept)
	}
}
