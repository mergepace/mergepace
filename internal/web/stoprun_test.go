package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// stopLaunchers is fakeLaunchers that saves and reads "Stop this run"
// (StartStopper), as the store does: the first stop stays, and the run
// counts as ended. unread makes every read of a stop fail.
type stopLaunchers struct {
	*startsDB
	smu     sync.Mutex
	stopped map[string]string // repo and start ID (lower case) → who
	unread  bool
	// lateStop is a start (repo and ID, as callInKey) a person stops right
	// after the next read of whether it was stopped: a call passes its
	// check and the stop is saved before its claim is.
	lateStop string
}

var _ StartStopper = (*stopLaunchers)(nil)

func (f *stopLaunchers) StopStart(_ context.Context, repo, startID string, at time.Time, by string, _ int64) (store.StartStop, bool, error) {
	f.mu.Lock()
	var found *launcher.Start
	for i, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && strings.EqualFold(s.ID, startID) {
			found = &f.starts[i]
		}
	}
	if found != nil && found.Ended.IsZero() {
		found.Ended = at
	}
	f.mu.Unlock()
	if found == nil {
		return store.StartStop{}, false, nil
	}
	f.smu.Lock()
	defer f.smu.Unlock()
	k := callInKey(repo, strings.ToLower(startID))
	_, was := f.stopped[k]
	if !was {
		if f.stopped == nil {
			f.stopped = map[string]string{}
		}
		f.stopped[k] = by
	}
	return store.StartStop{LauncherID: found.LauncherID, RunID: "run-" + found.ID, First: !was}, true, nil
}

func (f *stopLaunchers) StartStopped(_ context.Context, repo, startID string) (bool, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.unread {
		return false, errors.New("database down")
	}
	defer f.stopLate()
	_, ok := f.stopped[callInKey(repo, strings.ToLower(startID))]
	return ok, nil
}

func (f *stopLaunchers) StartStoppedAnywhere(_ context.Context, startID string) (bool, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.unread {
		return false, errors.New("database down")
	}
	defer f.stopLate()
	for k := range f.stopped {
		if strings.HasSuffix(k, callInKey("", strings.ToLower(startID))) {
			return true, nil
		}
	}
	return false, nil
}

func (f *stopLaunchers) StartStoppedRepos(_ context.Context, startID string, most int) ([]string, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.unread {
		return nil, errors.New("database down")
	}
	defer f.stopLate()
	var repos []string
	for k := range f.stopped {
		if repo, ok := strings.CutSuffix(k, callInKey("", strings.ToLower(startID))); ok {
			repos = append(repos, repo)
		}
	}
	slices.Sort(repos)
	if len(repos) > most {
		repos = repos[:most]
	}
	return repos, nil
}

// stopLate saves lateStop's stop, once, after a read (f.smu held).
func (f *stopLaunchers) stopLate() {
	if f.lateStop == "" {
		return
	}
	if f.stopped == nil {
		f.stopped = map[string]string{}
	}
	f.stopped[f.lateStop] = "octo"
	f.lateStop = ""
}

func (f *stopLaunchers) setUnread(v bool) {
	f.smu.Lock()
	f.unread = v
	f.smu.Unlock()
}

// stopKind is a launcher kind whose platform has a stop (launcher.Stopper).
type stopKind struct {
	launcher.Fake
	mu    sync.Mutex
	calls []string // "secret start run" per Stop
	// block, when set, holds each Stop until it is closed: a platform
	// that doesn't answer.
	block chan struct{}
}

func (k *stopKind) Stop(_ context.Context, _ launcher.Launcher, secret, startID, runID string) error {
	if k.block != nil {
		<-k.block
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, secret+" "+startID+" "+runID)
	return nil
}

func (k *stopKind) stops() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.calls...)
}

// stopEvents is acme/app's run_stopped events.
func stopEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.KeptLonger("acme/app") {
		if e.Kind == events.RunStopped {
			out = append(out, e)
		}
	}
	return out
}

