package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// handledCallIns makes app report each handled call-in on the channel. Set
// it before the first call-in.
func handledCallIns(app *Server) chan string {
	ch := make(chan string, 64)
	app.Launch.callIns.handled = func(repo, id string) { ch <- strings.ToLower(repo) + " " + id }
	return ch
}

// waitCallIn waits until want ("repo start-id") has been handled.
func waitCallIn(t *testing.T, ch chan string, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("call-in %q was never handled", want)
		}
	}
}

// noCallIn checks that nothing was handled.
func noCallIn(t *testing.T, app *Server, ch chan string) {
	t.Helper()
	app.Launch.callIns.inflight.Wait() // every queued call-in has been saved
	select {
	case got := <-ch:
		t.Fatalf("call-in %q was handled, want none", got)
	default:
	}
}

func (f *fakeLaunchers) start(repo, id string) launcher.Start {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.starts {
		if strings.EqualFold(s.Repo, repo) && s.ID == id {
			return s
		}
	}
	return launcher.Start{}
}

func sentStart(repo, id, launcherID string, at time.Time) launcher.Start {
	return launcher.Start{ID: id, Repo: repo, LauncherID: launcherID, Role: launcher.RoleBuilder, At: at, Result: launcher.ResultSent}
}

func TestCallInThroughTheAPI(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	now := time.Now()
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-aaaa111111", "l-1", now.Add(-time.Minute)),
		sentStart("acme/other", "s-bbbb222222", "l-9", now.Add(-time.Minute)),
		sentStart("acme/app", "s-cccc333333", "l-1", now.Add(-time.Minute)),
	}
	ch := handledCallIns(app)
	own, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", now))

	// next with a start ID marks that start.
	call(t, "POST", api+"/next", own, `{"repo":"acme/app","agent":"builder-a-S-AAAA111111"}`)
	waitCallIn(t, ch, "acme/app s-aaaa111111")
	if db.start("acme/app", "s-aaaa111111").CalledIn.IsZero() {
		t.Fatal("the start wasn't marked called in")
	}
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-aaaa111111"); !ok {
		t.Fatal("last seen wasn't kept")
	}
	// Calling again saves nothing more: at most once per start.
	call(t, "POST", api+"/next", own, `{"repo":"acme/app","agent":"builder-a-s-aaaa111111"}`)
	noCallIn(t, app, ch)

	// Another repository's start ID isn't touched: not through this
	// repository, and not through a repository the token can't use.
	call(t, "POST", api+"/next", own, `{"repo":"acme/app","agent":"builder-b-s-bbbb222222"}`)
	waitCallIn(t, ch, "acme/app s-bbbb222222")
	call(t, "POST", api+"/next", own, `{"repo":"acme/other","agent":"builder-b-s-bbbb222222"}`)
	noCallIn(t, app, ch)
	if !db.start("acme/other", "s-bbbb222222").CalledIn.IsZero() {
		t.Fatal("another repository's start was marked")
	}

	// A call without a start ID changes nothing.
	call(t, "POST", api+"/next", own, `{"repo":"acme/app","agent":"builder-c"}`)
	noCallIn(t, app, ch)

	// release names no agent: the claim's agent name counts.
	l, _ := app.Router.Leases.Grant("acme/app", "rev-s-cccc333333", "#5", nil, time.Hour, now)
	if code, body := call(t, "POST", api+"/release", sharedToken, `{"lease_id":"`+l.ID+`"}`); code != http.StatusOK {
		t.Fatalf("release: %d %s", code, body)
	}
	waitCallIn(t, ch, "acme/app s-cccc333333")
	if db.start("acme/app", "s-cccc333333").CalledIn.IsZero() {
		t.Fatal("the claim's start wasn't marked")
	}
}

func TestCallInThroughTheConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	now := time.Now()
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-dddd444444", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-eeee555555", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-ffff666666", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-aaaa777777", "l-rival", now.Add(-time.Minute)),
		sentStart("acme/app", "s-bbbb888888", "l-none", now.Add(-time.Minute)),
	}
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "Octo"}
	db.saved["l-rival"] = launcher.Launcher{ID: "l-rival", Repo: "acme/app", RunsAs: "rival"}
	db.saved["l-none"] = launcher.Launcher{ID: "l-none", Repo: "acme/app"}
	ch := handledCallIns(app)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tool := func(name string) func(context.Context, json.RawMessage) (any, error) {
		for _, tl := range app.mcpTools(nil) {
			if tl.Name == name {
				return tl.Call
			}
		}
		t.Fatalf("no tool %s", name)
		return nil
	}

	if _, err := tool("next_task")(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-s-dddd444444"}`)); err != nil {
		t.Fatal(err)
	}
	waitCallIn(t, ch, "acme/app s-dddd444444")
	if st := db.start("acme/app", "s-dddd444444"); st.CalledIn.IsZero() || st.MCPLogin != "octo" {
		t.Fatalf("next_task didn't mark its start with its login (#486): %+v", st)
	}

	// renew_claim: the claim's own agent name.
	l, _ := app.Router.Leases.Grant("acme/app", "octo/builder-s-eeee555555", "#8", nil, time.Hour, now)
	if _, err := app.mcpLeaseOp(octo, json.RawMessage(`{"lease_id":"`+l.ID+`"}`), false); err != nil {
		t.Fatal(err)
	}
	waitCallIn(t, ch, "acme/app s-eeee555555")

	// A call without a start ID changes nothing.
	if _, err := tool("next_task")(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-2"}`)); err != nil {
		t.Fatal(err)
	}
	noCallIn(t, app, ch)
	if !db.start("acme/app", "s-ffff666666").CalledIn.IsZero() {
		t.Fatal("a start was marked by a call without its ID")
	}

	// Naming a start of a launcher that runs as someone else (start IDs are
	// on the board) ties nothing to octo.
	if _, err := tool("next_task")(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-s-aaaa777777"}`)); err != nil {
		t.Fatal(err)
	}
	waitCallIn(t, ch, "acme/app s-aaaa777777")
	if st := db.start("acme/app", "s-aaaa777777"); !st.CalledIn.IsZero() || st.MCPLogin != "" {
		t.Fatalf("another account's call marked the start called in, hiding a launcher whose runs never call in: %+v", st)
	}
	if at, ok := app.Launch.callIns.lastSeen("acme/app", "s-aaaa777777"); ok {
		t.Fatalf("another account's call counted the start as running (last seen %v)", at)
	}
	// The run's own session (rival, its launcher's account) marks it.
	rival := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "rival", ID: 2})
	app.noteMCPCallIn(rival, "acme/app", "rival/builder-s-aaaa777777")
	waitCallIn(t, ch, "acme/app s-aaaa777777")
	if st := db.start("acme/app", "s-aaaa777777"); st.CalledIn.IsZero() || st.MCPLogin != "rival" {
		t.Fatalf("the run's own call after another's: %+v", st)
	}
	seen, ok := app.Launch.callIns.lastSeen("acme/app", "s-aaaa777777")
	if !ok {
		t.Fatal("the run's own call didn't count the start as running")
	}
	// Its later calls keep it counted; another account's still don't.
	app.noteMCPCallIn(rival, "acme/app", "rival/builder-s-aaaa777777")
	if at, _ := app.Launch.callIns.lastSeen("acme/app", "s-aaaa777777"); at.Before(seen) {
		t.Fatalf("the run's later call: last seen %v, want at least %v", at, seen)
	}
	app.Now = func() time.Time { return seen.Add(time.Hour) }
	if _, err := tool("next_task")(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-s-aaaa777777"}`)); err != nil {
		t.Fatal(err)
	}
	if at, _ := app.Launch.callIns.lastSeen("acme/app", "s-aaaa777777"); !at.Before(seen.Add(time.Hour)) {
		t.Fatalf("another account's later call moved the last seen to %v", at)
	}
	app.Now = time.Now
	// A launcher without runs_as: marked, tied to no login.
	if _, err := tool("next_task")(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-s-bbbb888888"}`)); err != nil {
		t.Fatal(err)
	}
	waitCallIn(t, ch, "acme/app s-bbbb888888")
	if st := db.start("acme/app", "s-bbbb888888"); st.CalledIn.IsZero() || st.MCPLogin != "" {
		t.Fatalf("a launcher without runs_as: %+v", st)
	}
}

func TestCallInMarksBrokenAndTestFixesIt(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	api := strings.TrimSuffix(u, "/launchers")
	now := time.Now()
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.saved["l-2"] = sealedLauncher(t, app, "l-2", "acme/app")
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-1111111111", "l-1", now.Add(-3*time.Hour)),
		{ID: "s-2222222222", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, At: now.Add(-2 * time.Hour), Result: launcher.ResultPending},
		sentStart("acme/app", "s-3333333333", "l-1", now.Add(-time.Hour)),
		sentStart("acme/app", "s-4444444444", "l-2", now.Add(-time.Minute)),
	}
	ch := handledCallIns(app)

	// A call-in for l-2 checks the repository's launchers: l-1's last 3
	// starts never called in.
	call(t, "POST", api+"/next", sharedToken, `{"repo":"acme/app","agent":"builder-s-4444444444"}`)
	waitCallIn(t, ch, "acme/app s-4444444444")
	if db.saved["l-1"].Broken != launcher.BrokenReason || db.saved["l-2"].Broken != "" {
		t.Fatalf("broken: l-1 %q, l-2 %q", db.saved["l-1"].Broken, db.saved["l-2"].Broken)
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || evs[0].Kind != events.LauncherBroken || !strings.Contains(evs[0].Detail, "l-1") || evs[0].Launcher != "l-1" {
		t.Fatalf("events %+v, want one launcher_broken for l-1", evs)
	}

	// Test needs the server's token and a launcher of the repository.
	own, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", now))
	if code, _ := call(t, "POST", u+"/l-1/test", own, `{"repo":"acme/app"}`); code != http.StatusForbidden {
		t.Fatalf("test with an access key: %d", code)
	}
	if code, _ := call(t, "POST", u+"/l-9/test", sharedToken, `{"repo":"acme/app"}`); code != http.StatusNotFound {
		t.Fatalf("test of a missing launcher: %d", code)
	}

	// Test sends one start through the launcher's kind.
	code, body := call(t, "POST", u+"/l-1/test", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusOK {
		t.Fatalf("test: %d %s", code, body)
	}
	var ans struct{ ID, StartID, Role, Result string }
	decodeJSON(t, strings.Replace(body, "start_id", "startid", 1), &ans)
	k, _ := app.Launch.Kinds.KindFor("pasted")
	calls := k.(*launcher.Fake).Calls()
	if ans.ID != "l-1" || ans.Result != "sent" || len(calls) != 1 || ans.Role == "" || ans.Role != string(calls[0].Request.Role) || calls[0].Request.StartID != ans.StartID ||
		calls[0].Request.Reason != testReason || calls[0].Secret != "tok-xyz" || calls[0].Launcher.ID != "l-1" {
		t.Fatalf("answer %+v, calls %+v", ans, calls)
	}
	if strings.Contains(body, "tok-xyz") {
		t.Fatal("the answer shows the secret")
	}
	st := db.start("acme/app", ans.StartID)
	if st.Rule != testRule || st.LauncherID != "l-1" || st.Result != launcher.ResultSent {
		t.Fatalf("test start recorded as %+v", st)
	}
	if db.saved["l-1"].Broken == "" {
		t.Fatal("broken was cleared before the test run called in")
	}
	// The Test goes in What happened, as pause and resume do (#3247); the
	// refused ones above left no line.
	evs = launcherEvents(app)
	if len(evs) != 2 || evs[1].Kind != events.LauncherTested || evs[1].Agent != launcherBy || evs[1].Launcher != "l-1" || strings.Contains(evs[1].Detail, "tok-xyz") {
		t.Fatalf("events %+v, want launcher_broken then one launcher_tested of l-1", evs)
	}
	// A launcher with several roles tests the role asked for (#1062), and
	// only one it serves.
	multi := db.saved["l-2"]
	multi.Roles = []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
	db.saved["l-2"] = multi
	if code, body := call(t, "POST", u+"/l-2/test", sharedToken, `{"repo":"acme/app","role":"planner"}`); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "builder, reviewer") {
		t.Fatalf("test of a role it doesn't serve: %d %s", code, body)
	}
	code, body = call(t, "POST", u+"/l-2/test", sharedToken, `{"repo":"acme/app","role":"reviewer"}`)
	var rev struct{ Role, StartID string }
	decodeJSON(t, strings.Replace(body, "start_id", "startid", 1), &rev)
	calls = k.(*launcher.Fake).Calls()
	if code != http.StatusOK || rev.Role != "reviewer" || calls[len(calls)-1].Request.Role != launcher.RoleReviewer || db.start("acme/app", rev.StartID).Role != launcher.RoleReviewer {
		t.Fatalf("test of the reviewer role: %d %s", code, body)
	}

	// The Test run calls in: l-1 works again.
	call(t, "POST", api+"/next", sharedToken, `{"repo":"acme/app","agent":"builder-`+ans.StartID+`"}`)
	waitCallIn(t, ch, "acme/app "+ans.StartID)
	if db.saved["l-1"].Broken != "" {
		t.Fatalf("still broken: %q", db.saved["l-1"].Broken)
	}
	evs = launcherEvents(app)
	if len(evs) != 4 || evs[3].Kind != events.LauncherFixed || evs[3].Launcher != "l-1" {
		t.Fatalf("events %+v, want broken, two tests, then launcher_fixed for l-1 last", evs)
	}
}

