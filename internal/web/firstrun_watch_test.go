package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// watchApp is firstApp with acme/app installed and its branch rules
// readable, so Watch only may be saved for it.
func watchApp(t *testing.T) (*Server, *firstSetup, func(string) string, *http.Client, string) {
	t.Helper()
	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	h.rules.Store(true)
	browser, _ := signIn(t, site, "good")
	return s, setup, func(path string) string { return pageOK(t, browser, site.URL+path) }, browser, site.URL
}

// modeAt has s read acme/app's settings at levels, with mode set at kind,
// the level above the repository's ("": another setting is set there).
// Repo is the value the workspace set on the repository (Entry.Workspace),
// where a project's values are since projects became groups (#327).
func modeAt(s *Server, kind levels.Kind, mode string) *fakeLevels {
	fl := heldLevels(s)
	fl.repo = nil
	s.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	set := map[levels.Setting]levels.Entry{levels.ClaimMinutes: {Value: 90}}
	if mode != "" {
		set[levels.Mode] = levels.Entry{Value: mode}
	}
	if kind == levels.Repo {
		for k, e := range set {
			fl.setWorkspace(k, e)
		}
		return fl
	}
	fl.org = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: kind, ID: "5", Name: "acme"}, Settings: set}}
	return fl
}

// modeChanges are the mode_changed events recorded for acme/app.
func modeChanges(s *Server) []events.Event {
	var out []events.Event
	list, _ := s.Events.Pending()
	for _, e := range list {
		if e.Repo == "acme/app" && e.Kind == events.ModeChanged {
			out = append(out, e)
		}
	}
	return out
}

// A repository new to Mergepace (no saved settings, no events) starts in
// Watch only when step 1 sees it installed; the change is recorded as
// Mergepace's own, and the Overview shows the Report's "Turn on".
func TestNewRepositoryStartsInWatchOnly(t *testing.T) {
	t.Parallel()

	s, _, page, _, _ := watchApp(t)
	body := page("/installed?setup_action=install&installation_id=7")
	if !strings.Contains(body, "Mergepace is installed on acme/app.") {
		t.Fatalf("back from GitHub\n%s", body)
	}
	if m, known := s.modeOf("acme/app"); !known || m != settings.ModeWatch {
		t.Fatalf("mode %q (known %v), want Watch only", m, known)
	}
	st, _ := s.Settings.Get("acme/app")
	if st.UpdatedBy != newRepoBy {
		t.Fatalf("saved by %q", st.UpdatedBy)
	}
	ch := modeChanges(s)
	if len(ch) != 1 || ch[0].Detail != "full watch_only" || ch[0].Agent != newRepoBy {
		t.Fatalf("mode changes: %+v", ch)
	}
	if got := eventText(ch[0]); got != "Mergepace started in Watch only, as every new repository does" {
		t.Fatalf("activity: %q", got)
	}
	// Seen installed again (the waiting check): no longer new.
	if s.startWatching(context.Background(), "acme/app") {
		t.Fatal("saved Watch only twice")
	}
	if n := len(modeChanges(s)); n != 1 {
		t.Fatalf("%d mode changes, want 1", n)
	}
	body = page("/r/acme/app/today")
	if !strings.Contains(body, "What Mergepace would have done") || !strings.Contains(body, `href="/r/acme/app/merging?open=who">Turn on</a>`) {
		t.Fatalf("the Overview should show the Report's Turn on in Watch only\n%s", body)
	}
}