// stopServer is launcherServer with stopLaunchers, a launcher of a kind
// with a stop and one of a kind without, and a start through each.
func stopServer(t *testing.T) (*Server, string, *stopLaunchers, *stopKind) {
	t.Helper()
	app, u, db := launcherServer(t)
	kind := &stopKind{Fake: launcher.Fake{KindName: "stoppable", Pasted: true}}
	app.Launch.Kinds.Register(kind)
	now := app.Now()
	db.saved["l-stop"] = launcher.Launcher{ID: "l-stop", Repo: "acme/app", Kind: "stoppable", Role: launcher.RoleBuilder,
		URL: "https://agents.example/stop", Sealed: app.Launch.Sealer.Seal("l-stop", "tok-secret"), Created: now}
	db.saved["l-made"] = launcher.Launcher{ID: "l-made", Repo: "acme/app", Kind: "made", Role: launcher.RoleBuilder,
		URL: "https://agents.example/made", Sealed: app.Launch.Sealer.Seal("l-made", "whsec"), Created: now}
	for _, s := range []launcher.Start{
		{ID: "s-00000000a1", LauncherID: "l-stop"},
		{ID: "s-00000000a2", LauncherID: "l-made"},
		{ID: "s-00000000c1", LauncherID: "l-made"},
	} {
		s.Repo, s.Role, s.Rule, s.At, s.Result = "acme/app", launcher.RoleBuilder, "new_work", now.Add(-10*time.Minute), launcher.ResultSent
		db.starts = append(db.starts, s)
	}
	sdb := &stopLaunchers{startsDB: &startsDB{fakeLaunchers: db, bound: map[string]string{}}}
	app.Launch.Store = sdb
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	return app, strings.TrimSuffix(u, "/launchers"), sdb, kind
}

