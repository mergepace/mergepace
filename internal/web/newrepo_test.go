package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// tokenOnlyApp is a server without the GitHub App, with saved settings.
func tokenOnlyApp(t *testing.T) *Server {
	t.Helper()
	app, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"} // the found entries read no real host
	app.Settings = &settings.Store{Base: config.Default()}
	app.WebhookSecret = "s3cret"
	return app
}

func usageOf(app *Server, repo string) string {
	return settings.UsageOf(app.Settings.Config(repo), app.Settings.For(repo).Reviewers())
}

// #1465: on a server without the GitHub App, a repository's first webhook
// starts it on Small, before the webhook's own events are recorded. One
// Mergepace already recorded something for, or with saved settings, keeps
// what it has, and a later webhook changes nothing.
func TestTokenOnlyWebhookStartsNewRepoOnSmall(t *testing.T) {
	t.Parallel()

	app := tokenOnlyApp(t)
	srv := serveApp(t, app)
	send := func(repo string, pr int) {
		t.Helper()
		body := `{"action":"opened","repository":{"full_name":"` + repo + `","default_branch":"main"},"pull_request":{"number":` + strconv.Itoa(pr) +
			`,"head":{"ref":"feature/x","sha":"abc123abc123"},"base":{"ref":"main"},"user":{"login":"octo"}}}`
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s: %d", repo, code)
		}
	}
	medium := usageOf(app, "acme/none")
	if medium == settings.UsageSmall {
		t.Fatal("the defaults are already Small: the test shows nothing")
	}
	app.Events.Add(events.Event{Repo: "acme/old", Kind: events.PROpened, PR: 1})
	if _, _, err := app.Settings.Update("acme/kept", func(st *settings.Settings) { st.MaxAgents, st.DailyStarts = 9, 50 }); err != nil {
		t.Fatal(err)
	}

	send("acme/new", 1)
	if got := usageOf(app, "acme/new"); got != settings.UsageSmall {
		t.Fatalf("new repository: %q, want small", got)
	}
	saved, _ := app.Settings.Get("acme/new")
	if saved.UpdatedBy != newRepoBy {
		t.Fatalf("saved by %q, want %q", saved.UpdatedBy, newRepoBy)
	}
	send("acme/new", 2)
	if again, _ := app.Settings.Get("acme/new"); !again.UpdatedAt.Equal(saved.UpdatedAt) {
		t.Fatalf("a later webhook changed the settings: %+v", again)
	}

	send("acme/old", 2)
	if got := usageOf(app, "acme/old"); got != medium {
		t.Fatalf("a repository with events: %q, want %q", got, medium)
	}
	if _, saved := app.Settings.Get("acme/old"); saved {
		t.Fatal("settings were saved for a repository Mergepace already knew")
	}
	send("acme/kept", 1)
	if st, _ := app.Settings.Get("acme/kept"); st.MaxAgents != 9 || st.DailyStarts != 50 {
		t.Fatalf("saved settings changed: %+v", st)
	}
}

// #1465: an agent's first checked call is a first sight too; with the
// GitHub App, the installation event does it (startNewRepos), so nothing
// is saved here.
func TestTokenOnlyAgentCallStartsNewRepoOnSmall(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app := tokenOnlyApp(t)
	store, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: app.GitHub, Leases: store, Config: config.Default(), Now: time.Now}
	medium := usageOf(app, "acme/none")
	app.seen(ctx, "acme/agents", "builder-1")
	if got := usageOf(app, "acme/agents"); got != settings.UsageSmall {
		t.Fatalf("first agent call: %q, want small", got)
	}

	withApp := tokenOnlyApp(t)
	withApp.App = &ghapp.App{}
	withApp.startNewSeen(ctx, "acme/agents")
	if got := usageOf(withApp, "acme/agents"); got != medium {
		t.Fatalf("with the app: %q, want %q", got, medium)
	}
}