// In Watch only, the first run is done when Mergepace records that it
// would have given a task to a builder; the check then opens the tour.
func TestFirstRunEndsOnWouldHaveGiven(t *testing.T) {
	t.Parallel()

	s, setup, page, browser, base := watchApp(t)
	page("/installed?setup_action=install&installation_id=7")
	setup.set(labelThereRow)
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.WorkerKeyMade, Agent: "octo", Detail: "builder"})

	// The agent asks for work: Mergepace hands nothing out.
	tok, _, _ := listed(t, s)(s.Tokens.Make("acme/app", "octo", time.Now()))
	if code, out := call(t, "POST", base+"/api/v1/next", tok, `{"repo":"acme/app","agent":"octo/builder-1"}`); code != http.StatusOK ||
		!strings.Contains(out, WhyWatchOnly) {
		t.Fatalf("next_task: %d %s", code, out)
	}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/builder-1"}) // connected
	if body := page("/start/part?repo=acme/app&open=agent"); screenOf(body) != stepCareful {
		t.Fatalf("connected in Watch only\n%s", body)
	}

	s.noteWouldHave("acme/app", "start:test", events.Event{Task: "#12", Detail: "given #12 to a builder"})
	req, _ := http.NewRequest(http.MethodGet, base+"/start/part?repo=acme/app&open=agent", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("HX-Redirect"); to != "/start?repo=acme%2Fapp&step=tour" {
		t.Fatalf("would have given: redirect %q", to)
	}
	if body := page("/start?repo=acme/app&step=tour"); !strings.Contains(body, "Would have given #12 to a builder. Mergepace is only watching") {
		t.Fatalf("the tour in Watch only\n%s", body)
	}
	if body := page("/settings?repo=acme/app&open=setup"); firstRunOpen(body) {
		t.Fatalf("setup once done\n%s", body)
	}
}

// Only a repository new to Mergepace starts in Watch only: one with
// events, one with saved settings, one with a mode set above it, or one
// whose facts can't be read keeps Full, as before.
func TestOnlyNewRepositoriesStartInWatchOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(s *Server)
	}{
		{"events", func(s *Server) {
			s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#3"})
		}},
		{"an agent asked", func(s *Server) {
			s.Events.Add(events.Event{Repo: "acme/app", Kind: events.TaskAsked, Agent: "octo/builder-1", Detail: "empty"})
		}},
		{"a claim in the saved log", func(s *Server) {
			s.RepoClaimed = func(context.Context, string) (bool, error) { return true, nil }
		}},
		{"the saved log can't be read", func(s *Server) {
			s.RepoClaimed = func(context.Context, string) (bool, error) { return false, errors.New("down") }
		}},
		{"events in the saved log", func(s *Server) {
			s.RepoHasEvents = func(context.Context, string) (bool, error) { return true, nil }
		}},
		{"the saved events can't be read", func(s *Server) {
			s.RepoHasEvents = func(context.Context, string) (bool, error) { return false, errors.New("down") }
		}},
		{"saved settings", func(s *Server) {
			if _, _, err := s.Settings.Update("acme/app", func(st *settings.Settings) { st.MaxAgents = 2 }); err != nil {
				t.Fatal(err)
			}
		}},
		{"a mode set above", func(s *Server) {
			modeAt(s, levels.Org, settings.ModeFull)
		}},
		{"a mode the workspace set on it", func(s *Server) { modeAt(s, levels.Repo, settings.ModeHandOut) }},
		{"the mode above can't be read", func(s *Server) {
			modeAt(s, levels.Org, "").fail = true
		}},
		{"settings still loading", func(s *Server) {
			s.SettingsReady = func() bool { return false }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, _, _, _ := watchApp(t)
			c.setup(s)
			saved, _ := s.Settings.Get("acme/app")
			if s.startWatching(ctx, "acme/app") {
				t.Fatal("saved Watch only")
			}
			if after, _ := s.Settings.Get("acme/app"); after.Mode != saved.Mode {
				t.Fatalf("mode %q, was %q", after.Mode, saved.Mode)
			}
			if n := len(modeChanges(s)); n != 0 {
				t.Fatalf("%d mode changes", n)
			}
		})
	}

	// Nothing set above: it does start in Watch only.
	s, _, _, _, _ := watchApp(t)
	modeAt(s, levels.Org, "")
	s.RepoClaimed = func(context.Context, string) (bool, error) { return false, nil }
	s.RepoHasEvents = func(context.Context, string) (bool, error) { return false, nil }
	if !s.startWatching(ctx, "acme/app") {
		t.Fatal("a new repository with nothing set above should start in Watch only")
	}
}

// While the code host's branch rules can't be read (they might require
// Mergepace's check, which Watch only makes neutral), nothing changes.
func TestNewRepositoryKeepsFullWhileRulesUnread(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
	if m, _ := s.modeOf("acme/app"); m != settings.ModeFull {
		t.Fatalf("mode %q, want Full", m)
	}
}