func TestTestKeepsTheHourlyLimit(t *testing.T) {
	t.Parallel()

	now := time.Now()
	limited := &launcher.Fake{Limit: 2}
	recent := []launcher.Start{sentStart("acme/app", "s-1111", "l-1", now.Add(-50*time.Minute)), sentStart("acme/app", "s-2222", "l-2", now.Add(-time.Minute))}
	if _, _, hit := hourlyLimit(limited, "l-1", recent); hit {
		t.Fatal("1 of 2 starts: limited")
	}
	recent = append(recent, sentStart("acme/app", "s-3333", "l-1", now.Add(-10*time.Minute)))
	msg, until, hit := hourlyLimit(limited, "l-1", recent)
	if !hit || !until.Equal(now.Add(10*time.Minute)) || !strings.Contains(msg, "2 starts in the last hour") {
		t.Fatalf("2 of 2 starts: %v %v %q", hit, until, msg)
	}
	// A 429 answer within the hour holds it too, whatever the count.
	recent = []launcher.Start{{ID: "s-4444", LauncherID: "l-1", At: now.Add(-20 * time.Minute), Result: launcher.ResultLimited}}
	if msg, until, hit := hourlyLimit(&launcher.Fake{}, "l-1", recent); !hit || !until.Equal(now.Add(40*time.Minute)) || !strings.Contains(msg, "limit was reached") {
		t.Fatalf("limited answer: %v %v %q", hit, until, msg)
	}

	// Through the API: 429 with Retry-After.
	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.starts = recent
	db.starts[0].Repo = "acme/app"
	req, _ := http.NewRequest("POST", u+"/l-1/test", strings.NewReader(`{"repo":"acme/app"}`))
	req.Header.Set("Authorization", "Bearer "+sharedToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("test past the limit: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

func TestCallInsAreBounded(t *testing.T) {
	t.Parallel()

	var c callIns
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i := range seenPerRepo + 10 {
		c.see("acme/app", "s-"+strings.Repeat("a", 4)+string(rune('a'+i%26))+string(rune('a'+i/26)), at.Add(time.Duration(i)*time.Second))
	}
	if n := len(c.seen["acme/app"]); n != seenPerRepo {
		t.Fatalf("kept %d starts for one repository, want %d", n, seenPerRepo)
	}
	for i := range seenRepos + 5 {
		c.see("acme/r"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)), "s-aaaa", at.Add(time.Duration(i)*time.Minute))
	}
	if n := len(c.seen); n > seenRepos {
		t.Fatalf("kept %d repositories, want at most %d", n, seenRepos)
	}
	for i := range callInMarked + 1 {
		c.first("acme/app", "s-"+strings.Repeat("b", 4)+string(rune(i)))
	}
	if n := len(c.marked); n > callInMarked {
		t.Fatalf("remembered %d marks, want at most %d", n, callInMarked)
	}
}

// A Test that starts a run kicks the dispatcher for the repository; a Test
// of a broken or paused launcher doesn't (it stays unused until its Test
// run calls in, or it is resumed).
func TestTestKicksOnlyAWorkingLauncher(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	var mu sync.Mutex
	var kicked []string
	app.Launch.Kick = func(repo string) { mu.Lock(); kicked = append(kicked, repo); mu.Unlock() }
	ok := sealedLauncher(t, app, "l-ok", "acme/app")
	broken := sealedLauncher(t, app, "l-broken", "acme/app")
	broken.Broken = launcher.BrokenReason
	paused := sealedLauncher(t, app, "l-paused", "acme/other")
	paused.Paused = true
	db.saved["l-ok"], db.saved["l-broken"], db.saved["l-paused"] = ok, broken, paused
	for _, c := range []struct{ id, repo string }{{"l-broken", "acme/app"}, {"l-paused", "acme/other"}} {
		if code, body := call(t, "POST", u+"/"+c.id+"/test", sharedToken, `{"repo":"`+c.repo+`"}`); code != http.StatusOK {
			t.Fatalf("test %s: %d %s", c.id, code, body)
		}
	}
	mu.Lock()
	if len(kicked) != 0 {
		t.Fatalf("a Test of a broken or paused launcher kicked %v", kicked)
	}
	mu.Unlock()
	if code, body := call(t, "POST", u+"/l-ok/test", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("test l-ok: %d %s", code, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(kicked) != 1 || kicked[0] != "acme/app" {
		t.Fatalf("kicked %v, want acme/app once", kicked)
	}
}

// Pausing all starts stops a Test too: it starts nothing and records no
// start, and says how to resume. While saved settings load, a pause can't
// be read, so a Test starts nothing either.
func TestTestRefusedWhileStartsPaused(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	code, body := call(t, "POST", u+"/l-1/test", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusConflict || !strings.Contains(body, "paused") || !strings.Contains(body, "Resume starts") {
		t.Fatalf("paused: %d %s, want 409 saying how to resume", code, body)
	}
	if len(db.starts) != 0 {
		t.Fatalf("recorded %d starts while paused", len(db.starts))
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = false }); err != nil {
		t.Fatal(err)
	}
	app.SettingsReady = func() bool { return false }
	if code, body := call(t, "POST", u+"/l-1/test", sharedToken, `{"repo":"acme/app"}`); code != http.StatusServiceUnavailable || !strings.Contains(body, "loading") {
		t.Fatalf("loading: %d %s, want 503", code, body)
	}
	app.SettingsReady = nil
	if code, body := call(t, "POST", u+"/l-1/test", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("resumed: %d %s", code, body)
	}
	if len(db.starts) != 1 {
		t.Fatalf("%d starts after resuming, want 1", len(db.starts))
	}
}

// rereadLaunchers runs onReread when one launcher's starts are read again
// (just before saving "broken").
type rereadLaunchers struct {
	*fakeLaunchers
	onReread func()
}

func (r rereadLaunchers) LastStarts(ctx context.Context, repo, launcherID string, n int) ([]launcher.Start, error) {
	if launcherID != "" && r.onReread != nil {
		r.onReread()
	}
	return r.fakeLaunchers.LastStarts(ctx, repo, launcherID, n)
}

// The health check reads each launcher's newest starts (not days of them),
// and reads a launcher's starts again before saving it as broken: a Test
// run whose call-in another server copy saved meanwhile keeps it working.
func TestHealthReadsAgainBeforeBroken(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Now()
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-1111111111", "l-1", now.Add(-3*time.Hour)),
		sentStart("acme/app", "s-2222222222", "l-1", now.Add(-2*time.Hour)),
		sentStart("acme/app", "s-3333333333", "l-1", now.Add(-time.Hour)),
	}
	rereads := 0
	app.Launch.Store = rereadLaunchers{db, func() {
		rereads++
		db.mu.Lock()
		db.starts = append(db.starts, launcher.Start{ID: "s-4444444444", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder,
			Rule: testRule, At: now.Add(-30 * time.Minute), CalledIn: now, Result: launcher.ResultSent})
		db.mu.Unlock()
	}}
	if err := app.launcherHealth(context.Background(), "acme/app", ""); err != nil {
		t.Fatal(err)
	}
	if rereads != 1 || db.saved["l-1"].Broken != "" || len(launcherEvents(app)) != 0 {
		t.Fatalf("rereads %d, broken %q, events %+v", rereads, db.saved["l-1"].Broken, launcherEvents(app))
	}

	// Without a call-in meanwhile it is saved broken, once: a second check
	// (another server copy) records nothing more.
	db.starts = db.starts[:3]
	app.Launch.Store = db
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	for range 2 {
		if err := app.launcherHealth(context.Background(), "acme/app", ""); err != nil {
			t.Fatal(err)
		}
	}
	if evs := launcherEvents(app); db.saved["l-1"].Broken != launcher.BrokenReason || len(evs) != 1 || evs[0].Kind != events.LauncherBroken {
		t.Fatalf("broken %q, events %+v", db.saved["l-1"].Broken, evs)
	}
	ok, err := db.SetLauncherBroken(context.Background(), "acme/app", "l-1", launcher.BrokenReason)
	if ok || err != nil {
		t.Fatalf("saving the same reason again: %v, %v", ok, err)
	}
}

// When the call-in queue is full a call-in is dropped (saved on the run's
// next call) and logged at most once a minute.
func TestCallInQueueFull(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var logs bytes.Buffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	c := &app.Launch.callIns
	c.once.Do(func() { c.queue = make(chan callIn) }) // no room, no workers
	drops := func() int { return strings.Count(logs.String(), "the queue is full") }

	app.noteCallIn("acme/app", "builder-s-aaaa111111")
	if drops() != 1 {
		t.Fatalf("logged %d times:\n%s", drops(), logs.String())
	}
	if c.marked[callInKey("acme/app", "s-aaaa111111")] {
		t.Fatal("a dropped call-in is still marked, so its next call wouldn't save it")
	}
	now = now.Add(30 * time.Second)
	app.noteCallIn("acme/app", "builder-s-bbbb222222")
	app.noteCallIn("acme/app", "builder-s-aaaa111111")
	if drops() != 1 {
		t.Fatalf("logged %d times within a minute", drops())
	}
	now = now.Add(31 * time.Second)
	app.noteCallIn("acme/app", "builder-s-cccc333333")
	if drops() != 2 {
		t.Fatalf("logged %d times after a minute, want 2", drops())
	}
}

// claim, can-merge and approve through the API mark their start as called
// in, like next and release.
func TestCallInThroughOtherAPICalls(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	now := time.Now()
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-aaaa000001", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-aaaa000002", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-aaaa000003", "l-1", now.Add(-time.Minute)),
	}
	ch := handledCallIns(app)
	for _, c := range []struct{ path, body, start string }{
		{"/claim", `{"repo":"acme/app","agent":"builder-s-aaaa000001","task":"#5","paths":["a.go"]}`, "s-aaaa000001"},
		{"/can-merge", `{"repo":"acme/app","agent":"builder-s-aaaa000002","pr":7}`, "s-aaaa000002"},
		{"/approve", `{"repo":"acme/app","agent":"reviewer-s-aaaa000003","pr":7,"head":"abc1234"}`, "s-aaaa000003"},
	} {
		call(t, "POST", api+c.path, sharedToken, c.body)
		waitCallIn(t, ch, "acme/app "+c.start)
		if db.start("acme/app", c.start).CalledIn.IsZero() {
			t.Fatalf("%s didn't mark %s", c.path, c.start)
		}
	}
}

// claim_task and approve_pr through the connector mark their start too.
func TestCallInThroughOtherConnectorTools(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	now := time.Now()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "octo"}
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-bbbb000001", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-bbbb000002", "l-1", now.Add(-time.Minute)),
	}
	ch := handledCallIns(app)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tool := func(name string) func(context.Context, json.RawMessage) (any, error) {
		for _, tl := range app.mcpTools(nil) {
			if tl.Name == name {
				return tl.Call
			}
		}
		t.Fatalf("no tool %s", name)
		return nil
	}
	for _, c := range []struct{ tool, args, start string }{
		{"claim_task", `{"repo":"acme/app","agent":"builder-s-bbbb000001","task":"#5","paths":["a.go"]}`, "s-bbbb000001"},
		{"approve_pr", `{"repo":"acme/app","agent":"reviewer-s-bbbb000002","pr":7,"head":"abc1234"}`, "s-bbbb000002"},
	} {
		tool(c.tool)(octo, json.RawMessage(c.args)) // the answer doesn't matter here
		waitCallIn(t, ch, "acme/app "+c.start)
		if st := db.start("acme/app", c.start); st.CalledIn.IsZero() || st.MCPLogin != "octo" {
			t.Fatalf("%s didn't mark %s: %+v", c.tool, c.start, st)
		}
	}
}

