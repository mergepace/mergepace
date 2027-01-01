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
// key isn't "good-key", which sees the team WEB and no other.
type madeUpTracker struct {
	refs []string
	team string
}

func (m *madeUpTracker) Place(context.Context) (string, error) {
	if m.team != "WEB" {
		return "", errors.New("this key can't see an AcmeTrack team with the key " + m.team + ". " + taskhelp.CanSee("team", webTeam))
	}
	return webTeam[0].String(), nil
}

var webTeam = []taskhelp.Place{{Key: "WEB", Name: "Website"}}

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
			}}, {Key: "label", Label: "Label", Kind: integration.OptionText, Default: "agent-ready"}},
			Secrets: []integration.SecretSpec{{Key: "api_key", Label: "API key", Page: "https://acmetrack.example/keys"}}},
		Place: "team", Label: "label",
		Places: func(_ context.Context, _, secrets map[string]string, _ *integration.Client) ([]taskhelp.Place, error) {
			if secrets["api_key"] != "good-key" {
				return nil, errors.New("AcmeTrack refused the key.")
			}
			return webTeam, nil
		},
		Ref: taskhelp.MustPattern(`ACME-[0-9]+`), Examples: []string{"ACME-1"},
		New: func(opts, secrets map[string]string, _ *integration.Client) (route.TaskSource, error) {
			if secrets["api_key"] != "good-key" {
				return nil, errors.New("AcmeTrack refused the key.")
			}
			return &madeUpTracker{refs: m.refs, team: opts["team"]}, nil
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

// The tracker's form is in the panel of its button over the board. It asks for
// the key first, tries what was typed, and saves it only when its tasks can be
// read; a press that can't answers over the button and leaves the form alone.
func TestConnectATrackerInItsPanel(t *testing.T) {
	t.Parallel()
	st, _ := trackerSite(t)
	var said http.Header
	hx := func(method, path string, form url.Values) string {
		t.Helper()
		code, hd, body := panelHX(t, st.c, st.srv.URL, method, path, form)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d\n%s", method, path, code, body)
		}
		said = hd
		return body
	}
	press := func(action, team, key string) string {
		t.Helper()
		return hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(action, "option:team", team, "secret:api_key", key))
	}
	refused := func(team, key, why string) {
		t.Helper()
		body := press(trackerConnectAction, team, key)
		has(t, html.UnescapeString(body), `class="error" role="alert" tabindex="-1" data-focus>Nothing was saved. `+why)
		if said.Get("HX-Retarget") != "#said-acmetrack" || said.Get("HX-Reswap") != "innerHTML" || strings.Contains(body, "<form") {
			t.Errorf("it draws more than what went wrong: %v\n%s", said, body)
		}
	}
	panel := hx(http.MethodGet, "/r/acme/app/panel/trackers", nil)
	has(t, panel, `data-panel="trackers"`, `aria-label="Connect AcmeTrack"`, `name="option:team"`, `name="secret:api_key"`, `hx-target="#panel"`, "Mergepace's own list", "Your own tool")
	has(t, trackerRow(t, panel), `href="https://acmetrack.example/keys"`, "Make one at acmetrack.example", `id="said-acmetrack"`)
	if k, o := strings.Index(panel, `name="secret:api_key"`), strings.Index(panel, `name="option:team"`); k > o {
		t.Error("the team is asked for before the key")
	}
	seedCards(st.app, liveData{Repo: "acme/app", Waiting: 7})
	refused("WEB", "bad-key", "AcmeTrack refused the key.")
	settleBackground(t, st.app)
	if got := cardsOf(st.app, "acme/app").Waiting; got != 7 {
		t.Errorf("a press that saved nothing has the board read again: %d waiting", got)
	}
	refused("OPS", "good-key", "This key can't see an AcmeTrack team with the key OPS. Teams it can see: WEB.")
	const unseen, found = "This key can't see an AcmeTrack team with the key OPS.", "2 open tasks in Website (WEB) have the label agent-ready."
	for _, x := range []struct{ team, key, want, not string }{
		{"", "", "", "<"},
		{"", "bad-key", `<span class="error">AcmeTrack refused the key.</span>`, "<select"},
		{"", "good-key", `<option value="WEB">Website (WEB)</option>`, `class="error"`},
		{"", "good-key", "Pick the team.", ""},
		{"web", "good-key", `<option value="WEB" selected>`, "Pick one"},
		{"OPS", "good-key", `<option value="OPS" selected>OPS (this key can't see it)</option>`, ""},
		{"OPS", "good-key", unseen, ""},
		{"WEB", "good-key", found, `class="error"`},
	} {
		got := html.UnescapeString(press(trackerLookAction, x.team, x.key))
		if !strings.Contains(got, x.want) || x.not != "" && strings.Contains(got, x.not) {
			t.Errorf("look %+v: %s", x, got)
		}
	}
	_, page := get(t, st.c, st.srv.URL+"/r/acme/app/tasks")
	has(t, page, `Other task tools`, `<span class="mp-feature-value">None</span>`)
	body := press(trackerConnectAction, "WEB", "good-key")
	has(t, body, `<div id="panel" class="mp-panel" data-panel="trackers"`, `id="feature-trackers" hx-swap-oob="true"`, `<span class="mp-feature-value">1 connected</span>`)
	has(t, trackerRow(t, body), `data-focus>Saved. `+found, "Disconnect")
	if strings.Contains(trackerRow(t, body), "Connected.") {
		t.Error("the row says how it is doing twice")
	}
	if strings.Contains(body, "good-key") || strings.Contains(st.log.String(), "good-key") {
		t.Error("the key is on the page or in the log")
	}
	_, page = get(t, st.c, st.srv.URL+"/r/acme/app/tasks")
	has(t, page, `<span class="mp-feature-value">1 connected</span>`)
	// What doesn't work never takes the place of what does.
	refused("OPS", "", unseen)
	has(t, trackerRow(t, hx(http.MethodGet, "/r/acme/app/panel/trackers", nil)), "Connected. 2 open tasks", `name="option:team" value="WEB"`)
	// Without script the page comes back with what was typed, and still says
	// that there is a key.
	_, page = postPage(t, st.c, st.srv.URL, "/r/acme/app/settings/merge", trackerPress(trackerConnectAction, "option:team", "OPS"))
	has(t, trackerRow(t, page), "<details open>", unseen, `value="OPS"`, "Paste a new one to replace it", "Saved by ")
	// Trackers feed private repositories only, from the panel too.
	settleBackground(t, st.app) // nothing the page started still reads RepoPublic
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return true, nil }
	hx(http.MethodPost, "/r/acme/app/settings/merge", trackerPress(trackerRemoveAction))
	refused("WEB", "good-key", "acme/app is public")
	has(t, press(trackerLookAction, "WEB", "good-key"), `class="error"`, "acme/app is public")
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
