package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// Through the API, a paused agent (and each run of it, by start ID) gets
// no task from next_task and can't claim one, but renews and releases the
// claim it holds; other agents go on; a resume ends it.
func TestAgentPauseAPI(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	api := strings.TrimSuffix(u, "/launchers")
	key := agentToken(t, app, "acme/app")

	code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b1","task":"fix-a","paths":["a.go"]}`)
	var claimed route.Result
	decodeJSON(t, body, &claimed)
	if code != http.StatusOK || claimed.Lease == nil {
		t.Fatalf("claim before pausing: %d %s", code, body)
	}
	if err := app.setAgentPause("acme/app", "B1", "octo", true); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"b1", "b1-s-7f3c01a9b2"} {
		for _, path := range []string{"/next", "/claim"} {
			code, body := call(t, "POST", api+path, key, `{"repo":"acme/app","agent":"`+agent+`","task":"fix-b","paths":["b.go"]}`)
			if code != http.StatusOK || !strings.Contains(body, `"status": "wait"`) || !strings.Contains(body, `"why": "`+WhyAgentPaused+`"`) ||
				!strings.Contains(body, agentPausedMsg) || strings.Contains(body, `"task"`) {
				t.Fatalf("%s for paused %s: %d %s", path, agent, code, body)
			}
		}
	}
	// Another agent on its own key goes on.
	if code, body := call(t, "POST", api+"/next", agentToken(t, app, "acme/app"), `{"repo":"acme/app","agent":"b2"}`); code != http.StatusOK || strings.Contains(body, WhyAgentPaused) {
		t.Fatalf("another agent: %d %s", code, body)
	}
	// What it holds, it can still keep and give back.
	if code, body := call(t, "POST", api+"/renew", key, `{"lease_id":"`+claimed.Lease.ID+`"}`); code != http.StatusOK {
		t.Fatalf("renew while paused: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/release", key, `{"lease_id":"`+claimed.Lease.ID+`"}`); code != http.StatusOK {
		t.Fatalf("release while paused: %d %s", code, body)
	}
	// Pausing again changes nothing; resuming ends it.
	if err := app.setAgentPause("acme/app", "b1-s-1111", "hubot", true); err != nil {
		t.Fatal(err)
	}
	if p := app.Settings.For("acme/app").PausedAgents; len(p) != 1 || p[0].Name != "b1" || p[0].By != "octo" {
		t.Fatalf("paused agents %+v", p)
	}
	if err := app.setAgentPause("acme/app", "b1-s-2222", "hubot", false); err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b1","task":"fix-b","paths":["b.go"]}`); code != http.StatusOK || strings.Contains(body, WhyAgentPaused) || !strings.Contains(body, `"assigned"`) {
		t.Fatalf("claim after resuming: %d %s", code, body)
	}
	if err := app.setAgentPause("acme/app", "b1", "hubot", false); err != nil {
		t.Fatal(err)
	}
	evs := agentPauseEvents(app)
	if len(evs) != 2 || evs[0].Kind != events.AgentPaused || evs[0].Agent != "octo" || evs[0].Detail != "b1" ||
		evs[1].Kind != events.AgentResumed || evs[1].Agent != "hubot" || evs[1].Detail != "b1" {
		t.Fatalf("events %+v", evs)
	}
	if got := agentPauseText(evs[0]); got != "octo paused the agent b1: it gets no new tasks" {
		t.Fatalf("activity text %q", got)
	}
	if got := agentPauseText(evs[1]); got != "hubot resumed the agent b1: it gets new tasks again" {
		t.Fatalf("activity text %q", got)
	}
}

