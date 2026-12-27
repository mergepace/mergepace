package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// madeUpTracker is a tracker kind whose reads answer refs, or err when the
// key isn't "good-key".
type madeUpTracker struct{ refs []string }

func (m *madeUpTracker) Name() string         { return "acmetrack" }
func (m *madeUpTracker) Owns(ref string) bool { return strings.HasPrefix(ref, "ACME-") }
func (m *madeUpTracker) Done(context.Context, string, string) error {
	return nil
}
func (m *madeUpTracker) Tasks(context.Context, string) ([]route.Task, error) {
	var out []route.Task
	for _, r := range m.refs {
		out = append(out, route.Task{Ref: r, Title: "Task " + r, SourceName: "acmetrack"})
	}
	return out, nil
}

func (m *madeUpTracker) kind() sources.Source {
	return sources.Source{
		Spec: integration.Spec{Name: "acmetrack", Title: "AcmeTrack", Area: integration.AreaTaskSource, Docs: "docs/tasks.md",
			Options: []integration.Option{{Key: "team", Label: "Team", Kind: integration.OptionText, Validate: func(v string) error {
				if strings.Contains(v, " ") {
					return errors.New("a team has no spaces")
				}
				return nil
			}}},
			Secrets: []integration.SecretSpec{{Key: "api_key", Label: "API key"}}},
		Ref: taskhelp.MustPattern(`ACME-[0-9]+`), Examples: []string{"ACME-1"},
		New: func(_, secrets map[string]string, _ *integration.Client) (route.TaskSource, error) {
			if secrets["api_key"] != "good-key" {
				return nil, errors.New("AcmeTrack refused the key.")
			}
			return m, nil
		},
	}
}

// trackerSite is sourcesSite with a made-up tracker to connect.
func trackerSite(t *testing.T) (*sourcesTest, *madeUpTracker) {
	t.Helper()
	st, m := sourcesSite(t), &madeUpTracker{refs: []string{"ACME-1", "ACME-2"}}
	st.app.Connections = &fakeConnections{}
	st.app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(st.app.Connectables, connected.Connectable(m.kind()))
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return false, nil }
	set := connected.New([]sources.Source{m.kind()}, TrackerConnections(st.app), st.app.Log, st.clock)
	st.app.Router.TaskSources = append(st.app.Router.TaskSources, set.TaskSources()...)
	return st, m
}

