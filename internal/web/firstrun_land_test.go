package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// landLine is the one line for the agents, as a page's textarea has it.
const landLine = "When your pull request is ready, add the label `land`."

var hiddenRe = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// formAfter is the hidden fields of the form in body that starts at mark.
func formAfter(t *testing.T, body, mark string) url.Values {
	t.Helper()
	_, form, ok := strings.Cut(body, mark)
	if !ok {
		t.Fatalf("no %q on the page\n%s", mark, body)
	}
	form, _, _ = strings.Cut(form, "</form>")
	out := url.Values{}
	for _, m := range hiddenRe.FindAllStringSubmatch(form, -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return out
}

// newLandSite is a person with acme/app just installed, in Watch only as every
// new repository is, at the screen for pull requests that are there already.
func newLandSite(t *testing.T) (s *Server, h *firstHost, page func(string) string, press func(url.Values) (*http.Response, string)) {
	t.Helper()
	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.rules.Store(true) // so Watch only can start
	browser, _ := signIn(t, site, "good")
	page = func(path string) string { t.Helper(); return pageOK(t, browser, site.URL+path) }
	page("/installed?setup_action=install&installation_id=7")
	c := keepJar(browser)
	press = func(form url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/start/land", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp, bodyOf(t, resp)
	}
	return s, h, page, press
}

func bodyOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const landScreen = "/start?repo=acme/app&step=land"

// Someone whose agents already open pull requests connects no agent (#1565):
// the agent's step has a second choice, one screen asks how careful to be, one
// yes to the "Looser:" lines turns it all on, and Today says what is next.
func TestFirstRunLandsWithoutAnAgent(t *testing.T) {
	t.Parallel()
	s, h, page, press := newLandSite(t)

	body := page("/start?repo=acme/app&step=agent")
	inOrder(t, body, "Step 2 of 4", "They already open pull requests", "Nothing to connect.")
	body = page("/start?repo=acme/app&step=agent&way=tasks")
	inOrder(t, body, "Step 2 of 4", "My agent is running", "My own script, the guide, another repository")

	body = page(landScreen)
	inOrder(t, body, "Step 3 of 4", "Let Mergepace merge your agents&#39; pull requests", "How careful should it be?", `value="only_docs" checked`, `value="small_changes"`, `value="tests_pass"`,
		"No reviewer agent is connected, so a person approves on GitHub when a change needs a reviewer.", "Tell your agents", landLine, `data-copy="first-land-line"`,
		`href="/docs/how-to/land-any-pull-request"`, `<button type="submit" form="first-land" class="primary">Turn it on</button>`)
	for _, gone := range []string{"mergepace next", "access key", "Waiting for your agent"} {
		if strings.Contains(body, gone) {
			t.Errorf("the screen asks for an agent: %q", gone)
		}
	}
	if n := len(filledButton.FindAllString(body, -1)); n != 1 || !strings.Contains(body, `data-step="land">`) {
		t.Errorf("%d filled buttons, want 1, and no check to wait for", n)
	}

	form := formAfter(t, body, `id="first-land"`)
	form.Set("merge", "tests_pass")
	resp, body := press(form)
	if resp.StatusCode != http.StatusOK || screenOf(body) != stepLand {
		t.Fatalf("turn it on: %d\n%s", resp.StatusCode, body)
	}
	inOrder(t, body, `value="tests_pass" checked`, "Looser:", "with the label land although no agent claimed a task", ">Save the changes</button>", ">Not now</a>")
	if n := len(filledButton.FindAllString(body, -1)); n != 1 {
		t.Errorf("%d filled buttons with the question, want 1", n)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch || h.labels.Load() != 0 {
		t.Fatalf("something was saved before the yes: %q, %d labels", m, h.labels.Load())
	}

	resp, body = press(formAfter(t, body, `id="first-land-looser-title"`))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/today" {
		t.Fatalf("use it: %d to %q\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	st, _ := s.Settings.Get("acme/app")
	if m, _ := s.modeOf("acme/app"); m != settings.ModeFull || st.LandLabel == nil || *st.LandLabel != "land" || st.Merge == nil || answerNameOf(*st.Merge) != "tests_pass" || h.labels.Load() != 1 {
		t.Fatalf("mode %q, label %v, rules %v, %d labels made", m, st.LandLabel, st.Merge, h.labels.Load())
	}

	page("/r/acme/app/today") // starts the read of its cards
	s.live.WG.Wait()
	body = page("/r/acme/app/today")
	inOrder(t, body, "No pull request has the label land yet", "Add it to one that is ready", `href="/r/acme/app/merging?open=z_land">Get the line for your agents</a>`,
		"It starts here when a pull request gets the label land.")
	if strings.Contains(body, "No agent is connected") {
		t.Error("Today still waits for an agent")
	}
	// Back on the screen there is only the line to copy.
	body = page(landScreen)
	inOrder(t, body, "Mergepace merges your agents&#39; pull requests", landLine, ">Go to Today</a>")
	if strings.Contains(body, "Turn it on") {
		t.Error("it offers to turn on what is on")
	}
	if fr := s.firstRunSteps(s.firstRunFacts(context.Background(), "acme/app"), ""); !fr.Done {
		t.Error("the first run goes on")
	}
}

// The usual path keeps its four steps and its one filled button.
func TestFirstRunLandAddsNoStep(t *testing.T) {
	t.Parallel()
	_, _, page, _ := newLandSite(t)
	body := page("/start?repo=acme/app&step=agent&way=tasks")
	if n := len(filledButton.FindAllString(body, -1)); n != 1 || strings.Count(body, `<li class="mp-step`) != 4 || !strings.Contains(body, `href="/start?repo=acme%2Fapp&amp;step=careful">My agent is running</a>`) {
		t.Errorf("%d filled buttons\n%s", n, body)
	}
}

// What the screen says, and refuses, before anything is saved.
func TestFirstRunLandSaysWhatIsInTheWay(t *testing.T) {
	t.Parallel()

	t.Run("alone", func(t *testing.T) {
		t.Parallel()
		_, h, page, _ := newLandSite(t)
		h.solo.Store(true)
		page("/start?repo=acme/app&step=careful")
		inOrder(t, page(landScreen), "a person approves on GitHub", htmlText(noApproversSentence), "Pick Fast")
	})
	t.Run("a reviewer connected", func(t *testing.T) {
		t.Parallel()
		s, _, page, _ := newLandSite(t)
		listed(t, s)(s.Tokens.Make("acme/app", "octo", s.Now()))
		if body := page(landScreen); strings.Contains(body, "No reviewer agent is connected") {
			t.Error("says there is no reviewer")
		}
	})
	t.Run("not an admin", func(t *testing.T) {
		t.Parallel()
		s, h, page, press := newLandSite(t)
		form := formAfter(t, page(landScreen), `id="first-land"`)
		h.perm.Store("write")
		s.mu.Lock()
		s.perms = nil
		s.mu.Unlock()
		body := page(landScreen)
		if !strings.Contains(body, "Only the repository&#39;s admins can turn this on.") || strings.Contains(body, "Turn it on") {
			t.Errorf("offers it to somebody who may not\n%s", body)
		}
		if resp, _ := press(form); resp.StatusCode != http.StatusForbidden {
			t.Errorf("saved for somebody who may not: %d", resp.StatusCode)
		}
		if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch {
			t.Errorf("mode %q", m)
		}
	})
	t.Run("changed meanwhile", func(t *testing.T) {
		t.Parallel()
		s, _, page, press := newLandSite(t)
		form := formAfter(t, page(landScreen), `id="first-land"`)
		if _, _, err := s.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode = settings.ModeHandOut }); err != nil {
			t.Fatal(err)
		}
		if resp, body := press(form); resp.StatusCode != http.StatusConflict || screenOf(body) != stepLand || !strings.Contains(body, "Nothing was saved") {
			t.Errorf("%d\n%s", resp.StatusCode, body)
		}
	})
}

// With an open pull request that has its label, Today shows how far it is, and
// no card waits for an agent or a label.
func TestTodayWhileALabelledPullRequestMoves(t *testing.T) {
	t.Parallel()
	app, h := landSite(t, "lead")
	h.mu.Lock()
	h.comments = `[]` // no review yet, so it waits
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	d := &liveData{Repo: "acme/app", Connect: true, Top: &overviewCard{}, Over: overview{Pulls: []overviewPull{{Number: 42, Title: "Export"}}}}
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/today", nil)
	if card, _ := app.todayStateFor(context.Background(), r, d); card != nil {
		t.Errorf("card %+v beside a pull request that moves", card)
	}
	d.Over.Pulls[0].Number = 43 // one without the label
	card, _ := app.todayStateFor(context.Background(), r, d)
	if card == nil || card.Title != "No pull request has the label land yet" {
		t.Errorf("card %+v", card)
	}
	app.Settings.Base.Merging.LandLabel = ""
	if card, _ = app.todayStateFor(context.Background(), r, d); card == nil || card.Title != "No agent is connected" {
		t.Errorf("landing off: card %+v", card)
	}
	if !slices.ContainsFunc(app.Events.Recent("acme/app", 50), func(e events.Event) bool { return e.Kind == events.PRLandLabel }) {
		t.Error("the label isn't in the events")
	}
}