// Through the connector, the agent's name includes the login: pausing
// "octo/b1" holds octo's b1 and its runs, not another person's b1.
func TestAgentPauseConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Settings = &settings.Store{Base: app.Config}
	if err := app.setAgentPause("acme/app", "octo/b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	as := func(login string, id int64) context.Context {
		return context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: login, ID: id})
	}
	for _, c := range []struct{ tool, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b1"}`},
		{"next_task", `{"repo":"acme/app","agent":"b1-s-00000000b1"}`},
		{"claim_task", `{"repo":"acme/app","agent":"b1","task":"fix-a","paths":["a.go"]}`},
	} {
		out, err := tools[c.tool].Call(as("octo", 1), json.RawMessage(c.args))
		if err != nil {
			t.Fatalf("%s %s: %v", c.tool, c.args, err)
		}
		if res := out.(withRepo); res.Why != WhyAgentPaused || res.Reason != agentPausedMsg || res.Task != nil || res.Lease != nil {
			t.Fatalf("%s %s: %+v", c.tool, c.args, res)
		}
	}
	out, err := tools["next_task"].Call(as("octo", 1), json.RawMessage(`{"repo":"acme/app","agent":"b2"}`))
	var ue *mcp.UserError
	if err != nil && !errors.As(err, &ue) {
		t.Fatal(err)
	}
	if res, ok := out.(withRepo); ok && res.Why == WhyAgentPaused {
		t.Fatalf("another agent is held: %+v", res)
	}
}

