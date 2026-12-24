package web

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// twoRepoTools is a connector server where octo writes to acme/app, which
// has no pull request #7, and acme/web, whose #7 is closed, so an answer
// about #7 shows which one a tool looked in. Each has a reviewer start:
// s-00000000f1 in acme/app and s-00000000f2 in acme/web. ask calls a tool
// as octo and returns its answer or refusal as text.
func twoRepoTools(t *testing.T) (*Server, func(tool, args string) string) {
	t.Helper()
	_, app := connectorApp(t, "write")
	routes := githubtest.Routes{
		"/app/installations":                 `[{"id":7}]`,
		"/app/installations/7/access_tokens": `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
		"/installation/repositories":         `{"repositories":[{"full_name":"acme/app"},{"full_name":"acme/web"}]}`,
		"/repos/acme/web/pulls/7":            `{"number":7,"state":"closed","head":{"sha":"` + strings.Repeat("a", 40) + `","ref":"x"},"base":{"ref":"main"},"user":{"login":"bot"}}`,
	}
	for _, repo := range []string{"acme/app", "acme/web"} {
		routes["/repos/"+repo+"/installation"] = `{"id":7}`
		routes["/repos/"+repo+"/collaborators/octo/permission"] = `{"permission":"write","user":{"id":1}}`
	}
	gh := githubtest.NewServer(t, routes)
	t.Cleanup(gh.Close)
	app.App = ghapp.New(1, testAppKey(t), gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: app.App.RepoToken}
	var starts []launcher.Start
	for id, repo := range map[string]string{"s-00000000f1": "acme/app", "s-00000000f2": "acme/web"} {
		starts = append(starts, launcher.Start{ID: id, Repo: repo, Role: launcher.RoleReviewer, PR: 7, At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	}
	app.Launch.Store = newStartsDB(starts...)

	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := app.mcpTools(nil)
	return app, func(tool, args string) string {
		t.Helper()
		i := slices.IndexFunc(tools, func(tl mcp.Tool) bool { return tl.Name == tool })
		if i < 0 {
			t.Fatalf("no tool %s", tool)
		}
		out, err := tools[i].Call(ctx, json.RawMessage(args))
		if err != nil {
			return userErr(err)
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

const (
	notInApp    = "No pull request with that number in acme/app."
	closedInWeb = "That pull request in acme/web is already merged or closed."
)

// A reviewer run that leaves repo out is answered about its own start's
// repository, whichever one the account's other sessions used last, and
// the refusals name the repository they looked in (#614).
func TestReviewerRunIsAnsweredAboutItsStartsRepository(t *testing.T) {
	t.Parallel()

	_, ask := twoRepoTools(t)
	head := strings.Repeat("a", 40)
	for range 2 {
		for _, c := range []struct{ other, own, want string }{
			{"acme/web", "reviewer-a-s-00000000f1", notInApp},
			{"acme/app", "reviewer-b-s-00000000f2", closedInWeb},
		} {
			ask("can_merge", `{"repo":"`+c.other+`","pr":7,"agent":"person"}`) // another session
			if got := ask("can_merge", `{"pr":7,"agent":"`+c.own+`"}`); !strings.HasPrefix(got, c.want) {
				t.Errorf("can_merge as %s: %q, want %q", c.own, got, c.want)
			}
			ask("can_merge", `{"repo":"`+c.other+`","pr":7,"agent":"person"}`)
			if got := ask("approve_pr", `{"pr":7,"head":"`+head+`","agent":"`+c.own+`"}`); !strings.HasPrefix(got, c.want) {
				t.Errorf("approve_pr as %s: %q, want %q", c.own, got, c.want)
			}
		}
	}
}

// A run that asked about another repository by name is back in its start's
// one when it next leaves repo out.
func TestStartsRepositoryComesBeforeTheOneNamedLast(t *testing.T) {
	t.Parallel()

	_, ask := twoRepoTools(t)
	if got := ask("can_merge", `{"repo":"acme/web","pr":7,"agent":"reviewer-a-s-00000000f1"}`); !strings.HasPrefix(got, closedInWeb) {
		t.Fatalf("named repository: %q", got)
	}
	if got := ask("can_merge", `{"pr":7,"agent":"reviewer-a-s-00000000f1"}`); got != notInApp {
		t.Fatalf("left out: %q, want %q", got, notInApp)
	}
}

// Every other session with a name keeps to the repository it used itself:
// one that used none is asked which, never answered about another
// session's. With no name, a tool uses the account's last one, as before.
func TestNamedSessionNeverUsesAnothersRepository(t *testing.T) {
	t.Parallel()

	app, ask := twoRepoTools(t)
	ask("can_merge", `{"repo":"acme/app","pr":7,"agent":"one"}`)
	ask("can_merge", `{"repo":"acme/web","pr":7,"agent":"two"}`)
	if got := ask("can_merge", `{"pr":7,"agent":"one"}`); got != notInApp {
		t.Errorf("its own last repository: %q", got)
	}
	// An unknown start ID, or starts that can't be read, name none.
	for _, name := range []string{"new", "reviewer-a-s-00000000ff"} {
		for _, tool := range []string{"can_merge", "repo_status"} {
			args := `{"agent":"` + name + `"}`
			if tool == "can_merge" {
				args = `{"pr":7,"agent":"` + name + `"}`
			}
			if got := ask(tool, args); !strings.HasPrefix(got, "Say which repository: ") {
				t.Errorf("%s as %s: %q, want to be asked which repository", tool, name, got)
			}
		}
	}
	app.Launch.Store = nil
	if got := ask("can_merge", `{"pr":7,"agent":"reviewer-a-s-00000000f1"}`); !strings.HasPrefix(got, "Say which repository: ") {
		t.Errorf("no database: %q", got)
	}
	ask("can_merge", `{"repo":"acme/web","pr":7,"agent":"two"}`)
	if got := ask("can_merge", `{"pr":7}`); !strings.HasPrefix(got, closedInWeb) {
		t.Errorf("no agent name: %q", got)
	}
}