// "Stop this run" through the API: every later call under the run's agent
// name is refused with "stopped by a person", and so is its start key
// under any name; only its own claims are given back (not those of the
// same key, nor another run of the same agent); the launcher's own stop is
// called once; the stop is recorded once. A stop that can't be read
// refuses only calls that name a start.
func TestStopRunAPI(t *testing.T) {
	t.Parallel()

	app, api, db, kind := stopServer(t)
	key := agentToken(t, app, "acme/app")
	claim := func(agent, task, path string) *lease.Lease {
		t.Helper()
		code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"`+agent+`","task":"`+task+`","paths":["`+path+`"]}`)
		var res route.Result
		decodeJSON(t, body, &res)
		if code != http.StatusOK || res.Lease == nil {
			t.Fatalf("claim %s as %s: %d %s", task, agent, code, body)
		}
		return res.Lease
	}
	stoppedClaim := claim("b1-s-00000000a1", "fix-a", "a.go")
	claim("b1-s-00000000a2", "fix-b", "b.go") // another run of the same agent
	claim("b2", "fix-c", "c.go")              // another agent on the same key
	ci, _, _ := listed(t, app)(app.Tokens.MakeCIStart(agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}, "l-made", "s-00000000c1", agenttoken.RoleBuilder, "", time.Now()))
	if code, body := call(t, "GET", api+"/leases?repo=acme/app", ci, ""); code != http.StatusOK {
		t.Fatalf("start key before its stop: %d %s", code, body)
	}
	// The run's name in another repository a key reaches (the server's
	// shared key reaches every one) isn't refused as stopped before the
	// stop (the fake host doesn't serve acme/other, so it fails later).
	if code, body := call(t, "POST", api+"/next", sharedToken, `{"repo":"acme/other","agent":"b1-s-00000000a1"}`); code == http.StatusForbidden || strings.Contains(body, "Stopped") {
		t.Fatalf("another repository before the stop: %d %s", code, body)
	}

	if err := app.stopRun(context.Background(), "acme/app", "S-00000000A1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusForbidden || !strings.Contains(body, "Stopped by a person") {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	for _, path := range []string{"/next", "/claim"} {
		code, body := call(t, "POST", api+path, key, `{"repo":"acme/app","agent":"B1-S-00000000A1","task":"fix-d","paths":["d.go"]}`)
		refused(path, code, body)
	}
	// Its name is refused in every other repository too: the stop is of
	// the run, not of one repository.
	for _, path := range []string{"/next", "/claim"} {
		code, body := call(t, "POST", api+path, sharedToken, `{"repo":"acme/other","agent":"b1-s-00000000a1","task":"fix-e","paths":["e.go"]}`)
		refused("another repository "+path, code, body)
	}
	code, body := call(t, "POST", api+"/renew", key, `{"lease_id":"`+stoppedClaim.ID+`"}`)
	if code == http.StatusOK {
		t.Fatalf("renewed a stopped run's claim: %s", body)
	}
	code, body = call(t, "GET", api+"/status?repo=acme/app&agent=b1-s-00000000a1", key, "")
	refused("status", code, body)
	// Its usage reports too, by its agent name or by the start they name.
	for _, rep := range []usage.Report{{Repo: "acme/app", ReportID: "r-1", Agent: "b1-s-00000000a1"}, {Repo: "acme/app", ReportID: "r-2", StartID: "s-00000000a1"}} {
		if code, msg := app.takeUsage(context.Background(), rep, usageFrom{login: "octo"}, time.Now()); code != http.StatusForbidden || msg != msgRunStopped {
			t.Fatalf("usage report %+v: %d %s", rep, code, msg)
		}
	}
	// Only the stopped run's claim was given back.
	var tasks []string
	for _, l := range app.Router.Leases.Active("acme/app", time.Now()) {
		tasks = append(tasks, l.Agent+" "+l.Task)
	}
	if strings.Join(tasks, ",") != "b1-s-00000000a2 fix-b,b2 fix-c" && strings.Join(tasks, ",") != "b2 fix-c,b1-s-00000000a2 fix-b" {
		t.Fatalf("claims after the stop: %v", tasks)
	}
	// The other run and the other agent go on.
	for _, agent := range []string{"b1-s-00000000a2", "b2", "b1"} {
		if code, body := call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"`+agent+`"}`); code != http.StatusOK {
			t.Fatalf("%s after another run's stop: %d %s", agent, code, body)
		}
	}
	// The platform's stop, with the launcher's secret and the run ID; the
	// run no longer counts as running.
	settleBackground(t, app)
	if got := kind.stops(); len(got) != 1 || got[0] != "tok-secret s-00000000a1 run-s-00000000a1" {
		t.Fatalf("platform stops: %q", got)
	}
	if st := db.start("acme/app", "s-00000000a1"); st.Ended.IsZero() {
		t.Fatalf("the stopped start still runs: %+v", st)
	}
	evs := stopEvents(app)
	if len(evs) != 1 || evs[0].Agent != "octo" || evs[0].Detail != "s-00000000a1" || evs[0].Launcher != "l-stop" {
		t.Fatalf("events: %+v", evs)
	}
	if got := eventText(evs[0]); got != "octo stopped a run: s-00000000a1" {
		t.Fatalf("event text %q", got)
	}
	// Pressing it again records nothing more and stops nothing again.
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000a1", "hubot", 8); err != nil {
		t.Fatal(err)
	}
	settleBackground(t, app)
	if len(stopEvents(app)) != 1 || len(kind.stops()) != 1 || db.stopped[callInKey("acme/app", "s-00000000a1")] != "octo" {
		t.Fatalf("second press: %+v %q %v", stopEvents(app), kind.stops(), db.stopped)
	}

	// A start key of a stopped run is refused under any name; a launcher
	// without a stop of its own is fine.
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000c1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	code, body = call(t, "POST", api+"/next", ci, `{"repo":"acme/app","agent":"ci-b"}`)
	refused("start key", code, body)
	code, body = call(t, "GET", api+"/leases?repo=acme/app", ci, "")
	refused("start key's list", code, body)

	// An unknown run isn't stopped.
	var pe *pauseErr
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000ff", "octo", 7); !errors.As(err, &pe) || pe.code != http.StatusNotFound {
		t.Fatalf("unknown run: %v", err)
	}

	// A stop that can't be read refuses the calls of runs not known to be
	// stopped (fail closed), and only those.
	db.setUnread(true)
	code, body = call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"b1-s-00000000a2"}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, msgStopUnread) {
		t.Fatalf("unread stop: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"b2"}`); code != http.StatusOK {
		t.Fatalf("an agent with no start, stops unread: %d %s", code, body)
	}
	// A stop this copy made is still known.
	code, body = call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"b1-s-00000000a1"}`)
	refused("remembered stop", code, body)
}

// Through the connector, a stopped run's calls are refused too (start_info
// included); other names of the same person go on.
func TestStopRunConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000b1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})}
	app.Launch.Store = db
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if _, err := tools["next_task"].Call(ctx, json.RawMessage(`{"repo":"acme/app","agent":"b1-s-00000000b1"}`)); err != nil {
		var ue *mcp.UserError
		if !errors.As(err, &ue) || strings.Contains(ue.Msg, "Stopped") {
			t.Fatalf("before the stop: %v", err)
		}
	}
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000b1", "octo", 1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b1-s-00000000b1"}`},
		{"claim_task", `{"repo":"acme/app","agent":"b1-s-00000000b1","task":"fix-a","paths":["a.go"]}`},
		{"repo_status", `{"repo":"acme/app","agent":"b1-s-00000000b1"}`},
		{"can_merge", `{"repo":"acme/app","agent":"b1-s-00000000b1","pr":1}`},
	} {
		_, err := tools[c.tool].Call(ctx, json.RawMessage(c.args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) || ue.Msg != msgRunStopped {
			t.Fatalf("%s for the stopped run: %v", c.tool, err)
		}
	}
	// The run's name is refused in every repository the session reaches,
	// not only the one it was stopped in; another name there goes on.
	if err := app.mcpStopped(ctx, "acme/other", "octo/b1-s-00000000b1"); err == nil || err.Error() != msgRunStopped {
		t.Fatalf("the stopped run in another repository: %v", err)
	}
	if err := app.mcpStopped(ctx, "acme/other", "octo/b1"); err != nil {
		t.Fatalf("another name in another repository: %v", err)
	}
	// start_info and mark_follow_ups find the start through lookupStart.
	mine := func(launcher.Start) (bool, error) { return true, nil }
	if _, err := app.lookupStart(ctx, "acme/app", "s-00000000b1", mine); err == nil || err.Error() != msgRunStopped {
		t.Fatalf("start_info for the stopped run: %v", err)
	}
	_, err := tools["next_task"].Call(ctx, json.RawMessage(`{"repo":"acme/app","agent":"b1"}`))
	var ue *mcp.UserError
	if err != nil && (!errors.As(err, &ue) || ue.Msg == msgRunStopped) {
		t.Fatalf("another name: %v", err)
	}
}

