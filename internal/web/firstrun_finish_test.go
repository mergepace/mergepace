package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/taskcheck"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

const onScreen = "/start?repo=acme/app&step=tour"

// newOnSite is a person with acme/app just installed, in Watch only as every
// new repository is, with a way to press the last screen's button.
func newOnSite(t *testing.T) (s *Server, h *firstHost, setup *firstSetup, page func(string) string, press func(url.Values) (*http.Response, string)) {
	t.Helper()
	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	h.rules.Store(true)
	browser, _ := signIn(t, site, "good")
	page = func(path string) string { t.Helper(); return pageOK(t, browser, site.URL+path) }
	page("/installed?setup_action=install&installation_id=7")
	c := keepJar(browser)
	press = func(form url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/start/on", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp, bodyOf(t, resp)
	}
	return s, h, setup, page, press
}

// The last screen is "Turn it on", and its list is true: no agent, no tests
// and no label are each said, with their button, and nothing is ticked that
// isn't so.
func TestFirstRunLastScreenListsWhatIsMissing(t *testing.T) {
	t.Parallel()
	_, _, _, page, _ := newOnSite(t)
	body := page(onScreen)
	inOrder(t, body, "Step 4 of 4", "Turn it on", "Installed", "Mergepace is installed on acme/app.",
		"No agent is connected", firstOnNoAgent, `href="/r/acme/app/agents?open=addagent">Connect an agent</a>`,
		"Tests not checked yet", "The label agent-ready is missing", "Create the label", `id="first-on"`, ">Turn it on</button>",
		"Write a first task", "A small fix", "Add a test", "Improve a doc")
	for _, gone := range []string{"You&#39;re set", "Every needed step is done", `class="mp-card `, "Agent connected"} {
		if strings.Contains(body, gone) {
			t.Errorf("the last screen still says %q", gone)
		}
	}
	// "My agent is running" goes on with no agent: First agent isn't ticked.
	if body = page("/start?repo=acme/app&step=careful"); strings.Contains(between(body, `class="mp-steps"`, `</ol>`), `mp-step done`) &&
		strings.Count(between(body, `class="mp-steps"`, `</ol>`), `mp-step done`) != 1 {
		t.Errorf("First agent is ticked with no agent connected\n%s", between(body, `class="mp-steps"`, `</ol>`))
	}
}

// A step is ticked when it is true now: an agent that asked for work a day
// ago doesn't count, one that asked lately does, and a path that needs no
// agent leaves the row out.
func TestFirstRunAgentCountsOnlyNow(t *testing.T) {
	t.Parallel()
	s, _, _, page, _ := newOnSite(t)
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/builder-1", At: s.Now().Add(-agentspage.AskedFor - time.Hour)})
	f := s.firstRunFacts(context.Background(), "acme/app")
	if f.connected() || f.connectedNow() {
		t.Fatalf("an agent seen a day ago counts as connected: %+v", f)
	}
	if body := page(onScreen); !strings.Contains(body, firstOnNoAgent) {
		t.Errorf("no word that no agent is connected\n%s", body)
	}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/builder-1", At: s.Now().Add(-time.Minute)})
	if f = s.firstRunFacts(context.Background(), "acme/app"); !f.connectedNow() {
		t.Fatalf("an agent that asked a minute ago isn't connected: %+v", f)
	}
	body := page(onScreen)
	if strings.Contains(body, firstOnNoAgent) || !strings.Contains(body, "Agent connected") {
		t.Errorf("the list doesn't say the agent is connected\n%s", body)
	}
	if body = page(onScreen + "&way=own"); strings.Contains(body, "Agent connected") || strings.Contains(body, firstOnNoAgent) {
		t.Errorf("the path with no agent counts one\n%s", body)
	}
}

// No test results: "No tests yet", with where to see how; results: ticked.
func TestFirstRunLastScreenSaysTests(t *testing.T) {
	t.Parallel()
	_, _, setup, page, _ := newOnSite(t)
	setup.setExtra(setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests"})
	if body := page(onScreen); !strings.Contains(body, firstOnNoTests) {
		t.Errorf("no word that nothing merges without tests\n%s", body)
	}
	setup.setExtra(setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Done})
	if body := page(onScreen); strings.Contains(body, firstOnNoTests) || !strings.Contains(body, "Tests run") {
		t.Errorf("the tests row isn't ticked\n%s", body)
	}
}

