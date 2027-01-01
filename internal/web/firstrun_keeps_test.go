package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// What the first setup promises (#1771): the pick is kept, a new repository
// only watches, and nothing unread is called fine.

// A pick on How careful that lets more merge asks first and is then saved, on
// a repository whose settings only Mergepace itself saved.
func TestFirstRunPickIsKept(t *testing.T) {
	t.Parallel()
	for _, pick := range []string{"small_changes", "tests_pass"} {
		s, _, page, browser, base := watchApp(t)
		page("/installed?setup_action=install&installation_id=7")
		_, v, _ := strings.Cut(page("/start?repo=acme/app&step=careful"), `name="v" value="`)
		v, _, _ = strings.Cut(v, `"`)
		form := url.Values{"page": {firstRunPage}, "v": {v}, "action": {"answer:" + pick}}
		post := func() *http.Response {
			t.Helper()
			resp, err := browser.PostForm(base+"/r/acme/app/settings/merge", form)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp
		}
		if resp := post(); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d to %q, want the question first", pick, resp.StatusCode, resp.Header.Get("Location"))
		}
		if now, _ := answerOf(s.Settings.Config("acme/app").Merge); now == pick {
			t.Errorf("%s was saved before the yes", pick)
		}
		form.Set("confirm", "1")
		if to := post().Header.Get("Location"); !strings.Contains(to, "step=tour") || strings.Contains(to, "unchanged=1") {
			t.Errorf("%s: the yes went to %q", pick, to)
		}
		if now, _ := answerOf(s.Settings.Config("acme/app").Merge); now != pick {
			t.Errorf("rules %q after picking %s", now, pick)
		}
	}
}

// Every repository of an installation event starts in Watch only and on Small,
// saved at its level too, whether a person comes back to the page or not.
func TestInstallationEventStartsWatching(t *testing.T) {
	t.Parallel()
	s, _, page, _, _ := watchApp(t)
	fl := heldLevels(s)
	s.noteInstallation("installation_repositories", "added", nil, []repoRef{{FullName: "acme/app"}}, nil)
	settleBackground(t, s)
	watching := func(when string) {
		t.Helper()
		if m, known := s.modeOf("acme/app"); !known || m != settings.ModeWatch {
			t.Fatalf("%s: mode %q (known %v), want Watch only", when, m, known)
		}
	}
	watching("after the event alone")
	wrote := heldWritten(fl)
	if wrote[levels.Mode] != settings.ModeWatch || wrote[levels.Agents] == nil || len(fl.savesMade()) != 1 {
		t.Errorf("at its level: %v in %d saves, want all of it in one", wrote, len(fl.savesMade()))
	}
	page("/installed?setup_action=install&installation_id=7")
	watching("after the person came back")
	if n := len(modeChanges(s)); n != 1 {
		t.Errorf("%d mode changes, want 1", n)
	}
}

// The person back before the event: the same start, so the event then leaves
// nothing out.
func TestPersonBeforeEventStartsSmallToo(t *testing.T) {
	t.Parallel()
	s, _, page, _, _ := watchApp(t)
	page("/installed?setup_action=install&installation_id=7")
	if got := settings.UsageOf(s.Settings.Config("acme/app"), s.Settings.For("acme/app").Reviewers()); got != settings.NewRepoUsage {
		t.Errorf("usage %q, want %q", got, settings.NewRepoUsage)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch {
		t.Errorf("mode %q, want Watch only", m)
	}
}

// A repository that was used before or has a mode above it keeps its mode. A
// new one whose code host can't say whether it requires Mergepace's check hands
// out work and merges nothing by itself: Watch only makes the check neutral, and
// that would let people merge what it holds.
func TestInstallationEventKeepsKnownRepositories(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(s *Server){
		"it has events": func(s *Server) {
			s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#3"})
		},
		"the saved log can't be read": func(s *Server) {
			s.RepoHasEvents = func(context.Context, string) (bool, error) { return false, errors.New("down") }
		},
		"a mode is set above it": func(s *Server) { modeAt(s, levels.Org, settings.ModeHandOut) },
		"its settings are saved": func(s *Server) {
			if _, _, err := s.Settings.Update("acme/app", func(st *settings.Settings) { st.MaxAgents = 2 }); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _, _, _ := watchApp(t)
			setup(s)
			s.startNewRepos([]repoRef{{FullName: "acme/app"}})
			settleBackground(t, s)
			if st, _ := s.Settings.Get("acme/app"); st.Mode != "" || len(modeChanges(s)) != 0 {
				t.Errorf("mode %q saved, %d changes", st.Mode, len(modeChanges(s)))
			}
		})
	}
	_, s, h, _, _ := firstApp(t) // its branch rules can't be read
	h.installed.Store(true)
	s.startNewRepos([]repoRef{{FullName: "acme/app"}})
	settleBackground(t, s)
	if m, _ := s.modeOf("acme/app"); m != settings.ModeHandOut {
		t.Errorf("mode %q while the branch rules can't be read", m)
	}
}