// Each repository is checked once (any case), and the list stays at its
// cap once full.
func TestNewSeenOnce(t *testing.T) {
	t.Parallel()

	var n newSeen
	if !n.first("Acme/App") || n.first("acme/app") {
		t.Fatal("checked twice")
	}
	for i := 0; n.seen.Len() < newSeenMax; i++ {
		n.first("acme/r" + strconv.Itoa(i))
	}
	if !n.first("acme/more") || n.seen.Len() != newSeenMax {
		t.Fatalf("not kept at the cap when full: %d", n.seen.Len())
	}
}

// A new repository's Small preset is saved at its level too, as Mergepace
// itself, so it never runs with the server's larger count once decisions
// read levels (#210).
func TestNewRepoSmallSavesTheLevel(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app := tokenOnlyApp(t)
	fl := heldLevels(app)
	app.startNewSeen(ctx, "acme/app")
	if got := usageOf(app, "acme/app"); got != settings.UsageSmall {
		t.Fatalf("usage %q, want small", got)
	}
	row, _ := app.Settings.Get("acme/app")
	saves := fl.savesMade()
	want := levels.AgentRange{Fewest: row.MinAgents, Most: row.MaxAgents}
	if len(saves) != 1 || !saves[0].who.IsServer() || heldWritten(fl)[levels.Agents] != want {
		t.Fatalf("saves at the level: %+v, want agents %+v by the server", saves, want)
	}
}

// #1612: on a server without the GitHub App, the first sight starts a new
// repository in Watch only as well, as an App install does: it records a
// mode change by Mergepace (new repository).
func TestTokenOnlyFirstSightStartsWatchOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app := tokenOnlyApp(t)
	app.startNewSeen(ctx, "acme/new")
	if m, known := app.modeOf("acme/new"); !known || m != settings.ModeWatch {
		t.Fatalf("mode %q (known %v), want Watch only", m, known)
	}
	if got := usageOf(app, "acme/new"); got != settings.UsageSmall {
		t.Fatalf("usage %q, want small", got)
	}
	changes := newModeChanges(app, "acme/new")
	if len(changes) != 1 || changes[0].Agent != newRepoBy || changes[0].Detail != settings.ModeFull+" "+settings.ModeWatch {
		t.Fatalf("mode changes %+v, want one by %q from full to watch", changes, newRepoBy)
	}
}

// #1612: nothing changes for a repository with its own settings or any
// events, with the GitHub App, or while settings can't be read (a mode set
// above: TestOnlyNewRepositoriesStartInWatchOnly).
func TestTokenOnlyFirstSightKeepsWhatIsThere(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, c := range []struct {
		name  string
		setup func(app *Server)
	}{
		{"saved settings", func(app *Server) {
			if _, _, err := app.Settings.Update("acme/new", func(st *settings.Settings) { st.MaxAgents = 3 }); err != nil {
				t.Fatal(err)
			}
		}},
		{"events", func(app *Server) { app.Events.Add(events.Event{Repo: "acme/new", Kind: events.PROpened, PR: 1}) }},
		{"the GitHub App", func(app *Server) { app.App = &ghapp.App{} }},
		{"settings not ready", func(app *Server) { app.SettingsReady = func() bool { return false } }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			app := tokenOnlyApp(t)
			c.setup(app)
			before, _ := app.Settings.Get("acme/new")
			app.startNewSeen(ctx, "acme/new")
			after, _ := app.Settings.Get("acme/new")
			if after.Mode != before.Mode {
				t.Fatalf("mode %q, was %q: want it unchanged", after.Mode, before.Mode)
			}
			if ch := newModeChanges(app, "acme/new"); len(ch) != 0 {
				t.Fatalf("mode changes recorded: %+v", ch)
			}
		})
	}
}

func newModeChanges(app *Server, repo string) []events.Event {
	var out []events.Event
	list, _ := app.Events.Pending()
	for _, e := range list {
		if e.Repo == repo && e.Kind == events.ModeChanged {
			out = append(out, e)
		}
	}
	return out
}

