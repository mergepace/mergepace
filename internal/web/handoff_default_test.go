package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// handoffDefaultServer is handoffOpenServer where nobody set
// handoff.open_pull_request, the repository's saved settings are changed by
// change (Full by default), what repositories are told is kept, and the
// server's settings are set by set (nil: none).
func handoffDefaultServer(t *testing.T, host *pullHost, h *triedHandoffs, at *time.Time, set func(*config.Config), change func(*settings.Settings)) (*Server, *toldMem) {
	t.Helper()
	var mem *toldMem
	_, app := handoffOpenServerWith(t, host, h, at, set, func(app *Server) {
		app.Settings = &settings.Store{Base: app.Config}
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.Mode = settings.ModeFull
			if change != nil {
				change(st)
			}
		}); err != nil {
			t.Fatal(err)
		}
		mem = keepTold(app)
	})
	return app, mem
}

// handoffTry saves the hand-off of #5 and makes the tries a decision at *at
// would make.
func handoffTry(t *testing.T, app *Server, h *triedHandoffs, at time.Time) {
	t.Helper()
	w := route.Handoff{Task: "#5", Branch: "feat/5-x"}
	if len(h.saved()) == 0 {
		h.rows = append(h.rows, w)
	}
	app.handoffsWaiting("acme/app", []route.Handoff{w}, at)
	settleBackground(t, app)
}

// #1917: where nobody set handoff.open_pull_request and agents may take
// tasks, the first hand-off saves the notice line and opens nothing; 24
// hours later Mergepace opens the pull request, once.
func TestHandoffOpenOnByDefaultAfterTheNotice(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	host, h := &pullHost{t: t}, &triedHandoffs{}
	app, mem := handoffDefaultServer(t, host, h, &at, nil, nil)
	if on, err := app.handoffOpenSetting("acme/app"); !on || err != nil {
		t.Fatalf("setting: on %v, err %v; want on by default", on, err)
	}
	handoffTry(t, app, h, at)
	if n := len(host.opened()); n != 0 {
		t.Fatalf("opened %d before the repository was told", n)
	}
	told, ok := mem.get(newdefaults.HandoffOpen)
	if !ok || !told.At.Equal(at) || told.Answer != "" {
		t.Fatalf("told: %+v %v", told, ok)
	}
	start := at
	at = at.Add(newdefaults.Wait - time.Minute)
	handoffTry(t, app, h, at)
	if n := len(host.opened()); n != 0 {
		t.Fatalf("opened %d within the 24 hours", n)
	}
	at = at.Add(2 * time.Minute)
	handoffTry(t, app, h, at)
	if got := host.opened(); len(got) != 1 || got[0]["head"] != "feat/5-x" {
		t.Fatalf("opened %+v after the wait, want one from feat/5-x", got)
	}
	if again, _ := mem.get(newdefaults.HandoffOpen); !again.At.Equal(start) {
		t.Fatalf("the notice's time moved: %+v", again)
	}
}

// Nothing is opened, and nothing told, in Watch only, after a person's own
// "off" (on the page or on the notice), with false in the server's file or
// while the notice can't be kept; a person's own "on" needs no notice.
func TestHandoffOpenOnByDefaultKeepsChoices(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set     func(*config.Config)
		change  func(*settings.Settings)
		answer  string
		nowhere bool
		opens   bool
		told    bool
	}{
		"watch only":      {change: func(st *settings.Settings) { st.Mode = settings.ModeWatch }},
		"mode unknown":    {change: func(st *settings.Settings) { st.Mode = "nonsense" }},
		"person's off":    {change: func(st *settings.Settings) { st.OpenPullsOff = true }},
		"server file off": {set: func(cfg *config.Config) { cfg.Handoff.OpenPullRequestOff = true }},
		"notice off":      {answer: newdefaults.AnswerOff, told: true},
		"kept nowhere":    {nowhere: true},
		"kept on":         {answer: newdefaults.AnswerKept, told: true, opens: true},
		"person's on":     {change: func(st *settings.Settings) { st.OpenPulls = true }, opens: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
			host, h := &pullHost{t: t, forbid: !c.opens}, &triedHandoffs{}
			app, mem := handoffDefaultServer(t, host, h, &at, c.set, c.change)
			if c.answer != "" {
				mem.told["acme/app|"+newdefaults.HandoffOpen] = newdefaults.Told{Setting: newdefaults.HandoffOpen, At: at, Answer: c.answer}
			}
			if c.nowhere {
				app.BranchPushes = &fakeBranchPushes{}
			}
			if c.change != nil || c.set != nil {
				// The router reads the repository's saved settings.
				app.Router.ConfigFor = func(repo string) (config.Config, error) { return app.Settings.For(repo).Apply(app.Settings.Base), nil }
			}
			handoffTry(t, app, h, at)
			at = at.Add(2 * newdefaults.Wait)
			handoffTry(t, app, h, at)
			if n := len(host.opened()); (n == 1) != c.opens || n > 1 {
				t.Fatalf("opened %d, want opens %v", n, c.opens)
			}
			if _, told := mem.get(newdefaults.HandoffOpen); told != c.told {
				t.Fatalf("told %v, want %v", told, c.told)
			}
		})
	}
}