// A connector session is told only of a stop in a repository its account
// reaches (#4282): a start stopped in a repository it can't reach answers
// like one never stopped, read or remembered; one it can't tell it reaches
// refuses the call as one whose stop can't be read (fail closed).
func TestStopRunConnectorUnreachedRepoCantTell(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	// other/secret: the app isn't installed there, so octo can't reach it.
	db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000c1", Repo: "other/secret", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})}
	app.Launch.Store = db
	if err := app.stopRun(context.Background(), "other/secret", "s-00000000c1", "hubot", 2); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})

	// Its access to other/secret can't be read yet: refused, as a stop
	// that can't be read is, never as stopped and never let through.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := app.mcpStopped(cancelled, "acme/app", "octo/b1-s-00000000c1"); err == nil || err.Error() != msgStopUnread {
		t.Fatalf("access to the stopped run's repository unread: %v", err)
	}

	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	answer := func(tool, args string) string {
		t.Helper()
		got, err := tools[tool].Call(ctx, json.RawMessage(args))
		b, _ := json.Marshal(got)
		text := string(b)
		if err != nil {
			text = "error: " + err.Error()
		}
		return strings.ReplaceAll(text, "s-00000000c1", "s-00000000c2")
	}
	for _, memo := range []string{"remembered", "read"} {
		if memo == "read" {
			app.per.stopped.clear() // as on another server copy
		}
		if err := app.mcpStopped(ctx, "acme/app", "octo/b1-s-00000000c1"); err != nil {
			t.Fatalf("%s: a start stopped in a repository the session can't reach: %v", memo, err)
		}
		for _, c := range []struct{ tool, args string }{
			{"repo_status", `{"repo":"acme/app","agent":"b1-s-00000000%s"}`},
			{"can_merge", `{"repo":"acme/app","agent":"b1-s-00000000%s","pr":1}`},
		} {
			stopped, never := answer(c.tool, fmt.Sprintf(c.args, "c1")), answer(c.tool, fmt.Sprintf(c.args, "c2"))
			if stopped != never || strings.Contains(stopped, "Stopped by a person") {
				t.Fatalf("%s: %s: stopped where it can't reach: %s; never stopped: %s", memo, c.tool, stopped, never)
			}
		}
	}

	// The same start stopped in a repository it reaches too is refused.
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now(), Result: launcher.ResultSent})
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000c1", "octo", 1); err != nil {
		t.Fatal(err)
	}
	app.per.stopped.clear()
	if err := app.mcpStopped(ctx, "acme/other", "octo/b1-s-00000000c1"); err == nil || err.Error() != msgRunStopped {
		t.Fatalf("stopped in a repository it reaches, called in another: %v", err)
	}

	// More stopped repositories than are read: refused as unread.
	db.smu.Lock()
	for i := range stoppedReposMax + 1 {
		db.stopped[callInKey(fmt.Sprintf("zz/r%02d", i), "s-00000000c3")] = "hubot"
	}
	db.smu.Unlock()
	if err := app.mcpStopped(ctx, "acme/app", "octo/b1-s-00000000c3"); err == nil || err.Error() != msgStopUnread {
		t.Fatalf("too many stopped repositories: %v", err)
	}
}

