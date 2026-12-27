package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestPauseAllStarts(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	kicks := 0
	app.Launch.Kick = func(string) { kicks++ }
	fake := &launcher.Fake{KindName: "pasted", Pasted: true}
	kinds := new(launcher.Registry)
	kinds.Register(fake)
	runner := &dispatch.Runner{
		RepoFacts: func(_ context.Context, repo string) (dispatch.RepoFacts, error) {
			return dispatch.RepoFacts{Repo: repo, FreeTask: true, PaceTarget: 3, LastMerge: time.Now().Add(-time.Minute)}, nil
		},
		Store: pausedRunStore{db}, Kinds: kinds, Sealer: app.Launch.Sealer, Hold: app.StartsHold,
	}
	run := func() {
		t.Helper()
		if err := runner.Run(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
	}
	pause := func(action string) (int, string) {
		t.Helper()
		return call(t, "POST", u+"/"+action, sharedToken, `{"repo":"acme/app"}`)
	}

	if code, body := pause("pause-all"); code != http.StatusOK || !strings.Contains(body, `"starts_paused": true`) {
		t.Fatalf("pause: %d %s", code, body)
	}
	if !app.Settings.For("acme/app").StartsPaused || db.saved["l-a"].Paused {
		t.Fatal("not saved as paused, or the launcher itself was paused")
	}
	// Pausing again changes nothing and records nothing.
	if code, _ := pause("pause-all"); code != http.StatusOK {
		t.Fatalf("again: %d", code)
	}
	run()
	if len(fake.Calls()) != 0 || len(db.starts) != 0 {
		t.Fatalf("a paused repository started %d agents", len(fake.Calls()))
	}
	if held := runner.Held("acme/app"); len(held) != 1 || held[0].Why != "Starting agents is paused for acme/app." {
		t.Fatalf("held %+v, want the hold's words", held)
	}
	_, body := call(t, "GET", u+"?repo=acme/app", sharedToken, "")
	if !strings.Contains(body, `"starts_paused": true`) {
		t.Fatalf("list: %s", body)
	}
	// An access key can't resume (or pause).
	if code, _ := call(t, "POST", u+"/resume-all", agentToken(t, app, "acme/app"), `{"repo":"acme/app"}`); code != http.StatusForbidden {
		t.Fatalf("access key: %d, want 403", code)
	}
	if code, body := pause("resume-all"); code != http.StatusOK || !strings.Contains(body, `"starts_paused": false`) {
		t.Fatalf("resume: %d %s", code, body)
	}
	if kicks != 1 {
		t.Fatalf("%d kicks, want 1 (on resume)", kicks)
	}
	run()
	if len(fake.Calls()) != 1 {
		t.Fatalf("%d starts after resuming, want 1", len(fake.Calls()))
	}
	evs := budgetEvents(app)
	if len(evs) != 2 || evs[0].Kind != events.LaunchPaused || evs[1].Kind != events.LaunchResumed || evs[0].Agent != launcherBy {
		t.Fatalf("events %+v, want paused then resumed", evs)
	}
	if code, _ := call(t, "POST", u+"/pause-all", sharedToken, `{"repo":"bad"}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad repo: %d", code)
	}
	// Without repository settings it says what to do instead.
	app.Settings = nil
	if code, body := pause("pause-all"); code != http.StatusServiceUnavailable || !strings.Contains(body, "pause each launcher") {
		t.Fatalf("no settings: %d %s", code, body)
	}
}

// Pausing all starts only makes things stricter, so it isn't refused for
// another saved field that no longer passes the checks (the server's
// defaults changed); resuming is checked and says what to fix.
func TestPauseAllWithInvalidSettings(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	st := settings.From("acme/app", app.Settings.Base)
	st.StrongLabel = ""
	if n, _ := app.Settings.Restore([]settings.Settings{st}); n != 1 {
		t.Fatal("settings not restored")
	}
	app.Settings.Base.Tasks.StrongLabel = st.Label // now clashes with the task label
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) { s.MaxAgents++ }); err == nil {
		t.Fatal("test settings should fail the checks")
	}
	if code, body := call(t, "POST", u+"/pause-all", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK || !strings.Contains(body, `"starts_paused": true`) {
		t.Fatalf("pause: %d %s", code, body)
	}
	if !app.Settings.For("acme/app").StartsPaused {
		t.Fatal("pause not saved")
	}
	code, body := call(t, "POST", u+"/resume-all", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "weren't resumed") || !strings.Contains(body, "strong label") {
		t.Fatalf("resume: %d %s, want 422 naming the strong label", code, body)
	}
	if !app.Settings.For("acme/app").StartsPaused {
		t.Fatal("a refused resume was saved")
	}
}

// With no saved settings, a refusal names the server's defaults, not
// saved settings the repository doesn't have.
func TestPauseAllRefusedByServerDefaults(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	app.Settings.Base.Tasks.StrongLabel = settings.From("acme/app", app.Settings.Base).Label // clashes with the task label
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("test wants no saved settings")
	}
	code, body := call(t, "POST", u+"/pause-all", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "weren't paused") ||
		!strings.Contains(body, "server's default settings") || !strings.Contains(body, ".mergepace.yml") || strings.Contains(body, "saved settings need fixing") {
		t.Fatalf("pause: %d %s, want 422 naming the server's default settings", code, body)
	}
	if app.Settings.For("acme/app").StartsPaused {
		t.Fatal("a refused pause was saved")
	}
}

// A pause is stricter, so it is saved even while the code host can't say
// which repository is at the name (#1136); a resume then is refused, saying
// why, without blaming the repository's settings.
func TestPauseAllWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	app.Settings.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	code, body := call(t, "POST", u+"/pause-all", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusOK {
		t.Fatalf("pause: %d %s, want 200", code, body)
	}
	if !app.Settings.For("acme/app").StartsPaused {
		t.Fatal("the pause wasn't saved")
	}
	code, body = call(t, "POST", u+"/resume-all", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "code host is reachable") || strings.Contains(body, "need fixing") {
		t.Fatalf("resume: %d %s, want 503 saying the code host can't be read", code, body)
	}
	if !app.Settings.For("acme/app").StartsPaused {
		t.Fatal("resumed while the ID couldn't be read")
	}
}

// While saved settings haven't loaded a pause can't be read, so starts
// count as paused (fail closed) and a run starts nothing.
func TestStartsPausedWhileSettingsLoad(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	ready := false
	app.SettingsReady = func() bool { return ready }
	if !app.StartsPaused("acme/app") {
		t.Fatal("not paused while saved settings are loading")
	}
	fake := &launcher.Fake{KindName: "pasted", Pasted: true}
	kinds := new(launcher.Registry)
	kinds.Register(fake)
	runner := &dispatch.Runner{
		RepoFacts: func(_ context.Context, repo string) (dispatch.RepoFacts, error) {
			return dispatch.RepoFacts{Repo: repo, FreeTask: true, PaceTarget: 3, LastMerge: time.Now().Add(-time.Minute)}, nil
		},
		Store: pausedRunStore{db}, Kinds: kinds, Sealer: app.Launch.Sealer, Hold: app.StartsHold,
	}
	if err := runner.Run(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("%d starts while saved settings are loading, want 0", len(fake.Calls()))
	}
	if held := runner.Held("acme/app"); len(held) != 1 || !strings.Contains(held[0].Why, "Saved settings are still loading") {
		t.Fatalf("held %+v, want the loading words", held)
	}
	ready = true
	if app.StartsPaused("acme/app") {
		t.Fatal("paused once settings loaded, with no pause saved")
	}
	if err := runner.Run(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls()) != 1 {
		t.Fatalf("%d starts once settings loaded, want 1", len(fake.Calls()))
	}
}

// A pause made while the Settings page is being saved or reset is never
// undone by that save or reset: the page reads what it keeps and writes in
// one step. The pause lands when the handler first asks the time, after
// it has checked the request and before it saves.
func TestSettingsPageSaveDuringPause(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	now := app.Now
	reset := url.Values{"repo": {"acme/app"}, "action": {"reset"}}
	for name, form := range map[string]url.Values{"save": goodForm(), "reset": reset} {
		// 9 agents at most: the reset to the server's 8 loosens nothing.
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MaxAgents, st.StartsPaused = 9, false }); err != nil {
			t.Fatal(err)
		}
		armed := true
		app.Now = func() time.Time {
			if armed {
				armed = false
				if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
					t.Error(err)
				}
			}
			return now()
		}
		if resp, body := sendForm(t, c, site.URL, form); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, body)
		}
		app.Now = now
		if armed {
			t.Fatalf("%s: the pause wasn't made", name)
		}
		if !app.Settings.For("acme/app").StartsPaused {
			t.Fatalf("%s undid a pause made at the same moment", name)
		}
	}
}