// A start key's call-in counts only for its own start, and a worker key's
// only for a start offered to it: naming another start's ID marks nothing
// and keeps no last seen (#2053). The call itself still works.
func TestCallInOnlyForTheKeysOwnStart(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	now := time.Now()
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	_, w, _ := listed(t, app)(app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 5, now))
	_, other, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 5, now)
	held := func(id, holder string) launcher.Start {
		st := sentStart("acme/app", id, "l-1", now.Add(-time.Minute))
		st.Holder = holder
		return st
	}
	db.starts = []launcher.Start{
		held("s-aaaa000001", w.Nonce),     // the start key's own start
		held("s-aaaa000002", other.Nonce), // another run's start
		held("s-aaaa000003", w.Nonce),     // offered to the worker key
		held("s-aaaa000004", other.Nonce), // offered to another worker key
	}
	ch := handledCallIns(app)
	stok, _, _ := listed(t, app)(app.Tokens.MakeStart(w, "acme/app", "s-aaaa000001", now))
	marked := func(id string) bool { return !db.start("acme/app", id).CalledIn.IsZero() }
	seen := func(id string) bool { _, ok := app.Launch.callIns.lastSeen("acme/app", id); return ok }
	next := func(tok, agent string) {
		t.Helper()
		if code, body := call(t, "POST", api+"/next", tok, `{"repo":"acme/app","agent":"`+agent+`"}`); code >= 500 || code == http.StatusUnauthorized {
			t.Fatalf("next as %s: %d %s", agent, code, body)
		}
	}

	// A start key naming another start's ID: ignored.
	next(stok, "builder-s-aaaa000002")
	noCallIn(t, app, ch)
	if marked("s-aaaa000002") || seen("s-aaaa000002") {
		t.Fatal("a start key marked another run's start")
	}
	// Its own start still counts.
	next(stok, "builder-s-AAAA000001")
	waitCallIn(t, ch, "acme/app s-aaaa000001")
	if !marked("s-aaaa000001") || !seen("s-aaaa000001") {
		t.Fatal("a start key's own start wasn't marked")
	}

	// A worker key (only its /work/ calls take it today, which carry no
	// agent name, so asked directly): a start offered to another worker
	// key isn't marked, nor seen, even on a second call.
	workerCall := func(agent string) {
		r := httptest.NewRequest("POST", "/api/v1/next", nil)
		r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, w))
		app.apiCallIn(r, apiRequest{Repo: "acme/app", Agent: agent})
	}
	workerCall("builder-s-aaaa000004")
	waitCallIn(t, ch, "acme/app s-aaaa000004")
	workerCall("builder-s-aaaa000004")
	if marked("s-aaaa000004") || seen("s-aaaa000004") {
		t.Fatal("a worker key marked a start offered to another key")
	}
	// A start offered to it counts, and its later calls keep it seen.
	workerCall("builder-s-aaaa000003")
	waitCallIn(t, ch, "acme/app s-aaaa000003")
	if !marked("s-aaaa000003") || !seen("s-aaaa000003") {
		t.Fatal("a worker key's own start wasn't marked")
	}
	// Its later calls are held (saved once), and still keep it seen.
	old := now.Add(-time.Hour)
	app.Launch.callIns.see("acme/app", "s-aaaa000003", old)
	workerCall("builder-s-aaaa000003")
	noCallIn(t, app, ch)
	if at, ok := app.Launch.callIns.lastSeen("acme/app", "s-aaaa000003"); !ok || !at.After(old) {
		t.Fatalf("a worker key's later call: last seen %v, %v; want after %v", at, ok, old)
	}
	// Another key's later calls still keep nothing.
	workerCall("builder-s-aaaa000004")
	if seen("s-aaaa000004") {
		t.Fatal("a later call for a start offered to another key was seen")
	}
}

