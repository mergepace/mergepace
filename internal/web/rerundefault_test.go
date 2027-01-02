package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// rerunDefaultApp is a server where nobody chose the three re-runs: the
// repository's saved settings are in Full (changed by change), its own
// file has no ci: section, the GitHub App's installation on acme/app has
// the permissions perms ("" for an installation lookup that fails), and
// what repositories are told is kept in memory. The router reads the
// saved settings and asks this server for the default, as main.go wires
// it.
func rerunDefaultApp(t *testing.T, perms string, change func(*settings.Settings)) (*Server, *startFiles, *toldMem, *time.Time) {
	t.Helper()
	app, files, _, _, clock := startEventApp(t)
	files.set("h1", "pace:\n  max_agents: 3\n", true)
	routes := githubtest.Routes{"/app/installations/7/access_tokens": `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`}
	if perms != "" {
		routes["/repos/acme/app/installation"] = `{"id":7,"permissions":` + perms + `}`
	}
	appHost := githubtest.NewServer(t, routes)
	app.App = ghapp.New(99, testAppKey(t), appHost.URL)
	app.App.HTTP = githubtest.HTTP(appHost)
	app.App.Now = app.Now
	app.Settings = &settings.Store{Base: app.Config}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Mode = settings.ModeFull
		if change != nil {
			change(st)
		}
	}); err != nil {
		t.Fatal(err)
	}
	mem := keepTold(app)
	app.Router.ConfigFor = func(repo string) (config.Config, error) { return app.Settings.For(repo).Apply(app.Settings.Base), nil }
	app.Router.RerunOn = app.RerunFailedOnMain
	app.Router.RerunByDefault = app.RerunByDefault
	return app, files, mem, clock
}

const ciWrite = `{"actions":"write","contents":"write"}`

// #1918: where nobody chose them, agents may take tasks and the code host
// lets Mergepace write to CI, the three re-runs are on by default. The
// first re-run tells the repository (one notice line for the three) and
// runs nothing; a day later each runs, and reading it counts it on.
func TestRerunsOnByDefaultAfterTheNotice(t *testing.T) {
	t.Parallel()
	app, _, mem, clock := rerunDefaultApp(t, ciWrite, nil)
	ctx := context.Background()
	if app.Router.RerunStoppedOnFor(ctx, "acme/app", app.RerunStoppedOnPulls) {
		t.Fatal("read as on before the repository was told")
	}
	if app.RerunByDefault(ctx, "acme/app", config.RerunStoppedOnPullsKey, true) {
		t.Fatal("the first re-run ran before the repository was told")
	}
	told, ok := mem.get(newdefaults.Reruns)
	if !ok || !told.At.Equal(*clock) || told.Answer != "" {
		t.Fatalf("told: %+v %v", told, ok)
	}
	start := *clock
	*clock = clock.Add(newdefaults.Wait - time.Minute)
	for _, key := range config.RerunKeys {
		if app.RerunByDefault(ctx, "acme/app", key, true) {
			t.Fatalf("%s ran within the 24 hours", key)
		}
	}
	// A page shows it coming, from what is saved.
	if !app.rerunDefaultShown(ctx, "acme/app", config.RerunReportedFlakyOnPullsKey) {
		t.Fatal("the page doesn't show it on while it waits")
	}
	*clock = clock.Add(2 * time.Minute)
	for _, key := range config.RerunKeys {
		if !app.RerunByDefault(ctx, "acme/app", key, true) {
			t.Fatalf("%s is off after the wait", key)
		}
	}
	if !app.Router.RerunStoppedOnFor(ctx, "acme/app", app.RerunStoppedOnPulls) || !app.Router.RerunReportedFlakyOnFor(ctx, "acme/app", app.RerunReportedFlakyOnPulls) {
		t.Fatal("the router reads the pull request re-runs as off")
	}
	if app.Router.RerunOnFor(ctx, "acme/app") {
		t.Fatal("Setup's row counts Mergepace's default")
	}
	if again, _ := mem.get(newdefaults.Reruns); !again.At.Equal(start) {
		t.Fatalf("the notice's time moved: %+v", again)
	}
}