// The Agents page's Pause and Resume: write access (asked fresh), from the
// page only; read-only people get 403 and nothing changes.
func TestAgentPausePages(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(path, origin, bearer string, v url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	paused := func() []settings.AgentPause { return app.Settings.For("acme/app").PausedAgents }
	agent := url.Values{"agent": {"octo/builder-a-s-7f3c"}}

	set("read")
	if code, _ := post("pause", srv.URL, "", agent); code != http.StatusForbidden || len(paused()) != 0 {
		t.Fatalf("read access paused: %d %+v", code, paused())
	}
	set("write")
	if code, _ := post("pause", srv.URL, "tok", agent); code != http.StatusForbidden || len(paused()) != 0 {
		t.Fatalf("a key on the page address: %d", code)
	}
	if code, _ := post("pause", "https://evil.example", "", agent); code != http.StatusForbidden || len(paused()) != 0 {
		t.Fatalf("another site: %d", code)
	}
	if code, _ := post("pause", srv.URL, "", url.Values{"agent": {" "}}); code != http.StatusUnprocessableEntity || len(paused()) != 0 {
		t.Fatalf("no agent: %d", code)
	}
	code, loc := post("pause", srv.URL, "", agent)
	if p := paused(); code != http.StatusSeeOther || loc != "/r/acme/app/agents" || len(p) != 1 || p[0].Name != "octo/builder-a" || p[0].By != "octo" {
		t.Fatalf("write access pausing: %d %q %+v", code, loc, p)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "octo/builder-a-s-0000aaaa"); !held || res.Why != WhyAgentPaused {
		t.Fatalf("a run of the paused agent: %+v", res)
	}
	set("read")
	if code, _ := post("resume", srv.URL, "", url.Values{"agent": {"octo/builder-a"}}); code != http.StatusForbidden || len(paused()) != 1 {
		t.Fatalf("read access resumed: %d", code)
	}
	set("write")
	if code, loc := post("resume", srv.URL, "", url.Values{"agent": {"octo/builder-a"}}); code != http.StatusSeeOther || loc != "/r/acme/app/agents" || len(paused()) != 0 {
		t.Fatalf("write access resuming: %d %q %+v", code, loc, paused())
	}
	if evs := agentPauseEvents(app); len(evs) != 2 || evs[0].Agent != "octo" || evs[1].Kind != events.AgentResumed {
		t.Fatalf("events %+v", evs)
	}
	// Kept longer, for the audit log (trust design, section 6).
	kept := 0
	for _, e := range app.Events.KeptLonger("acme/app") {
		if e.Kind == events.AgentPaused || e.Kind == events.AgentResumed {
			kept++
		}
	}
	if kept != 2 {
		t.Fatalf("%d agent pause events kept longer, want 2", kept)
	}
}

// The events name the pause as saved, not the posted text: pausing
// octo/fix-s-cafe-s-1234 saves octo/fix-s-cafe, and resuming that listed
// name records octo/fix-s-cafe, never octo/fix (which stays paused).
func TestAgentPauseEventNamesSavedPause(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	for _, a := range []string{"octo/fix", "octo/fix-s-cafe-s-1234"} {
		if err := app.setAgentPause("acme/app", a, "octo", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.setAgentPause("acme/app", "octo/fix-s-cafe", "octo", false); err != nil {
		t.Fatal(err)
	}
	evs := agentPauseEvents(app)
	if len(evs) != 3 || evs[0].Detail != "octo/fix" || evs[1].Detail != "octo/fix-s-cafe" ||
		evs[2].Kind != events.AgentResumed || evs[2].Detail != "octo/fix-s-cafe" {
		t.Fatalf("events %+v", evs)
	}
	if p := app.Settings.For("acme/app").PausedAgents; len(p) != 1 || p[0].Name != "octo/fix" {
		t.Fatalf("paused %+v", p)
	}
}

// At most settings.MaxPausedAgents agents are paused in one repository:
// one more is refused in words, and nothing changes.
func TestAgentPauseBound(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	_, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		for i := range settings.MaxPausedAgents {
			if _, err := st.PauseAgent("b"+strconv.Itoa(i), "octo", app.Now()); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	err = app.setAgentPause("acme/app", "one-more", "octo", true)
	var pe *pauseErr
	if !errors.As(err, &pe) || pe.code != http.StatusUnprocessableEntity || !strings.Contains(pe.msg, "Resume one") {
		t.Fatalf("one more: %v", err)
	}
	if n := len(app.Settings.For("acme/app").PausedAgents); n != settings.MaxPausedAgents {
		t.Fatalf("%d paused", n)
	}
	if len(agentPauseEvents(app)) != 0 {
		t.Fatal("an event for a refused pause")
	}
}

// Everything paused, or settings that can't be read, hold an agent before
// its own pause is looked at.
func TestAgentPauseAfterPauseEverything(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "b1"); !held || res.Why != WhyPaused {
		t.Fatalf("paused everything: %+v", res)
	}
}

// Settings that can't be read hold every agent, paused or not, in
// handoutHeldBy's words (fail closed): while they load, and while the
// repository's ID can't be checked.
func TestAgentPauseUnreadableHoldsEveryone(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if err := app.setAgentPause("acme/app", "octo/paused", "octo", true); err != nil {
		t.Fatal(err)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "octo/paused-s-1234"); !held || res.Why != WhyAgentPaused {
		t.Fatalf("paused agent: %+v", res)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "octo/free"); held {
		t.Fatalf("agent not paused held: %+v", res)
	}

	app.SettingsReady = func() bool { return false }
	for _, a := range []string{"octo/paused", "octo/free"} {
		if res, held := app.handoutHeldBy(context.Background(), "acme/app", a); !held || res.Status != route.Wait || res.Reason != pauseLoading {
			t.Fatalf("%s while settings load: %+v", a, res)
		}
	}
	app.SettingsReady = nil

	h := &repoIDHost{}
	withRepoIDs(app, h)
	st := app.Settings.For("acme/app")
	st.Host, st.RepoID = app.GitHub.Host(), "42"
	saveWithID(t, app, h, st)
	for _, a := range []string{"octo/paused", "octo/free"} {
		res, held := app.handoutHeldBy(context.Background(), "acme/app", a)
		if !held || res.Status != route.Wait || res.Why != "" || !strings.HasPrefix(res.Reason, settings.ErrRepoIDUnknown.Error()) ||
			!strings.HasSuffix(res.Reason, "ask again in a few minutes.") {
			t.Fatalf("%s while the ID can't be checked: %+v", a, res)
		}
	}
}

// A removed connection is named by every role it starts, not its first.
func TestConnRolesAnd(t *testing.T) {
	t.Parallel()
	for want, l := range map[string]launcher.Launcher{
		"builder":                       {Role: launcher.RoleBuilder},
		"builder and reviewer":          {Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}},
		"builder, reviewer and planner": {Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner}},
	} {
		if got := connRolesAnd(l); got != want {
			t.Errorf("connRolesAnd = %q, want %q", got, want)
		}
	}
	if got := launcherRemovedNotice("builder and reviewer"); !strings.Contains(got, "builder and reviewer agents") {
		t.Errorf("notice = %q", got)
	}
}
