package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// starterApp is a server whose installation has the Workflows permission
// (starterApp) or lacks it (starterAppNoWorkflows).
func starterApp(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	return starterAppWith(t, perm, `{"contents":"write","pull_requests":"write","workflows":"write"}`)
}

func starterAppNoWorkflows(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	return starterAppWith(t, perm, `{"contents":"write","pull_requests":"write"}`)
}

func starterAppWith(t *testing.T, perm, perms string) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	site, app := connectorApp(t, perm)
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/app":
			w.Write([]byte(`{"permissions":{"contents":"write","pull_requests":"write","workflows":"write"}}`))
		case "/api/v3/repos/acme/app/installation":
			w.Write([]byte(`{"id":7,"permissions":` + perms + `,"html_url":"https://ghe.example.com/settings/installations/7"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ghe.Close)
	app.App = ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3")
	tests := setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests", Title: "Run your tests on pull requests", Detail: "None seen."}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"), tests,
	}}
	browser, _ := signIn(t, site, "good")
	return site, app, browser
}

func pressStarter(t *testing.T, browser *http.Client, site string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/setup/"+setupStarterTests, nil)
	req.Header.Set("Origin", site)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// #3921: the tests row's one action opens a pull request from a mergepace/
// branch; pressing it again updates it; the default branch is never written
// to; the file is the host's starter test run.
func TestStarterTestsOpensOnePullRequest(t *testing.T) {
	t.Parallel()
	site, app, browser := starterApp(t, "admin")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, `action="/r/acme/app/setup/starter-tests"`) || !strings.Contains(body, starterButton) || strings.Contains(body, "Show me how") {
		t.Fatalf("the row's action:\n%s", body)
	}
	code, body := pressStarter(t, browser, site.URL)
	if code != http.StatusOK || !strings.Contains(body, `Opened pull request #41.`) || !strings.Contains(body, `href="https://github.com/acme/app/pull/41" rel="noopener noreferrer">Open it ↗</a>`) {
		t.Fatalf("press: %d\n%s", code, body)
	}
	path, content, _ := app.starterTestRun()
	if f.file("mergepace/test-run", path) != content || content == "" {
		t.Fatal("the pull request lacks the starter test run")
	}
	if _, body = pressStarter(t, browser, site.URL); !strings.Contains(body, `Updated pull request #41.`) {
		t.Fatalf("again:\n%s", body)
	}
	pulls := 0
	for _, w := range f.written() {
		if strings.HasPrefix(w, "pull ") {
			pulls++
			if w != "pull mergepace/test-run into main" {
				t.Errorf("write %q", w)
			}
		}
		if strings.Contains(w, " main ") || w == "create main" {
			t.Errorf("wrote to the default branch: %q", w)
		}
	}
	if pulls != 1 || f.file("main", path) != "" {
		t.Fatalf("pull requests opened %d, writes %q", pulls, f.written())
	}
}

// A person's edit on the open pull request survives a second press.
func TestStarterTestsKeepsEdits(t *testing.T) {
	t.Parallel()
	site, app, browser := starterApp(t, "admin")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	pressStarter(t, browser, site.URL)
	path, _, _ := app.starterTestRun()
	f.branches["mergepace/test-run"][path] = "edited"
	pressStarter(t, browser, site.URL)
	if got := f.file("mergepace/test-run", path); got != "edited" {
		t.Fatalf("the edit was overwritten: %q", got)
	}
}

// Only someone who may change the setup can press it; a refused write
// shows one plain line and a link to add the file by hand.
func TestStarterTestsAccessAndRefusal(t *testing.T) {
	t.Parallel()
	site, app, browser := starterApp(t, "write")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, `action="/r/acme/app/setup/starter-tests"`) {
		t.Fatalf("a writer is offered the button:\n%s", body)
	}
	if code, _ := pressStarter(t, browser, site.URL); code != http.StatusForbidden || len(f.written()) != 0 {
		t.Fatalf("a writer pressed: %d %q", code, f.written())
	}

	site, app, browser = starterApp(t, "admin")
	f = newFakeChanges(map[string]string{})
	f.refuse = http.StatusForbidden
	app.ChangeHost = f
	code, body := pressStarter(t, browser, site.URL)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Accept the Workflows permission on GitHub") || !strings.Contains(body, "Add the file by hand") ||
		!strings.Contains(body, "/new/main?filename=") {
		t.Fatalf("refused: %d\n%s", code, body)
	}
}

// Without the Workflows permission the row's one action is the file in the
// host's editor, already filled in, with the note and the way to accept it;
// no button.
func TestStarterTestsWithoutWorkflowsPermission(t *testing.T) {
	t.Parallel()
	site, app, browser := starterAppNoWorkflows(t, "admin")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, `action="/r/acme/app/setup/starter-tests"`) || strings.Contains(body, "Show me how") {
		t.Fatalf("a button or the guide without the permission:\n%s", body)
	}
	for _, want := range []string{"Add the file by hand", "/acme/app/new/main?filename=", starterAcceptNote, "https://ghe.example.com/settings/installations/7"} {
		if !strings.Contains(body, want) {
			t.Errorf("the row lacks %q:\n%s", want, body)
		}
	}
	if len(f.written()) != 0 {
		t.Errorf("wrote %q", f.written())
	}
}

// Without a way to open pull requests, the row keeps the guide link.
func TestStarterTestsRowWithoutOffer(t *testing.T) {
	t.Parallel()
	row := setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests", Title: "t", Detail: "d"}
	for can, want := range map[bool]bool{true: true, false: false} {
		d := setupRows("https://github.com", "acme/app", "https://docs.example/ci.md", []setupcheck.Row{row}, setupCan{Edit: true, Starter: starterOffer{Button: can, Hand: setupLink{}}}, nil)
		var button, docs bool
		for _, l := range d.Todo[0].Links {
			button = button || l.Action == "/r/acme/app/setup/starter-tests"
			docs = docs || l.Href == "https://docs.example/ci.md"
		}
		if button != want || docs == want {
			t.Errorf("offered %v: button %v docs %v", can, button, docs)
		}
	}
}

// A Setup read whose tests row isn't in the no_tests problem makes no host
// read of the default branch for the offer nobody sees.
func TestStarterOfferReadsNothingWhenTestsPass(t *testing.T) {
	t.Parallel()
	site, app, browser := starterAppNoWorkflows(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyTests, setupcheck.Done, "Tests run on pull requests"),
	}}
	f := &headCounter{fakeChanges: newFakeChanges(map[string]string{})}
	app.ChangeHost = f
	get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if f.heads.Load() != 0 {
		t.Errorf("%d default-branch reads", f.heads.Load())
	}
}

// headCounter counts DefaultHead calls.
type headCounter struct {
	*fakeChanges
	heads atomic.Int32
}

func (h *headCounter) DefaultHead(ctx context.Context, owner, name string) (string, string, error) {
	h.heads.Add(1)
	return h.fakeChanges.DefaultHead(ctx, owner, name)
}

// A pull request a button opens follows the design: what changes and who
// pressed it, one Next, and the files under "For engineers"; never merged
// by Mergepace.
func TestPressedPullBodyFormat(t *testing.T) {
	t.Parallel()
	body := starterTestsChange(".github/workflows/tests.yml", "x", "octo").Body
	for _, want := range []string{"octo pressed **" + starterButton + "** on Mergepace's Set up page.", "**Next:** Merge it to start running tests. Mergepace never merges this pull request itself.", "<details><summary>For engineers</summary>", "- `.github/workflows/tests.yml`"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
}