// Nothing is run again and nothing is told in Watch only, while the mode
// can't be read, without the permission to write to CI or while it can't
// be read, and after a person's own off (the page, the server's file, a
// level's lock); the notice's off keeps it off. No notice asks for the
// permission.
func TestRerunsOnByDefaultKeepChoices(t *testing.T) {
	t.Parallel()
	off := false
	for name, c := range map[string]struct {
		perms  string
		change func(*settings.Settings)
		base   func(*config.Config)
		answer string
		keys   []string // kept off; nil: all three
		told   bool
	}{
		"watch only":        {perms: ciWrite, change: func(st *settings.Settings) { st.Mode = settings.ModeWatch }},
		"mode unknown":      {perms: ciWrite, change: func(st *settings.Settings) { st.Mode = "nonsense" }},
		"no CI write":       {perms: `{"actions":"read","contents":"write"}`},
		"permission unread": {},
		"stopped off here":  {perms: ciWrite, change: func(st *settings.Settings) { st.RerunStoppedOff = true }, keys: []string{config.RerunStoppedOnPullsKey}, told: true},
		"flaky off here":    {perms: ciWrite, change: func(st *settings.Settings) { st.RerunFlakyOff = true }, keys: []string{config.RerunReportedFlakyOnPullsKey}, told: true},
		"main off here":     {perms: ciWrite, change: func(st *settings.Settings) { st.RerunFailedOnMain = &off }, keys: []string{config.RerunFailedOnMainKey}, told: true},
		"server file false": {perms: ciWrite, base: func(cfg *config.Config) { cfg.CI.RerunStoppedOnPullsSet = true }, keys: []string{config.RerunStoppedOnPullsKey}, told: true},
		"locked only stricter": {perms: ciWrite, base: func(cfg *config.Config) {
			cfg.Lock.Modes = map[string]string{"ci.rerun_failed_on_main": config.LockStricter}
		}, keys: []string{config.RerunFailedOnMainKey}, told: true},
		"notice off": {perms: ciWrite, answer: newdefaults.AnswerOff, told: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _, mem, clock := rerunDefaultApp(t, c.perms, c.change)
			if c.base != nil {
				c.base(&app.Settings.Base)
			}
			if c.answer != "" {
				mem.told["acme/app|"+newdefaults.Reruns] = newdefaults.Told{Setting: newdefaults.Reruns, At: *clock, Answer: c.answer}
			}
			keys := c.keys
			if keys == nil {
				keys = config.RerunKeys
			}
			ctx := context.Background()
			for _, key := range config.RerunKeys {
				app.RerunByDefault(ctx, "acme/app", key, true)
			}
			*clock = clock.Add(2 * newdefaults.Wait)
			for _, key := range keys {
				if app.RerunByDefault(ctx, "acme/app", key, true) || app.rerunDefaultShown(ctx, "acme/app", key) {
					t.Errorf("%s is on by default", key)
				}
			}
			if _, told := mem.get(newdefaults.Reruns); told != c.told {
				t.Fatalf("told %v, want %v", told, c.told)
			}
		})
	}
}

// false, or any value that isn't true, in the repository's own file keeps
// that one re-run off; a true there is the repository's own on, with no
// notice. A file Mergepace couldn't read keeps the default off.
func TestRerunsOnByDefaultRepoFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, files, mem, clock := rerunDefaultApp(t, ciWrite, nil)
	files.set("h1", "ci:\n  rerun_stopped_on_pulls: false\n  rerun_reported_flaky_on_pulls: maybe\n", true)
	app.RerunByDefault(ctx, "acme/app", config.RerunFailedOnMainKey, true)
	*clock = clock.Add(2 * newdefaults.Wait)
	for _, key := range []string{config.RerunStoppedOnPullsKey, config.RerunReportedFlakyOnPullsKey} {
		if app.RerunByDefault(ctx, "acme/app", key, true) {
			t.Errorf("%s is on by default with false in the repository's file", key)
		}
	}
	if !app.RerunByDefault(ctx, "acme/app", config.RerunFailedOnMainKey, true) {
		t.Error("another re-run's false kept ci.rerun_failed_on_main off")
	}

	app, files, mem, _ = rerunDefaultApp(t, ciWrite, nil)
	files.mu.Lock()
	files.down = true
	files.mu.Unlock()
	app.RerunByDefault(ctx, "acme/app", config.RerunStoppedOnPullsKey, true)
	if _, told := mem.get(newdefaults.Reruns); told {
		t.Fatal("told while the repository's file can't be read")
	}
}