// trackerRow is the tracker's row on page, as text people see and its tags.
func trackerRow(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="source-acmetrack"`)
	if i < 0 {
		t.Fatalf("no row for the tracker:\n%s", page)
	}
	row, _, _ := strings.Cut(page[i:], "</li>")
	return html.UnescapeString(row)
}

func trackerPress(action string, kv ...string) url.Values {
	f := url.Values{"action": {action}, "source": {"acmetrack"}}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return f
}

// One press connects a tracker and says what it read; its tasks are handed
// out from then on, and Disconnect ends both.
func TestConnectATrackerFromRules(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	has(t, trackerRow(t, st.page(t)), `aria-label="Connect AcmeTrack"`, `name="option:team"`, `name="secret:api_key"`)

	code, body := st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"), true)
	if code != http.StatusOK {
		t.Fatalf("connect: %d", code)
	}
	row := trackerRow(t, body)
	has(t, row, "Saved. Read 2 open tasks from AcmeTrack.", `aria-label="AcmeTrack settings"`, "Disconnect", `value="WEB"`)
	if strings.Contains(body, "good-key") || strings.Contains(st.log.String(), "good-key") {
		t.Error("the key is on the page or in the log")
	}
	src := st.app.Router.TaskSources[len(st.app.Router.TaskSources)-1]
	if tasks, err := src.Tasks(context.Background(), "acme/app"); err != nil || len(tasks) != 2 {
		t.Fatalf("its tasks: %v %v", tasks, err)
	}
	page := st.page(t)
	has(t, trackerRow(t, page), "Connected. 2 open tasks, read ")
	has(t, page, "AcmeTrack</span>") // the fold's summary names it

	_, body = st.post(t, trackerPress(trackerRemoveAction), true)
	has(t, trackerRow(t, body), "AcmeTrack is disconnected and its key is deleted.", `aria-label="Connect AcmeTrack"`)
	if tasks, err := src.Tasks(context.Background(), "acme/app"); err != nil || len(tasks) != 0 {
		t.Errorf("after disconnecting: %v %v", tasks, err)
	}
}

// Another tab of Rules shows a connection made or ended at once, not the
// page kept from the minute before.
func TestConnectingATrackerShowsOnTheNextLoad(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	st.app.rulesFlights.keep = 0 // keep builds, as a server does
	has(t, trackerRow(t, st.page(t)), `aria-label="Connect AcmeTrack"`)
	st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"), true)
	has(t, trackerRow(t, st.page(t)), "Connected. 2 open tasks, read ")
	st.post(t, trackerPress(trackerRemoveAction), true)
	has(t, trackerRow(t, st.page(t)), `aria-label="Connect AcmeTrack"`)
}

// A press that can't work says why, keeps what was typed, and saves nothing
// it shouldn't.
func TestConnectATrackerThatFails(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	db := st.app.Connections.(*fakeConnections)
	saved := func() int { db.mu.Lock(); defer db.mu.Unlock(); return len(db.rows) }

	_, body := st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB"), true)
	has(t, trackerRow(t, body), "Nothing was saved: fill in API key too.", `value="WEB"`, "<details open>")
	_, body = st.post(t, trackerPress(trackerConnectAction, "secret:api_key", "good-key"), true)
	has(t, trackerRow(t, body), "Nothing was saved: fill in Team too.")
	_, body = st.post(t, trackerPress(trackerConnectAction, "option:team", "bad team", "secret:api_key", "good-key"), true)
	has(t, trackerRow(t, body), "Nothing was saved: ", "a team has no spaces", `value="bad team"`)
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return true, nil }
	_, body = st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"), true)
	has(t, trackerRow(t, body), "acme/app is public, so Mergepace doesn't hand out its AcmeTrack tasks")
	if n := saved(); n != 0 {
		t.Fatalf("%d connections saved by presses that failed", n)
	}

	// A wrong key: saved, said at once, and said again on the page after a
	// read, while the other sources go on.
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return false, nil }
	_, body = st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "bad"), true)
	has(t, trackerRow(t, body), "Saved, but its tasks can't be read: AcmeTrack refused the key. Correct it here and save again.")
	src := st.app.Router.TaskSources[len(st.app.Router.TaskSources)-1]
	if _, err := src.Tasks(context.Background(), "acme/app"); err == nil {
		t.Fatal("a refused key read tasks")
	}
	has(t, trackerRow(t, st.page(t)), "Its tasks wait since ", "AcmeTrack refused the key. Tasks from other places go on.")
	// Only the key has to be pasted again.
	_, body = st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"), true)
	has(t, trackerRow(t, body), "Saved. Read 2 open tasks from AcmeTrack.")
}

// Someone who isn't an admin sees the row without the form, and a press of
// theirs saves nothing.
func TestTrackersAreTheAdmins(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	st.setAccess("write")
	row := trackerRow(t, st.page(t))
	if has(t, row, "Not connected."); strings.Contains(row, "<form") {
		t.Errorf("a form for someone who can't change it:\n%s", row)
	}
	code, _ := st.post(t, trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"), false)
	if code != http.StatusForbidden || len(st.app.Connections.(*fakeConnections).rows) != 0 {
		t.Errorf("a press by someone who isn't an admin: %d", code)
	}
}

// The same on Work: the tracker's form is in the panel of its button over the
// board, a press answers in the panel, and the button then names it.
func TestConnectATrackerInItsPanel(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	hx := func(method, path string, form url.Values) string {
		t.Helper()
		code, _, body := panelHX(t, st.c, st.srv.URL, method, path, form)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d\n%s", method, path, code, body)
		}
		return body
	}
	panel := hx(http.MethodGet, "/r/acme/app/panel/trackers", nil)
	has(t, panel, `data-panel="trackers"`, `aria-label="Connect AcmeTrack"`, `name="option:team"`, `name="secret:api_key"`, `hx-target="#panel"`, "Mergepace's own list", "Your own tool")
	body := hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "bad-key"))
	has(t, trackerRow(t, body), `class="error" role="alert"`, "Disconnect")
	body = hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"))
	has(t, body, `<div id="panel" class="mp-panel" data-panel="trackers"`, `id="feature-trackers" hx-swap-oob="true"`, `<span class="mp-feature-value">AcmeTrack</span>`)
	has(t, trackerRow(t, body), "Saved. Read 2 open tasks from AcmeTrack.", "Disconnect")
	if strings.Contains(body, "good-key") || strings.Contains(st.log.String(), "good-key") {
		t.Error("the key is on the page or in the log")
	}
	_, page := get(t, st.c, st.srv.URL+"/r/acme/app/tasks")
	has(t, page, `<span class="mp-feature-value">AcmeTrack</span>`)
	// Trackers feed private repositories only, from the panel too.
	settleBackground(t, st.app) // nothing the page started still reads RepoPublic
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return true, nil }
	hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(trackerRemoveAction))
	body = hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(trackerConnectAction, "option:team", "WEB", "secret:api_key", "good-key"))
	has(t, trackerRow(t, body), "Nothing was saved.", "public", `aria-label="Connect AcmeTrack"`)
}

// Your own tool's switch, its secret (shown once) and its test are in its
// panel; only admins change it.
func TestWebhookInItsPanel(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	post := func(kv ...string) string {
		t.Helper()
		form := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			form.Set(kv[i], kv[i+1])
		}
		_, _, body := panelHX(t, st.c, st.srv.URL, http.MethodPost, "/r/acme/app/settings/merge", form)
		return body
	}
	_, _, panel := panelHX(t, st.c, st.srv.URL, http.MethodGet, "/r/acme/app/panel/webhook", nil)
	has(t, panel, `data-panel="webhook"`, `aria-checked="false" aria-label="Webhook"`)
	version := regexp.MustCompile(`name="source" value="hook"><input type="hidden" name="v" value="([^"]*)"`).FindStringSubmatch(panel)
	if version == nil {
		t.Fatalf("no switch:\n%s", panel)
	}
	on := post("action", sourcesAction, "source", "hook", "v", version[1], "to", "on")
	has(t, on, `data-panel="webhook"`, "shown once", `id="task-hook-secret"`, "/api/v1/tasks/hook/acme/app", `aria-checked="true"`)
	if _, _, again := panelHX(t, st.c, st.srv.URL, http.MethodGet, "/r/acme/app/panel/webhook", nil); strings.Contains(again, `id="task-hook-secret"`) {
		t.Error("the secret is shown twice")
	}
	ask := post("action", secretAction)
	has(t, ask, `id="rotate-ask"`, `hx-get="/r/acme/app/panel/webhook"`)
	has(t, post("action", sourcesTestAction), "No request has arrived yet.")
	st.h.mu.Lock()
	st.h.octo = "write"
	st.h.mu.Unlock()
	forgetPerms(st.app)
	has(t, post("action", secretAction, "confirm", "yes"), msgSourcesNotAdmin)
	if _, _, panel := panelHX(t, st.c, st.srv.URL, http.MethodGet, "/r/acme/app/panel/webhook", nil); strings.Contains(panel, `role="switch"`) || strings.Contains(panel, "sources_key") {
		t.Error("someone who isn't an admin gets the switch or the secret's button")
	}
}

// A task is moved to the top, and taken off again, in the panel under Order.
func TestTasksMovedToTheTop(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	has(t, p.open("z_first"), "tasks go in the usual order", `name="ref"`, `action="/r/acme/app/settings"`)
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/settings", panelForm(p.open("z_first")))
	has(t, body, `data-panel="z_first"`, `role="alert"`, "Nothing was saved")
	form := panelForm(p.open("z_first"))
	form.Set("ref", "12")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/settings", form)
	has(t, body, `data-panel="z_first"`, "#12 is handed out first until", "Stop handing out #12 first")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/settings", url.Values{"action": {firstRemove}, "ref": {"#12"}})
	has(t, body, "#12 is no longer handed out first.")
	p.setPerm("write")
	form.Set("ref", "13")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/settings", form)
	has(t, body, `data-panel="z_first"`, "Only the repository's admins")
	if len(p.app.Settings.For("acme/app").First) != 0 {
		t.Error("someone who isn't an admin moved a task to the top")
	}
}

// Errors from your app holds the tool that sends them, read behind the panel.
func TestErrorToolIsInItsPanel(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	has(t, p.open("errors"), `id="error-tool"`, `hx-get="/r/acme/app/error-tool"`, `name="app_errors.act"`)
}