// The Agents page's "Stop this run": write access (asked fresh), from the
// page only; read-only people get 403 and nothing is stopped.
func TestStopRunPage(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})}
	app.Launch.Store = db
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(origin, bearer, start string) (int, string) {
		t.Helper()
		v := url.Values{"start": {start}}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/stop-run", strings.NewReader(v.Encode()))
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
	stopped := func() bool {
		ok, _ := db.StartStopped(context.Background(), "acme/app", "s-00000000d1")
		return ok
	}

	set("read")
	if code, _ := post(srv.URL, "", "s-00000000d1"); code != http.StatusForbidden || stopped() {
		t.Fatalf("read access stopped: %d", code)
	}
	set("write")
	if code, _ := post(srv.URL, "tok", "s-00000000d1"); code != http.StatusForbidden || stopped() {
		t.Fatalf("a key on the page address: %d", code)
	}
	if code, _ := post("https://evil.example", "", "s-00000000d1"); code != http.StatusForbidden || stopped() {
		t.Fatalf("another site: %d", code)
	}
	if code, _ := post(srv.URL, "", "builder-a"); code != http.StatusUnprocessableEntity || stopped() {
		t.Fatalf("no start ID: %d", code)
	}
	if code, _ := post(srv.URL, "", "s-00000000ee"); code != http.StatusNotFound || stopped() {
		t.Fatalf("unknown run: %d", code)
	}
	code, loc := post(srv.URL, "", "s-00000000d1")
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?stopped=1" || !stopped() || db.stopped[callInKey("acme/app", "s-00000000d1")] != "octo" {
		t.Fatalf("write access stopping: %d %q %v", code, loc, db.stopped)
	}
	if evs := stopEvents(app); len(evs) != 1 || evs[0].Agent != "octo" {
		t.Fatalf("events: %+v", evs)
	}
}

// Without a store that keeps stops, nothing is stopped and no call is
// refused as stopped.
func TestStopRunNoStore(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var pe *pauseErr
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000a1", "octo", 7); !errors.As(err, &pe) || pe.code != http.StatusServiceUnavailable {
		t.Fatalf("stop without a store: %v", err)
	}
	if code, msg := app.stoppedRefusal(context.Background(), "acme/app", "b1-s-00000000a1", "s-00000000a1"); code != 0 {
		t.Fatalf("refused without a store: %d %s", code, msg)
	}
}

