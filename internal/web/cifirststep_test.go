package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/replay"
)

func ciReport() *replay.Report {
	return &replay.Report{Repo: "acme/app", DefaultBranch: "main", Suggestions: []replay.Suggestion{
		{Rule: "ci", Title: "Wait before CI", Evidence: "e"},
		{Rule: "pace", Title: "Pace the work", Evidence: "p"},
	}}
}

func pressFirstStep(t *testing.T, browser *http.Client, site string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/setup/"+setupCIFirstStep, nil)
	req.Header.Set("Origin", site)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location"), ""
}

// With the permission the light first step's action is the button; without
// it, or without a first step from the host, the link to the guide stays
// and nothing else changes.
func TestCIFirstStepSuggestionAction(t *testing.T) {
	t.Parallel()
	_, app, _ := starterApp(t, "admin")
	app.ChangeHost = newFakeChanges(map[string]string{})
	app.DocsBase = "https://docs.example/docs"
	// The first look never waits on the host: the link stays, and the read
	// behind the page leaves the button for the next one.
	if v := app.suggestionViews(ciReport(), true); v[0].Post != "" || v[0].Href == "" {
		t.Fatalf("first look: %+v", v[0])
	}
	settleBackground(t, app)
	views := app.suggestionViews(ciReport(), true)
	if len(views) != 2 || views[0].Post != "/r/acme/app/setup/ci-first-step" || views[0].Label != ciFirstStepButton || views[0].Href != "" {
		t.Fatalf("with the permission: %+v", views)
	}
	if views[1].Post != "" || views[1].Href != "/r/acme/app/agents?open=atonce" {
		t.Errorf("another suggestion's action changed: %+v", views[1])
	}
	// A reader who may not change the setup sees no button, only the guide
	// link; the server's refusal of the press stays (the tests below).
	if v := app.suggestionViews(ciReport(), false); v[0].Post != "" || v[0].Href != "https://docs.example/docs/ci.md" || v[0].Label != "See how" {
		t.Errorf("a reader: %+v", v[0])
	}
	rows := (suggestionGroups{Todo: views}).TodoRows()
	if rows[0].Action == nil || rows[0].Action.Post != views[0].Post || rows[0].Action.Label != "Open a pull request" {
		t.Errorf("row action: %+v", rows[0].Action)
	}

	_, off, _ := starterAppNoWorkflows(t, "admin")
	off.ChangeHost = newFakeChanges(map[string]string{})
	off.DocsBase = "https://docs.example/docs"
	off.suggestionViews(ciReport(), true)
	settleBackground(t, off)
	v := off.suggestionViews(ciReport(), true)
	if v[0].Post != "" || v[0].Href != "https://docs.example/docs/ci.md" || v[0].Label != "See how" {
		t.Errorf("without the permission: %+v", v[0])
	}
	// No way to open a change at all: the link stays.
	_, none, _ := starterApp(t, "admin")
	none.ChangeHost = nil
	none.GitHub = nil
	none.DocsBase = "https://docs.example/docs"
	if v := none.suggestionViews(ciReport(), true); v[0].Post != "" || v[0].Href == "" {
		t.Errorf("without a change host: %+v", v[0])
	}
}

// The press opens one pull request from a mergepace/ branch with the host's
// file, again updates it, and never writes to the default branch.
func TestCIFirstStepOpensOnePullRequest(t *testing.T) {
	t.Parallel()
	site, app, browser := starterApp(t, "admin")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	code, loc, _ := pressFirstStep(t, browser, site.URL)
	if code != http.StatusSeeOther || loc != "https://github.com/acme/app/pull/41" {
		t.Fatalf("press: %d %q", code, loc)
	}
	path, content, _ := app.lightFirstStep()
	if f.file("mergepace/ci-first-step", path) != content || content == "" {
		t.Fatal("the pull request lacks the first step")
	}
	pressFirstStep(t, browser, site.URL)
	pulls := 0
	for _, w := range f.written() {
		if strings.HasPrefix(w, "pull ") {
			pulls++
			if w != "pull mergepace/ci-first-step into main" {
				t.Errorf("write %q", w)
			}
		}
	}
	if pulls != 1 || f.file("main", path) != "" {
		t.Fatalf("pull requests %d, writes %q", pulls, f.written())
	}
}

// Only someone who may change the setup can press it, and without the
// permission nothing is written.
func TestCIFirstStepAccess(t *testing.T) {
	t.Parallel()
	site, app, browser := starterApp(t, "write")
	f := newFakeChanges(map[string]string{})
	app.ChangeHost = f
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if code, _, _ := pressFirstStep(t, browser, site.URL); code != http.StatusForbidden || len(f.written()) != 0 {
		t.Fatalf("a writer pressed it: %d, writes %q", code, f.written())
	}
	site, app, browser = starterAppNoWorkflows(t, "admin")
	f = newFakeChanges(map[string]string{})
	app.ChangeHost = f
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if code, _, _ := pressFirstStep(t, browser, site.URL); code != http.StatusUnprocessableEntity || len(f.written()) != 0 {
		t.Fatalf("without the permission: %d, writes %q", code, f.written())
	}
}

// A host that never answers doesn't hold the Report: the suggestions come
// at once with the guide link, and the read behind them ends at its wait.
func TestCIFirstStepSuggestionNeverWaitsOnTheHost(t *testing.T) {
	t.Parallel()
	_, app, _ := starterApp(t, "admin")
	app.ChangeHost = newFakeChanges(map[string]string{})
	app.DocsBase = "https://docs.example/docs"
	stuck := make(chan struct{})
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stuck:
		}
	}))
	t.Cleanup(ghe.Close)
	t.Cleanup(func() { close(stuck) })
	app.App = ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3")
	done := make(chan []suggestionView)
	go func() { done <- app.suggestionViews(ciReport(), true) }()
	v := <-done
	if len(v) != 2 || v[0].Post != "" || v[0].Href != "https://docs.example/docs/ci.md" {
		t.Fatalf("with a host that never answers: %+v", v)
	}
}