// startReading is fakeLaunchers that also reads one start at any age
// (StartReader), as the database does.
type startReading struct{ *fakeLaunchers }

func (f startReading) Start(_ context.Context, repo, id string) (launcher.Start, bool, error) {
	st := f.start(repo, id)
	return st, st.ID != "", nil
}

func (startReading) StartsByID(context.Context, string, int) ([]launcher.Start, error) {
	return nil, nil
}
func (startReading) BindStart(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}
func (startReading) StartClaimed(context.Context, string, string) (bool, error) { return false, nil }

// #2075 item 1: a connector call-in reads the start's launcher (and its
// account) once, for both its runs_as and the start's owner.
func TestCallInReadsTheLauncherOnce(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	db.starts = []launcher.Start{sentStart("acme/app", "s-abcd123456", "l-1", time.Now().Add(-time.Minute))}
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "rival"}
	ch := handledCallIns(app)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	app.noteMCPCallIn(octo, "acme/app", "builder-s-abcd123456")
	waitCallIn(t, ch, "acme/app s-abcd123456")
	db.mu.Lock()
	reads := len(db.asked)
	db.mu.Unlock()
	if reads != 1 {
		t.Fatalf("the launchers were read %d times for one call-in, want 1", reads)
	}
	if st := db.start("acme/app", "s-abcd123456"); !st.CalledIn.IsZero() {
		t.Fatalf("another account's call marked the start: %+v", st)
	}
}