// "Stop this run" shows on a working run Mergepace started, for people with
// write access only, as an outlined red button that asks first.
func TestStopRunButton(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	render := func(canWrite bool) string {
		t.Helper()
		var out strings.Builder
		d := pageData{Repo: "acme/app", Tab: tabAgents, AgentsPage: &agentsPageView{Of: "builders"}, CanWrite: canWrite, AgentRows: []agentRow{
			{Name: "octo/builder", Status: statusWorking, Class: "ok", Detail: "working on #12", StopStart: "s-00000000a1"},
			{Name: "octo/own", Status: statusWorking, Class: "ok", Detail: "working on #13"},
		}}
		if err := app.pageTemplates("agents").ExecuteTemplate(&out, "yours", d); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	body := render(true)
	for _, want := range []string{`<summary class="button danger"><span class="ask-go">Stop this run<span class="sr-only"> of octo/builder</span></span><span class="ask-back">Keep it running<span class="sr-only">: octo/builder</span></span></summary>`,
		`action="/r/acme/app/agents/stop-run"`, `name="start" value="s-00000000a1"`, "Stop this run of octo/builder? Mergepace answers none of its calls"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := strings.Count(body, `action="/r/acme/app/agents/stop-run"`); n != 1 {
		t.Errorf("%d stop buttons, want 1 (an agent Mergepace didn't start has none)", n)
	}
	if body := render(false); strings.Contains(body, "agents/stop-run") {
		t.Error("read-only page offers Stop this run")
	}
}

// A call the key may not make (a repository outside its scope, or an agent
// name it may not use) gets the same refusal for a stopped run's name as
// for any other, even while stops can't be read: the answer doesn't tell
// whether a run the key can't reach was stopped (#2722).
func TestStopRunUnreachableCantTell(t *testing.T) {
	t.Parallel()

	app, api, db, _ := stopServer(t)
	key := agentToken(t, app, "acme/app") // made by octo, for acme/app only
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000a1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		code int
		body string
	}
	ask := func(method, path, body string) answer {
		t.Helper()
		code, got := call(t, method, api+path, key, body)
		return answer{code, got}
	}
	same := func(what string, stopped, other answer, wantCode int, want string) {
		t.Helper()
		// An answer may repeat the name it was sent: compare them alike.
		stopped.body = strings.ReplaceAll(stopped.body, "s-00000000a1", "s-00000000a2")
		if stopped != other || stopped.code != wantCode || !strings.Contains(stopped.body, want) || strings.Contains(stopped.body, "Stopped") {
			t.Fatalf("%s: stopped run %d %s; other run %d %s", what, stopped.code, stopped.body, other.code, other.body)
		}
	}
	calls := []struct{ method, path, body string }{
		{"POST", "/next", `{"repo":%q,"agent":%q}`},
		{"POST", "/claim", `{"repo":%q,"agent":%q,"task":"fix-x","paths":["x.go"]}`},
		{"POST", "/checks", `{"repo":%q,"agent":%q,"pr":1,"head":"` + strings.Repeat("a", 40) + `","checks":[{"name":"vet","result":"passed"}]}`},
		{"POST", "/approve", `{"repo":%q,"agent":%q,"pr":1,"head":"` + strings.Repeat("a", 40) + `"}`},
		{"POST", "/can-merge", `{"repo":%q,"agent":%q,"pr":1}`},
	}
	for _, unread := range []bool{false, true} {
		db.setUnread(unread)
		for _, c := range calls {
			// Another repository: the scope refusal.
			stopped := ask(c.method, c.path, fmt.Sprintf(c.body, "acme/other", "b1-s-00000000a1"))
			other := ask(c.method, c.path, fmt.Sprintf(c.body, "acme/other", "b1-s-00000000a2"))
			same(fmt.Sprintf("unread %v, another repository %s", unread, c.path), stopped, other, http.StatusForbidden, "This access key works only on acme/app.")
			// A name the key may not use: the owner refusal.
			stopped = ask(c.method, c.path, fmt.Sprintf(c.body, "acme/app", "hubot/b1-s-00000000a1"))
			other = ask(c.method, c.path, fmt.Sprintf(c.body, "acme/app", "hubot/b1-s-00000000a2"))
			same(fmt.Sprintf("unread %v, another owner's name %s", unread, c.path), stopped, other, http.StatusUnprocessableEntity, `can start only with \"octo/\"`)
		}
		// The status of another repository, and with a name the key may not
		// use (which names no run of its own).
		same(fmt.Sprintf("unread %v, status of another repository", unread),
			ask("GET", "/status?repo=acme/other&agent=b1-s-00000000a1", ""),
			ask("GET", "/status?repo=acme/other&agent=b1-s-00000000a2", ""),
			http.StatusForbidden, "This access key works only on acme/app.")
		same(fmt.Sprintf("unread %v, status with another owner's name", unread),
			ask("GET", "/status?repo=acme/app&agent=hubot/b1-s-00000000a1", ""),
			ask("GET", "/status?repo=acme/app&agent=hubot/b1-s-00000000a2", ""),
			http.StatusOK, "")
	}

	// The stopped run's own calls are still refused, and fail closed while
	// stops can't be read.
	db.setUnread(false)
	for _, agent := range []string{"b1-s-00000000a1", "octo/b1-s-00000000a1"} {
		if a := ask("POST", "/next", fmt.Sprintf(`{"repo":"acme/app","agent":%q}`, agent)); a.code != http.StatusForbidden || !strings.Contains(a.body, "Stopped by a person") {
			t.Fatalf("stopped run %s: %d %s", agent, a.code, a.body)
		}
	}
	if a := ask("GET", "/status?repo=acme/app&agent=b1-s-00000000a1", ""); a.code != http.StatusForbidden || !strings.Contains(a.body, "Stopped by a person") {
		t.Fatalf("stopped run's status: %d %s", a.code, a.body)
	}
	db.setUnread(true)
	if a := ask("POST", "/next", `{"repo":"acme/app","agent":"b1-s-00000000a2"}`); a.code != http.StatusServiceUnavailable || !strings.Contains(a.body, msgStopUnread) {
		t.Fatalf("unread stop, a run the key may call as: %d %s", a.code, a.body)
	}
}

// A key limited to one repository can't learn whether a start in another
// repository was stopped (#4240): inside its own repository, a name ending
// in a start ID stopped elsewhere answers like a name whose start was never
// stopped, whether the stop is remembered by this server copy or read from
// the database, and while stops can't be read. A start stopped in the key's
// own repository is still refused.
func TestStopRunOtherRepositoryCantTell(t *testing.T) {
	t.Parallel()

	app, api, db, _ := stopServer(t)
	key := agentToken(t, app, "acme/other") // for acme/other only
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000a1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		code int
		body string
	}
	ask := func(method, path, body string) answer {
		t.Helper()
		code, got := call(t, method, api+path, key, body)
		return answer{code, strings.ReplaceAll(got, "s-00000000a1", "s-00000000a2")}
	}
	calls := []struct{ method, path, body string }{
		{"POST", "/next", `{"repo":"acme/other","agent":%q}`},
		{"POST", "/claim", `{"repo":"acme/other","agent":%q,"task":"fix-x","paths":["x.go"]}`},
		{"GET", "/status?repo=acme/other&agent=%s", ""},
	}
	for _, memo := range []string{"remembered", "read"} {
		if memo == "read" {
			app.per.stopped.clear() // as on another server copy
		}
		for _, unread := range []bool{false, true} {
			db.setUnread(unread)
			for _, c := range calls {
				path, body := c.path, c.body
				do := func(agent string) answer {
					if body == "" {
						return ask(c.method, fmt.Sprintf(path, agent), "")
					}
					return ask(c.method, path, fmt.Sprintf(body, agent))
				}
				for _, name := range []string{"b1-s-00000000%s", "octo/b1-s-00000000%s"} {
					stopped, never := do(fmt.Sprintf(name, "a1")), do(fmt.Sprintf(name, "a2"))
					if stopped != never || strings.Contains(stopped.body, "Stopped by a person") {
						t.Fatalf("%s, unread %v, %s %s as %s: stopped elsewhere %d %s; never stopped %d %s",
							memo, unread, c.method, c.path, name, stopped.code, stopped.body, never.code, never.body)
					}
				}
			}
		}
	}
	db.setUnread(false)

	// The same start stopped in the key's own repository is refused.
	// Under the lock: a call-in saved in the background by an earlier call
	// may still be reading the starts.
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000a1", LauncherID: "l-made", Repo: "acme/other",
		Role: launcher.RoleBuilder, Rule: "new_work", At: app.Now(), Result: launcher.ResultSent})
	db.mu.Unlock()
	if err := app.stopRun(context.Background(), "acme/other", "s-00000000a1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, "POST", api+"/next", key, `{"repo":"acme/other","agent":"b1-s-00000000a1"}`); code != http.StatusForbidden || !strings.Contains(body, "Stopped by a person") {
		t.Fatalf("a run stopped in the key's own repository: %d %s", code, body)
	}
}