// #1612: the mode stays as it is while the code host requires Mergepace's
// check, and while it can't be told whether it does (fail closed). Only a
// server with the GitHub App posts that check, so the check is tested on
// startWatching itself, which startNewSeen calls; a server with only a
// token never has the check required, and the control case shows Watch only
// is saved when nothing requires it.
func TestStartWatchingKeepsModeWhileCheckRequired(t *testing.T) {
	t.Parallel()

	const requiredRules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	for _, c := range []struct {
		name  string
		setup func(app *Server, h *prHost)
		want  bool
	}{
		{"nothing requires it", func(*Server, *prHost) {}, true},
		{"the host requires the check", func(_ *Server, h *prHost) {
			h.mu.Lock()
			h.rules = requiredRules
			h.mu.Unlock()
		}, false},
		{"the host can't say", func(app *Server, _ *prHost) {
			dead := githubtest.NewServer(t, http.NotFoundHandler())
			dead.Close()
			app.GitHub.BaseURL = dead.URL
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			app, h := checkSite(t, "", "")
			c.setup(app, h)
			if got := app.startWatching(context.Background(), "acme/app"); got != c.want {
				t.Fatalf("started watching %v, want %v", got, c.want)
			}
			m, _ := app.modeOf("acme/app")
			if (m == settings.ModeWatch) != c.want {
				t.Fatalf("mode %q, want Watch only %v", m, c.want)
			}
			if ch := modeChanges(app); (len(ch) == 1) != c.want || len(ch) > 1 {
				t.Fatalf("mode changes %+v, want one %v", ch, c.want)
			}
		})
	}
}

// #1319: a new repository starts with an approval that counts after main is
// merged in, saved beside Small and brought to its level, by Mergepace.
func TestNewRepoStartsWithCarryOver(t *testing.T) {
	t.Parallel()

	app := tokenOnlyApp(t)
	fl := heldLevels(app)
	app.startNewSeen(context.Background(), "acme/app")
	row, _ := app.Settings.Get("acme/app")
	if !app.Settings.Config("acme/app").Merge.CarryOn() || row.UpdatedBy != newRepoBy {
		t.Fatalf("saved %+v: want carry-over on, by %q", row, newRepoBy)
	}
	if got := heldWritten(fl)[levels.ApprovalCarriesOver]; got != true {
		t.Errorf("level got %v, want true", got)
	}
	// Seen again, or saved already: nothing changes.
	app.newSeen = newSeen{}
	app.startNewSeen(context.Background(), "acme/app")
	if n := len(fl.savesMade()); n != 1 {
		t.Errorf("saves at the level: %d, want 1", n)
	}
	// A repository nothing started stays off.
	if app.Settings.Config("acme/other").Merge.CarryOn() {
		t.Error("a repository nobody started carries approvals over")
	}
}

// A level above that locks it off, or allows only stricter, wins: nothing
// is saved for carry-over (the Small preset still is).
func TestNewRepoCarryOverRefusedAbove(t *testing.T) {
	t.Parallel()

	for name, lock := range map[string]levels.Lock{"locked": levels.Locked, "stricter": levels.Stricter} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := tokenOnlyApp(t)
			fl := heldLevels(app)
			fl.set(&fl.org, levelsOrg, levels.ApprovalCarriesOver, levels.Entry{Value: false, Lock: lock})
			app.startNewSeen(context.Background(), "acme/app")
			if app.Settings.Config("acme/app").Merge.CarryOn() {
				t.Error("carry-over saved under a lock")
			}
			if _, ok := heldWritten(fl)[levels.ApprovalCarriesOver]; ok {
				t.Error("carry-over written at the level under a lock")
			}
			if usageOf(app, "acme/app") != "small" {
				t.Errorf("usage %q, want small", usageOf(app, "acme/app"))
			}
		})
	}
}