// #2075 item 2: a long run's call, after this copy forgot its marks, finds
// its start at any age (with a store that reads one start), so it counts
// as running again; usage reports keep their age limit.
func TestCallInFindsAnOldStart(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	fake := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = startReading{fake}
	old := time.Now().Add(-usageStartAge - time.Hour)
	fake.starts = []launcher.Start{sentStart("acme/app", "s-0123abcdef", "l-1", old)}
	fake.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "octo"}
	ch := handledCallIns(app)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	app.noteMCPCallIn(octo, "acme/app", "builder-s-0123abcdef")
	waitCallIn(t, ch, "acme/app s-0123abcdef")
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-0123abcdef"); !ok {
		t.Fatal("a call of a start older than usageStartAge didn't count it as running")
	}
	if _, found, err := app.findStart(context.Background(), "acme/app", "s-0123abcdef", time.Now()); err != nil || found {
		t.Fatalf("usage reports' lookup found a start older than its limit: %v %v", found, err)
	}

	// A worker key's call finds an old start too (#2055): the start
	// answered to it counts as running; one answered to another key
	// doesn't.
	mine, theirs := sentStart("acme/app", "s-0123abcd01", "l-1", old), sentStart("acme/app", "s-0123abcd02", "l-1", old)
	mine.Holder, theirs.Holder = "nonce1", "nonce2"
	fake.mu.Lock()
	fake.starts = append(fake.starts, mine, theirs)
	fake.mu.Unlock()
	app.noteCallInHeld("acme/app", "builder-s-0123abcd01", "", 0, "nonce1")
	waitCallIn(t, ch, "acme/app s-0123abcd01")
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-0123abcd01"); !ok {
		t.Fatal("a worker key's call of its own start older than usageStartAge didn't count it as running")
	}
	app.noteCallInHeld("acme/app", "builder-s-0123abcd02", "", 0, "nonce1")
	waitCallIn(t, ch, "acme/app s-0123abcd02")
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-0123abcd02"); ok {
		t.Fatal("a worker key's call counted an old start answered to another key")
	}
}

// #2075 item 3: a connector call with no signed-in person is ignored: it
// marks nothing and counts nothing as running.
func TestConnectorCallInWithoutAPersonIsIgnored(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	db.starts = []launcher.Start{sentStart("acme/app", "s-feed000001", "l-none", time.Now().Add(-time.Minute))}
	db.saved["l-none"] = launcher.Launcher{ID: "l-none", Repo: "acme/app"} // no runs_as: anyone's call would mark it
	ch := handledCallIns(app)
	for _, ctx := range []context.Context{
		context.Background(),
		context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{}),
	} {
		app.noteMCPCallIn(ctx, "acme/app", "builder-s-feed000001")
	}
	noCallIn(t, app, ch)
	if st := db.start("acme/app", "s-feed000001"); !st.CalledIn.IsZero() {
		t.Fatalf("a connector call without a person marked the start: %+v", st)
	}
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-feed000001"); ok {
		t.Fatal("a connector call without a person counted the start as running")
	}
}