// A claim saved by a call that passed its stop check just before the stop
// is given back, and the call is refused (#2723): the stop had already read
// the run's claims, and the stopped run can't give it back.
func TestStopRunClaimSavedJustBeforeTheStop(t *testing.T) {
	t.Parallel()

	app, api, db, _ := stopServer(t)
	key := agentToken(t, app, "acme/app")
	db.smu.Lock()
	db.lateStop = callInKey("acme/app", "s-00000000a1")
	db.smu.Unlock()
	code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b1-s-00000000a1","task":"fix-late","paths":["late.go"]}`)
	if code != http.StatusForbidden || !strings.Contains(body, "Stopped by a person") {
		t.Fatalf("claim saved as the run was stopped: %d %s", code, body)
	}
	active, err := app.Router.Leases.ReadActive("acme/app", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range active {
		if l.Task == "fix-late" {
			t.Fatalf("the stopped run's claim was kept: %+v", l)
		}
	}
	// A run that wasn't stopped keeps its claim.
	if code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b1-s-00000000a2","task":"fix-kept","paths":["kept.go"]}`); code != http.StatusOK {
		t.Fatalf("another run's claim: %d %s", code, body)
	}
}

// #2979: "Stop this run" answers an htmx post with that agent's row only
// (the run is stopped, so the button is gone from it); read-only people
// get the row with the refusal; without script it redirects as before.
func TestStopRunRowHX(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now().Add(-time.Minute), Result: launcher.ResultSent, CalledIn: app.Now().Add(-time.Minute)})}
	app.Launch.Store = db
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	now := app.Now()
	if _, err := app.Router.Leases.Grant("acme/app", "octo/builder-s-00000000d1", "#9", []string{"a.go"}, time.Hour, now.Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	noteSeenAgent(t, app, "octo/builder")
	const path = "/r/acme/app/agents/stop-run"
	start := url.Values{"start": {"s-00000000d1"}}

	set("read")
	code, hd, body := postHX(t, c, srv.URL, path, start)
	onlyRow(t, code, hd, body, "Only people with write access to acme/app can stop its agents&#39; runs.", `role="alert"`)
	if ok, _ := db.StartStopped(context.Background(), "acme/app", "s-00000000d1"); ok {
		t.Fatal("read access stopped a run")
	}
	set("write")
	code, hd, body = postHX(t, c, srv.URL, path, start)
	onlyRow(t, code, hd, body, stoppedNotice, "octo/builder")
	if strings.Contains(body, "stop-run") {
		t.Errorf("the stopped run still has its button:\n%s", body)
	}
	if ok, _ := db.StartStopped(context.Background(), "acme/app", "s-00000000d1"); !ok {
		t.Fatal("the run isn't stopped")
	}
	if code, _ := postPage(t, c, srv.URL, path, start); code != http.StatusSeeOther {
		t.Fatalf("no script: %d", code)
	}
}

// #1016: "Stop this run" answers without waiting for the launcher's
// platform: a platform that never answers holds nothing up, and its stop
// still runs behind the answer.
func TestStopRunDoesNotWaitForThePlatform(t *testing.T) {
	t.Parallel()
	app, _, _, kind := stopServer(t)
	kind.block = make(chan struct{})
	if err := app.stopRun(context.Background(), "acme/app", "s-00000000a1", "octo", 7); err != nil {
		t.Fatal(err)
	}
	if got := kind.stops(); len(got) != 0 {
		t.Fatalf("platform stops before it answered: %q", got)
	}
	close(kind.block)
	settleBackground(t, app)
	if got := kind.stops(); len(got) != 1 || got[0] != "tok-secret s-00000000a1 run-s-00000000a1" {
		t.Fatalf("platform stops: %q", got)
	}
}