// A repository's own file that says false keeps the default off; one
// Mergepace hasn't read keeps it off too, until it is read.
func TestHandoffOpenOnByDefaultRepoFile(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	host, h := &pullHost{t: t, forbid: true}, &triedHandoffs{}
	app, mem := handoffDefaultServer(t, host, h, &at, nil, nil)
	app.Router.RepoFile = func(_ string, c config.Config) config.Config {
		return config.RepoRouter([]byte("handoff:\n  open_pull_request: false\n")).Apply(c)
	}
	handoffTry(t, app, h, at)
	at = at.Add(2 * newdefaults.Wait)
	handoffTry(t, app, h, at)
	if _, told := mem.get(newdefaults.HandoffOpen); told || len(host.opened()) != 0 {
		t.Fatalf("told %v, opened %v with false in the repository's file", told, host.opened())
	}
	if on, err := app.handoffOpenSetting("acme/app"); on || err != nil {
		t.Fatalf("setting: on %v, err %v", on, err)
	}
}

// #1917: approving a computer that builds no longer says it turns this on,
// or asks, where it is on already by Mergepace's default.
func TestApproveSaysNothingWhereOnByDefault(t *testing.T) {
	t.Parallel()
	app, _, _, ask := worksSite(t, "admin")
	keepTold(app)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode = settings.ModeFull }); err != nil {
		t.Fatal(err)
	}
	if on, err := app.handoffOpenSetting("acme/app"); !on || err != nil {
		t.Fatalf("setting: on %v, err %v; want on by default", on, err)
	}
	_, part := ask("builder")
	lacks(t, part, "open_pulls", "Mergepace will also open")
}

// The notice lists the hand-off line with its own Turn off, which saves a
// person's "off" (OpenPullsOff), as the Merging panel's off does, so the
// default never comes back.
func TestNewDefaultsNoticeTurnsHandoffOff(t *testing.T) {
	t.Parallel()
	srv, app, c, _, _, _ := flakyCloseSite(t, "admin")
	mem := keepTold(app)
	mem.told["acme/app|"+newdefaults.HandoffOpen] = newdefaults.Told{Setting: newdefaults.HandoffOpen, At: time.Now().Add(-time.Hour)}
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	if body = html.UnescapeString(body); !strings.Contains(body, "Open the pull request when an agent can't") || !strings.Contains(body, "Turn off: Open the pull request") {
		t.Fatalf("Needs you lacks the hand-off line:\n%s", body)
	}
	form := url.Values{"answer": {newdefaults.AnswerOff}, "setting": {newdefaults.HandoffOpen}}
	if code, _, msg := postAgentsForm(t, c, srv.URL, "/r/acme/app"+newDefaultsPath, "", form); code != http.StatusSeeOther {
		t.Fatalf("press: %d %s", code, msg)
	}
	if told, _ := mem.get(newdefaults.HandoffOpen); told.Answer != newdefaults.AnswerOff {
		t.Fatalf("answer saved: %+v", told)
	}
	if st := app.Settings.For("acme/app"); !bool(st.OpenPullsOff) || bool(st.OpenPulls) || st.BranchUpdates != "" {
		t.Fatalf("saved settings: %+v", st)
	}
}