// #2440: a reviewer run that signs in as its own account, not the account
// its launcher runs as, calls in: start_info gave it the start, so its
// calls count, even one it made before taking it. Another account naming
// the start still counts for nothing, and the launcher isn't marked
// broken.
func TestCallInByTheAccountThatTookTheStart(t *testing.T) {
	t.Parallel()

	_, app, db, ask := startInfoApp(t)
	db.mu.Lock()
	l := db.saved["l-1"]
	l.RunsAs, l.RunsAsID = "boss", 5 // the launcher runs as another account than the reviewer signs in as
	db.saved["l-1"] = l
	now := time.Now()
	// Three older reviewer starts that never called in: one more start
	// without a call-in would mark the launcher broken.
	for _, id := range []string{"s-00000000e1", "s-00000000e2", "s-00000000e3"} {
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review",
			At: now.Add(-launcher.CallInWindow - time.Hour), Result: launcher.ResultSent})
	}
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000a2", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review",
		At: now.Add(-time.Minute), Result: launcher.ResultSent, BoundTo: "account:1"})
	db.mu.Unlock()
	ch := handledCallIns(app)
	reviewer := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	mallory := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "mallory", ID: 4})

	// A call before start_info is ignored: the start isn't this account's yet.
	app.noteMCPCallIn(reviewer, "acme/app", "octo/reviewer-s-00000000a1")
	waitCallIn(t, ch, "acme/app s-00000000a1")
	if st := db.start("acme/app", "s-00000000a1"); !st.CalledIn.IsZero() {
		t.Fatalf("a call before the account took the start marked it: %+v", st)
	}
	// start_info takes it for this account: that is its call-in.
	if _, err := ask(reviewer, `{"start_id":"s-00000000a1","repo":"acme/app"}`); err != nil {
		t.Fatal(err)
	}
	waitCallIn(t, ch, "acme/app s-00000000a1")
	st := db.start("acme/app", "s-00000000a1")
	if st.CalledIn.IsZero() {
		t.Fatal("start_info by the account that took the start didn't count as its call-in")
	}
	if st.MCPLogin != "" || st.MCPID != 0 {
		t.Fatalf("the start keeps an account its launcher doesn't run as, so its usage would change hands: %+v", st)
	}
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-00000000a1"); !ok {
		t.Fatal("the run's start_info didn't count the start as running")
	}
	// Its later calls (approve_pr, can_merge) keep it running.
	seen, _ := app.Launch.callIns.lastSeen("acme/app", "s-00000000a1")
	app.Now = func() time.Time { return seen.Add(time.Minute) }
	app.noteMCPCallIn(reviewer, "acme/app", "octo/reviewer-s-00000000a1")
	if at, _ := app.Launch.callIns.lastSeen("acme/app", "s-00000000a1"); !at.After(seen) {
		t.Fatalf("the run's later call didn't keep the start running: last seen %v", at)
	}
	app.Now = time.Now

	// Another account naming a start this account took counts for nothing.
	app.noteMCPCallIn(mallory, "acme/app", "mallory/reviewer-s-00000000a2")
	waitCallIn(t, ch, "acme/app s-00000000a2")
	if st := db.start("acme/app", "s-00000000a2"); !st.CalledIn.IsZero() {
		t.Fatalf("another account's call marked a start someone else took: %+v", st)
	}
	if _, ok := app.Launch.callIns.lastSeen("acme/app", "s-00000000a2"); ok {
		t.Fatal("another account's call counted a start someone else took as running")
	}
	// The account that took it does.
	app.noteMCPCallIn(reviewer, "acme/app", "octo/reviewer-s-00000000a2")
	waitCallIn(t, ch, "acme/app s-00000000a2")
	if st := db.start("acme/app", "s-00000000a2"); st.CalledIn.IsZero() {
		t.Fatalf("the account that took the start didn't call in: %+v", st)
	}

	// Its launcher isn't broken: its newest starts called in.
	if err := app.launcherHealth(context.Background(), "acme/app", ""); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	broken := db.saved["l-1"].Broken
	db.mu.Unlock()
	if broken != "" {
		t.Fatalf("the launcher was marked broken although its runs called in: %q", broken)
	}
}

// A Test whose launcher's secret can't be opened only because its
// organization's key can't be read now (the database, #983) says to try
// again in a minute and starts nothing: the secret is fine, so it doesn't
// say to add the launcher again. One that can't be opened still does.
func TestTestOrgKeyNotRead(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	l := sealedLauncher(t, app, "l-1", "acme/app")
	sealed, err := app.Launch.Sealer.SealOrg(context.Background(), "acme", "l-1", "tok-xyz")
	if err != nil {
		t.Fatal(err)
	}
	l.Sealed = sealed
	broken := sealedLauncher(t, app, "l-2", "acme/app")
	broken.Sealed = app.Launch.Sealer.Seal("l-other", "tok-xyz") // another launcher's
	db.saved["l-1"], db.saved["l-2"] = l, broken
	// A fresh sealer (no key in memory) whose keys can't be read.
	down, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	keys.fail = true
	down.UseOrgKeys(keys, true)
	app.Launch.Sealer = down

	req, _ := http.NewRequest("POST", u+"/l-1/test", strings.NewReader(`{"repo":"acme/app"}`))
	req.Header.Set("Authorization", "Bearer "+sharedToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	body.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" ||
		!strings.Contains(body.String(), "Try again in a minute") || strings.Contains(body.String(), "add it again") || strings.Contains(body.String(), "tok-xyz") {
		t.Fatalf("key not read: %d, Retry-After %q, %s", resp.StatusCode, resp.Header.Get("Retry-After"), body.String())
	}
	db.mu.Lock()
	n := len(db.starts)
	db.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d starts recorded", n)
	}
	if code, body := call(t, "POST", u+"/l-2/test", sharedToken, `{"repo":"acme/app"}`); code != http.StatusInternalServerError || !strings.Contains(body, "add it again") {
		t.Fatalf("a secret that can't be opened: %d %s", code, body)
	}
}

// Renew and release with a claim the caller holds are checked for a stopped
// run under the claim's name, whatever the body says, and a claim that
// can't be read refuses them rather than skipping the check (#2723).
func TestStopRunRenewReleaseUseTheClaim(t *testing.T) {
	t.Parallel()

	app, api, db, _ := stopServer(t)
	key := agentToken(t, app, "acme/app")
	code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b1-s-00000000a1","task":"fix-a","paths":["a.go"]}`)
	var res route.Result
	decodeJSON(t, body, &res)
	if code != http.StatusOK || res.Lease == nil {
		t.Fatalf("claim: %d %s", code, body)
	}
	// The stop is saved, but the claim is still held (as when a claim was
	// saved just before it).
	db.smu.Lock()
	db.stopped = map[string]string{callInKey("acme/app", "s-00000000a1"): "octo"}
	db.smu.Unlock()
	for _, path := range []string{"/renew", "/release"} {
		// The body names another run, or nothing: the claim's name counts.
		for _, b := range []string{`{"lease_id":"` + res.Lease.ID + `"}`, `{"lease_id":"` + res.Lease.ID + `","repo":"acme/app","agent":"b2"}`} {
			code, body := call(t, "POST", api+path, key, b)
			if code != http.StatusForbidden || !strings.Contains(body, "Stopped by a person") {
				t.Fatalf("%s with %s: %d %s", path, b, code, body)
			}
		}
	}

	// The claims can't be read (nothing was held before they went down):
	// the call is refused, not checked under the body's name.
	app, api, _, _ = stopServer(t)
	key = agentToken(t, app, "acme/app")
	if err := app.Router.Leases.UseBackend(downLeases{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/renew", "/release"} {
		code, body := call(t, "POST", api+path, key, `{"lease_id":"L-unread","repo":"acme/app","agent":"b2"}`)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, msgStopUnread) {
			t.Fatalf("%s with unreadable claims: %d %s", path, code, body)
		}
	}
}