// Installed again, a repository's settings can be read at once: "no such
// repository" isn't kept, whether the event or the person comes first.
func TestInstalledAgainReadsTheIDAgain(t *testing.T) {
	t.Parallel()
	gone := func(t *testing.T, s *Server) {
		t.Helper()
		on := false
		s.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
			if !on {
				return "", github.ErrNoRepo
			}
			return "42", nil
		}}
		if _, err := s.RepoIDs.Current(context.Background(), "acme/app"); !errors.Is(err, github.ErrNoRepo) {
			t.Fatal(err)
		}
		on = true
	}
	for event, body := range map[string]string{
		"installation":              `{"action":"created","installation":{"id":7},"repositories":[{"id":42,"full_name":"acme/app"}]}`,
		"installation_repositories": `{"action":"added","installation":{"id":7},"repositories_added":[{"id":42,"full_name":"acme/app"}]}`,
	} {
		s, _, _, _, _ := watchApp(t)
		s.WebhookSecret = "s3cret"
		gone(t, s)
		if code, text := deliverBody(t, serveApp(t, s).URL, event, body); code >= 300 {
			t.Fatalf("%s: %d %s", event, code, text)
		}
		if id, err := s.RepoIDs.Current(context.Background(), "acme/app"); id != "42" {
			t.Errorf("%s: %q, %v", event, id, err)
		}
	}
	s, _, page, _, _ := watchApp(t)
	gone(t, s)
	page("/installed?setup_action=install&installation_id=7")
	if id, err := s.RepoIDs.Current(context.Background(), "acme/app"); id != "42" {
		t.Errorf("the person first: %q, %v", id, err)
	}
}

// Until Setup was checked once, Home and the repository menu say so.
func TestUncheckedSetupIsNeverFine(t *testing.T) {
	t.Parallel()
	s, setup, page, _, _ := watchApp(t)
	page("/installed?setup_action=install&installation_id=7")
	s.Setup = &fakeSetup{}
	if _, err := s.Router.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	s.orgRowFor(context.Background(), "acme/app")
	home := func() orgRow {
		k, ok := s.orgLast.get("acme/app", s.Now())
		if !ok || !k.row.hasData {
			t.Fatal("no row kept")
		}
		row, _ := homeDataOf(k.row, nil).rowAndNeeds("acme/app")
		return row
	}
	if row := home(); row.Going != goingUnread || row.Setup != "Checking" {
		t.Errorf("Home's row says %q, Setup %q", row.Going, row.Setup)
	}
	if row := workspaceRepoRow(home(), workspaceWeek{}); row.Value != goingUnread || row.Action.Label != "Setup: checking" {
		t.Errorf("the workspace's row says %q and %q", row.Value, row.Action.Label)
	}
	s.Setup = setup
	setup.set(labelThereRow)
	s.orgRowFor(context.Background(), "acme/app")
	if row := home(); row.Going == goingUnread || row.setupUnread {
		t.Errorf("once checked: %+v", row)
	}
}

// The first pull request and the first tests make Setup check again, while its
// rows wait for them; later ones don't.
func TestFirstUpdatesCheckSetupAgain(t *testing.T) {
	t.Parallel()
	const pull = `{"action":"opened","repository":{"full_name":"acme/app"},"pull_request":{"number":1}}`
	run := func(name, prs string) string {
		return fmt.Sprintf(`{"action":"completed","repository":{"full_name":"acme/app"},"check_run":{"name":%q,"conclusion":"success","pull_requests":[%s]}}`, name, prs)
	}
	noUpdate := setupcheck.Row{Key: setupcheck.KeyEvents, State: setupcheck.Problem, Problem: "no_update_yet"}
	noTests := setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests"}
	done := setupcheck.Row{Key: setupcheck.KeyEvents, State: setupcheck.Done}
	for _, c := range []struct {
		name, event, body string
		rows              []setupcheck.Row
		want              bool
	}{
		{"the first pull request", "pull_request", pull, []setupcheck.Row{noUpdate}, true},
		{"a later one", "pull_request", pull, []setupcheck.Row{done, noTests}, false},
		{"the first tests", "check_run", run("test", `{"number":1}`), []setupcheck.Row{done, noTests}, true},
		{"Mergepace's own check", "check_run", run(CheckName, `{"number":1}`), []setupcheck.Row{done, noTests}, false},
		{"a run on no pull request", "check_run", run("deploy", ""), []setupcheck.Row{done, noTests}, false},
		{"tests, already seen", "check_run", run("test", `{"number":1}`), []setupcheck.Row{done}, false},
	} {
		app, _ := boardServer(t)
		es := &eventSetup{fakeSetup: fakeSetup{ok: true, checked: time.Now(), rows: c.rows}}
		app.Setup, app.WebhookSecret = es, "s3cret"
		deliverBody(t, serveApp(t, app).URL, c.event, c.body)
		if changed, _ := es.got(); slices.Contains(changed, "acme/app") != c.want {
			t.Errorf("%s: asked to check again %v, want %v", c.name, changed, c.want)
		}
	}
}