// One button turns it on: it asks what gets looser once, then saves, makes
// the label and ends on Today. Before the yes nothing is saved.
func TestFirstRunTurnItOn(t *testing.T) {
	t.Parallel()
	s, h, _, page, press := newOnSite(t)
	form := formAfter(t, page(onScreen), `id="first-on"`)
	resp, body := press(form)
	if resp.StatusCode != http.StatusOK || screenOf(body) != stepTour || !strings.Contains(body, "Looser:") {
		t.Fatalf("first press: %d\n%s", resp.StatusCode, body)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch || h.labels.Load() != 0 {
		t.Fatalf("something was saved before the yes: %q, %d labels", m, h.labels.Load())
	}
	resp, body = press(formAfter(t, body, `id="first-tour-looser-title"`))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/today" {
		t.Fatalf("yes: %d to %q\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeFull || h.labels.Load() != 1 {
		t.Fatalf("mode %q and %d labels made, want %q and 1", m, h.labels.Load(), settings.ModeFull)
	}
	if body = page(onScreen); strings.Contains(body, `id="first-on"`) || !strings.Contains(body, "Go to Today") {
		t.Errorf("it offers to turn on what is on\n%s", body)
	}
}

// Somebody who may not change the repository can't turn it on, and nothing
// is saved or made.
func TestFirstRunTurnItOnNeedsAnAdmin(t *testing.T) {
	t.Parallel()
	s, h, _, page, press := newOnSite(t)
	form := formAfter(t, page(onScreen), `id="first-on"`)
	h.perm.Store("write")
	s.mu.Lock()
	s.perms = nil
	s.mu.Unlock()
	if body := page(onScreen); strings.Contains(body, `id="first-on"`) || !strings.Contains(body, "Only the repository&#39;s admins can turn this on.") {
		t.Errorf("offers it to somebody who may not\n%s", body)
	}
	if resp, _ := press(form); resp.StatusCode != http.StatusForbidden {
		t.Errorf("saved for somebody who may not: %d", resp.StatusCode)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch || h.labels.Load() != 0 {
		t.Errorf("mode %q, %d labels", m, h.labels.Load())
	}
}

// "Write a first task" offers three examples, each starting with the mark
// that keeps the task from being handed out until it is replaced.
func TestFirstTaskExamples(t *testing.T) {
	t.Parallel()
	for _, e := range route.Examples {
		body := firstTaskBodyOf("docs/**", e.ID)
		if !route.HasExampleText(body) || !strings.Contains(body, e.Text) || !strings.Contains(body, "Paths: docs/**") {
			t.Errorf("%s: %q", e.ID, body)
		}
	}
	if len(route.Examples) != 3 || len(firstTaskExamples("acme/app")) != 3 {
		t.Errorf("%d examples, want 3", len(route.Examples))
	}
	if body := firstTaskBodyOf("", ""); route.HasExampleText(body) || body != firstTaskBody("") {
		t.Errorf("no example picked: %q", body)
	}
	if body := firstTaskBodyOf("", "<script>"); route.HasExampleText(body) {
		t.Errorf("an unknown example was used: %q", body)
	}
}

// Up next says a task that still holds the example text needs a look.
func TestTaskProblemsSaysExampleText(t *testing.T) {
	t.Parallel()
	s := &Server{}
	queue := []route.Queued{
		{Check: taskcheck.Task{Body: route.ExampleMark + "\n\nDone when: it works.", Paths: []string{"a.go"}}},
		{Check: taskcheck.Task{Body: "Fix it.\n\nDone when: it works.", Paths: []string{"a.go"}}},
	}
	got := s.taskProblems("acme/app", queue, nil)
	if len(got) != 2 || len(got[0]) == 0 || !strings.Contains(got[0][0].Text, "This task still has the example text.") || len(got[1]) != 0 {
		t.Fatalf("got %+v", got)
	}
}