// Call-in workers stop once the queue has been empty for a while, and the
// next call-in starts one again: idle workers kept their Server, and its
// whole guide, in memory for good (CI's -race run ran out of memory,
// 2026-11-21).
func TestCallInWorkersStopWhenIdle(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	c := &app.Launch.callIns
	c.idleFor = 20 * time.Millisecond
	ch := handledCallIns(app)
	workers := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.workers
	}
	waitNone := func() {
		t.Helper()
		waitUntil(t, "the call-in workers to stop", func() bool { return workers() == 0 })
	}

	app.noteCallIn("acme/app", "builder-s-aaaa111111")
	waitCallIn(t, ch, "acme/app s-aaaa111111")
	if n := workers(); n < 1 || n > callInWorkers {
		t.Fatalf("workers after a call-in: %d", n)
	}
	waitNone()

	app.noteCallIn("acme/app", "builder-s-bbbb222222")
	waitCallIn(t, ch, "acme/app s-bbbb222222")
	waitNone()
}

// sharedLevelDB is the fake launcher store with starts read in every
// repository and the broken state of a launcher at a level, as store.DB has.
type sharedLevelDB struct {
	*fakeLaunchers
	sharedAsked int
}

func (d *sharedLevelDB) SharedStarts(_ context.Context, ids []string, since time.Time) ([]launcher.Start, error) {
	d.fakeLaunchers.mu.Lock()
	defer d.fakeLaunchers.mu.Unlock()
	d.sharedAsked++
	var out []launcher.Start
	for _, s := range d.starts {
		for _, id := range ids {
			if s.LauncherID == id && !s.At.Before(since) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func (d *sharedLevelDB) SetSharedBroken(_ context.Context, id, reason string) (bool, error) {
	d.fakeLaunchers.mu.Lock()
	defer d.fakeLaunchers.mu.Unlock()
	l, ok := d.saved[id]
	if !ok || l.Level == "" || l.Broken == reason {
		return false, nil
	}
	l.Broken = reason
	d.saved[id] = l
	return true, nil
}

// A Test of a launcher set at an organization counts the starts of every
// repository against its hourly limit, and says when it can run again.
func TestTestOfASharedLauncherKeepsTheSharedLimit(t *testing.T) {
	t.Parallel()

	app, _, fake := launcherServer(t)
	db := &sharedLevelDB{fakeLaunchers: fake}
	app.Launch.Store = db
	now := app.Now()
	org := sealedLauncher(t, app, "l-1", "acme/app")
	org.Level, org.LevelKey, org.Host = launcher.LevelOrg, "github.com:1", "github.com"
	k, _ := app.Launch.Kinds.KindFor("pasted")
	kind := k.(*launcher.Fake)
	kind.Limit = 2
	// Two starts in the last hour, both made for another repository.
	fake.starts = []launcher.Start{
		sentStart("acme/web", "s-1111111111", "l-1", now.Add(-40*time.Minute)),
		sentStart("acme/web", "s-2222222222", "l-1", now.Add(-10*time.Minute)),
	}
	_, _, terr := app.startTest(context.Background(), org, org.Role)
	if terr == nil || terr.status != http.StatusTooManyRequests || terr.retryAfter < 1 || len(kind.Calls()) != 0 {
		t.Fatalf("test past the shared limit: %+v, %d calls", terr, len(kind.Calls()))
	}
	// The oldest start is 40 minutes old: it frees a place in 20 minutes.
	if terr.retryAfter < 19*60 || terr.retryAfter > 20*60 {
		t.Fatalf("retry after %d seconds, want about 1200", terr.retryAfter)
	}
}

// A good Test call-in from a launcher set at an organization clears its
// broken state at once, for every repository.
func TestSharedTestCallInClearsBroken(t *testing.T) {
	t.Parallel()

	app, _, fake := launcherServer(t)
	db := &sharedLevelDB{fakeLaunchers: fake}
	app.Launch.Store = db
	org := sealedLauncher(t, app, "l-1", "acme")
	org.Level, org.LevelKey, org.Host = launcher.LevelOrg, "github.com:1", "github.com"
	org.Broken = launcher.BrokenReason
	fake.saved["l-1"] = org
	fake.starts = []launcher.Start{{ID: "s-1111111111", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: testRule, At: app.Now(), Result: launcher.ResultSent}}

	if err := app.launcherHealth(context.Background(), "acme/app", "s-1111111111"); err != nil {
		t.Fatal(err)
	}
	if got := fake.saved["l-1"].Broken; got != "" {
		t.Fatalf("still broken: %q", got)
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || evs[0].Kind != events.LauncherFixed || evs[0].Launcher != "l-1" {
		t.Fatalf("events %+v, want one launcher_fixed for l-1", evs)
	}
	// A start that isn't a Test changes nothing.
	org.Broken = launcher.BrokenReason
	fake.saved["l-1"] = org
	fake.starts[0].Rule = ""
	if err := app.launcherHealth(context.Background(), "acme/app", "s-1111111111"); err != nil || fake.saved["l-1"].Broken == "" {
		t.Fatalf("a non-Test call-in cleared it: %v", err)
	}
}

// A worker that takes a call-in at once must never finish it before it is
// counted (a negative WaitGroup counter panicked the whole test binary),
// and a call-in dropped on a full queue must not stay counted.
func TestCallInCountedBeforeWorkerTakesIt(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	for i := range 300 {
		app.noteCallIn("acme/app", "builder-s-"+strings.Repeat("a", 4)+strconv.Itoa(100000+i))
	}
	app.Launch.callIns.inflight.Wait()
}

func TestDroppedCallInIsNotCounted(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	c := &app.Launch.callIns
	c.once.Do(func() { c.queue = make(chan callIn) }) // no room, no workers
	app.noteCallIn("acme/app", "builder-s-zzzz999999")
	c.inflight.Wait() // a dropped call-in is no longer counted
}