// An "off" from before it was always saved, found in What changed here,
// keeps that re-run off.
func TestRerunsOnByDefaultOlderOff(t *testing.T) {
	t.Parallel()
	app, _, _, clock := rerunDefaultApp(t, ciWrite, nil)
	app.Events.Add(events.Event{At: *clock, Repo: "acme/app", Kind: events.SettingChanged, Agent: "octo",
		Detail: events.SettingChangedDetail(false, rerunStoppedName+": on → off")})
	ctx := context.Background()
	app.RerunByDefault(ctx, "acme/app", config.RerunFailedOnMainKey, true)
	*clock = clock.Add(2 * newdefaults.Wait)
	if app.RerunByDefault(ctx, "acme/app", config.RerunStoppedOnPullsKey, true) {
		t.Error("on by default after a person turned it off")
	}
	if !app.RerunByDefault(ctx, "acme/app", config.RerunReportedFlakyOnPullsKey, true) {
		t.Error("another re-run's older off kept it off")
	}
}

// The code host's "permissions accepted" event with Actions: read and write
// tells each repository it names once, where the default is in force, with
// no read of the permission; another permission tells nobody, and neither
// does Watch only.
func TestRerunsToldWhenCIWriteIsGranted(t *testing.T) {
	t.Parallel()
	app, _, mem, _ := rerunDefaultApp(t, "", nil) // the lookup fails: only the event says so
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	accepted := func(perms string) string {
		return `{"action":"new_permissions_accepted","installation":{"id":5,"account":{"login":"acme","id":50,"type":"Organization"},"permissions":` + perms +
			`},"repositories":[{"full_name":"acme/app"}]}`
	}
	deliverOK(t, srv.URL, "installation", accepted(`{"issues":"write","actions":"read"}`))
	settleBackground(t, app)
	if _, told := mem.get(newdefaults.Reruns); told {
		t.Fatal("told after another permission was accepted")
	}
	deliverOK(t, srv.URL, "installation", accepted(`{"actions":"write"}`))
	settleBackground(t, app)
	first, told := mem.get(newdefaults.Reruns)
	if !told {
		t.Fatal("not told after Actions: read and write was accepted")
	}
	deliverOK(t, srv.URL, "installation", accepted(`{"actions":"write"}`))
	settleBackground(t, app)
	if again, _ := mem.get(newdefaults.Reruns); !again.At.Equal(first.At) {
		t.Fatalf("told again: %+v", again)
	}

	watch, _, wmem, _ := rerunDefaultApp(t, "", func(st *settings.Settings) { st.Mode = settings.ModeWatch })
	watch.rerunGranted([]string{"acme/app"})
	settleBackground(t, watch)
	if _, told := wmem.get(newdefaults.Reruns); told {
		t.Fatal("told in Watch only")
	}
}

// Turning off on the Merging page what was left to Mergepace's default is
// named "on → off" in What changed here, and saves the off, so the default
// never turns it on again; turning it on is named as before, as looser.
func TestSettingMovesNameTheRerunDefaultOff(t *testing.T) {
	t.Parallel()
	base := config.Default()
	left := settings.From("acme/app", base)
	off := left
	if problem := panels.SetKey(&off, base, config.RerunStoppedOnPullsKey, "off"); problem != "" {
		t.Fatal(problem)
	}
	if !bool(off.RerunStoppedOff) || off.Apply(base).RerunDefault(config.RerunStoppedOnPullsKey) {
		t.Fatalf("the off isn't saved: %+v", off)
	}
	moves := settingMoves(left, off, base)
	if len(moves) != 1 || moves[0].name != rerunStoppedName || moves[0].was != "on" || moves[0].now != "off" || moves[0].looser {
		t.Fatalf("moves: %+v", moves)
	}
	on := off
	if problem := panels.SetKey(&on, base, config.RerunStoppedOnPullsKey, "on"); problem != "" || bool(on.RerunStoppedOff) {
		t.Fatalf("on: %q %+v", problem, on)
	}
	if moves := settingMoves(off, on, base); len(moves) != 1 || !moves[0].looser || moves[0].now != "on" {
		t.Fatalf("moves: %+v", moves)
	}
}
