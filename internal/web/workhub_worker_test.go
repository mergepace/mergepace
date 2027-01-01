package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// #1073: the Connect page lists each waiting worker with who its agents
// run as, as its last wait said.
func TestWaitingWorkersSayWhoAgentsRunAs(t *testing.T) {
	t.Parallel()

	app, _, _ := workHubServer(t)
	h := &app.hub
	h.mu.Lock()
	h.init()
	h.perRepo = map[string]map[string]*waiter{"acme/app": {
		"n1": {key: agenttoken.Claims{Nonce: "n1", Role: "builder"}},
		"n2": {key: agenttoken.Claims{Nonce: "n2", Role: "reviewer"}},
		"n3": {key: agenttoken.Claims{Nonce: "n3", Role: "builder"}, ended: true},
	}}
	h.noteAgents("n1", agentsSeparate)
	h.noteAgents("n2", agentsSame)
	h.mu.Unlock()
	got := app.waitingWorkers("Acme/App")
	if len(got) != 2 || got[0].Role != "builder" || !strings.Contains(got[0].Users, "separate users") || got[1].Role != "reviewer" || !strings.Contains(got[1].Users, "own user") {
		t.Fatalf("waiting workers: %+v", got)
	}
	if app.waitingWorkers("other/x") != nil {
		t.Fatal("workers of another repository listed")
	}
}

// #1071: a worker whose agent isn't signed in keeps its wait open but gets
// no offer and isn't counted as connected; the Connect page says what to
// run on its machine. Once it waits as ready, it gets the start.
func TestWaitAgentNotSignedIn(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	wtok, _ := worker(t, app, "builder")
	kind := workerKind{app}
	app.WaitLength = time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_state=not_signed_in&agent_name=claude", wtok)
	waiting(app, 1)
	if kind.Available("acme/app", "builder", "standard") {
		t.Fatal("a worker whose agent isn't signed in is available")
	}
	if got, _ := app.hub.connected("acme/app", app.Now()); len(got) != 0 {
		t.Fatalf("%d connected, want 0", len(got))
	}
	req := record(t, db, "s-0000abcd", "builder", time.Now())
	if out, _ := kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req); out.Result != launcher.ResultFailed {
		t.Fatalf("offered to it: %+v", out)
	}
	lines := app.waitingWorkers("acme/app")
	if len(lines) != 1 || lines[0].Agent != "Agent not signed in: it gets no work until it is." || lines[0].Run != "claude" ||
		lines[0].InContainer != "docker exec -it mergepace-worker claude" {
		t.Fatalf("lines %+v", lines)
	}
	if out := <-got; out["start"] != nil {
		t.Fatalf("the wait ended with %v", out)
	}

	// Not installed, an agent it doesn't know and a state it doesn't know.
	for _, c := range []struct{ state, name, agent, run string }{
		{"not_installed", "codex", "Agent not installed: it gets no work until it is.", "npm install -g @openai/codex"},
		{"not_installed", "nobody", "Agent not installed: it gets no work until it is.", ""},
		{"maybe", "claude", "Agent not signed in: it gets no work until it is.", "claude"},
	} {
		w := &waiter{key: c2claims("builder"), agentState: workerstate.Read(c.state), agentName: waitAgentName(c.name)}
		var l workerLine
		agentLine(&l, w)
		if l.Agent != c.agent || l.Run != c.run || w.ready() {
			t.Errorf("%s %s: %+v", c.state, c.name, l)
		}
	}
	if workerstate.Read("") != "" {
		t.Error("no state isn't ready")
	}

	// Ready again: it gets the start.
	app.WaitLength = 5 * time.Second
	got = waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	if lines := app.waitingWorkers("acme/app"); len(lines) != 1 || lines[0].Agent != "" {
		t.Fatalf("ready: %+v", lines)
	}
	req = record(t, db, "s-0000abce", "builder", time.Now())
	go kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req)
	if offer, _ := (<-got)["start"].(map[string]any); offer == nil || offer["start_id"] != "s-0000abce" {
		t.Fatalf("offer %v", offer)
	}
}

func c2claims(role string) agenttoken.Claims {
	return agenttoken.Claims{Nonce: "n-" + role, Role: role}
}

// #1119: a start kept for a lingering wait isn't given to that key's next
// wait when it says its agent isn't ready: it stays offered, and the sweep
// offers it to another worker that is.
func TestKeptStartWithheldFromNotReadyWait(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	atok, ac := worker(t, app, "builder")
	btok, _ := worker(t, app, "builder")
	req := record(t, db, "s-0000beef", "builder", time.Now())
	if ok, _ := db.OfferStart(context.Background(), req.Repo, req.StartID, "standard", time.Now()); !ok {
		t.Fatal("not offered")
	}
	// A's last wait ended with a free slot: it lingers, so the start is
	// kept for A's next wait.
	a := &waiter{key: ac, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true},
		got: make(chan *offer, 1), ended: true, lingerUntil: app.Now().Add(time.Minute)}
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.add(a)
	app.hub.mu.Unlock()
	if !app.offerStart(context.Background(), db, db.start(req.StartID)) {
		t.Fatal("not kept for the lingering wait")
	}
	app.hub.mu.Lock()
	kept := len(a.kept)
	app.hub.mu.Unlock()
	if kept != 1 {
		t.Fatalf("%d starts kept, want 1", kept)
	}

	// A waits again, its agent not signed in: it gets nothing, and the
	// start stays offered.
	app.WaitLength = time.Second
	if out := <-waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_state=not_signed_in&agent_name=claude", atok); out["start"] != nil || len(asList(out["starts"])) > 0 {
		t.Fatalf("a wait whose agent isn't ready got %v", out)
	}
	if st := db.start(req.StartID); st.Offer != launcher.OfferOffered || st.Holder != "" {
		t.Fatalf("after the not-ready wait: %+v", st)
	}

	// B waits, ready: the sweep offers it the start.
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", btok)
	kind := workerKind{app}
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	app.sweepWorkerStarts(context.Background())
	offer, _ := (<-got)["start"].(map[string]any)
	if offer == nil || offer["start_id"] != req.StartID {
		t.Fatalf("the sweep didn't offer the start to the ready worker: %v", offer)
	}
}

// asList is v as a JSON list (nil when it isn't one).
func asList(v any) []any { l, _ := v.([]any); return l }

// The worker lines and a start's outcome name the key's maker from memory
// only: a key not held here (made through another server copy, not read
// yet) shows as "this server", and nothing reads the database for it,
// even with the hub's lock held.
func TestWorkerLinesReadNoDatabase(t *testing.T) {
	t.Parallel()

	app := &Server{Issued: &agenttoken.Registry{}, Now: time.Now}
	db := &sharedKeys{rows: map[string]agenttoken.Issued{"n-other": {Nonce: "n-other", By: "octo"}}}
	if err := app.Issued.UseBackend(context.Background(), db, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := ackDetail("n-other", app); !strings.Contains(got, "this server") {
		t.Fatalf("outcome for a key not held: %q", got)
	}
	app.waitingWorkers("acme/app")
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.reads != 0 {
		t.Fatalf("%d database reads for display", db.reads)
	}
}

// #1572 item 3: whether a key that didn't confirm an offer is skipped
// follows the time the caller passes, as the other hold checks do.
func TestHubSkippedFollowsNow(t *testing.T) {
	t.Parallel()

	var h workHub
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.missed("k1", now)
	if !h.skipped("k1", now) {
		t.Fatal("a key that didn't confirm isn't skipped")
	}
	if h.skipped("k1", now.Add(31*time.Minute)) {
		t.Fatal("skipped past its wait: the time passed in isn't used")
	}
	if h.skipped("k2", now) {
		t.Fatal("a key that confirmed is skipped")
	}
}

// #1720: a wait ends in a start key that takes and changes work, so its
// maker's access is checked as for a write (#1677): while GitHub can't
// answer and the cached answer has expired, the wait is refused for now
// (503, try again), not answered from a kept answer up to an hour old,
// and not called a loss of access.
func TestWaitChecksMakerAsAWrite(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Launch.Store = &stateLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	app.WaitLength = 50 * time.Millisecond
	now := time.Now()
	app.Now = func() time.Time { return now }
	tok, c, err := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "rev", 5, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	wait := func() (int, map[string]any) { return getJSON(t, srv.URL+"/api/v1/work/wait", tok) }

	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	if st, out := wait(); st != http.StatusOK {
		t.Fatalf("maker with write: %d %v", st, out)
	}
	// GitHub can't answer: the cached answer counts while it lasts...
	h.mu.Lock()
	h.badPerm = "rev"
	h.mu.Unlock()
	now = now.Add(permTTL - time.Minute)
	if st, out := wait(); st != http.StatusOK {
		t.Fatalf("outage, cached answer: %d %v", st, out)
	}
	// ...then the wait is refused for now, though a read would still use
	// the kept answer.
	now = now.Add(2 * time.Minute)
	st, out := wait()
	if st != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(out["error"]), "Try again in a minute") {
		t.Fatalf("outage, cached answer expired: %d %v, want 503", st, out)
	}
	if ok, err := app.makerCanWrite(context.Background(), "rev", 5, "acme/app"); err != nil || !ok {
		t.Fatalf("a read during the outage: %v %v, want the kept answer", ok, err)
	}
	// Write access removed: refused for good.
	h.mu.Lock()
	h.badPerm, h.perm = "", "read"
	h.mu.Unlock()
	forgetPerms(app)
	if st, out := wait(); st != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "no longer has write access") {
		t.Fatalf("maker without write: %d %v", st, out)
	}
}

// On a hosted server, a worker launcher's secret is sealed with its
// organization's key; when that key can't be read, no worker launcher row
// is made (never one sealed with the server key in its place), and the
// wait still answers.
func TestWorkerLauncherSealsWithTheOrgKey(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	wtok, _ := worker(t, app, "builder")
	if st, out := getJSON(t, srv.URL+"/api/v1/work/wait?tiers=standard", wtok); st != http.StatusOK || out["start"] != nil {
		t.Fatalf("empty wait: %d %v", st, out)
	}
	rows := 0
	for _, l := range db.saved {
		if l.Kind != launcher.KindWorker {
			continue
		}
		rows++
		if len(l.Sealed) == 0 || l.Sealed[0] != 2 {
			t.Errorf("worker launcher %s not sealed with the organization's key: %x", l.ID, l.Sealed[:min(len(l.Sealed), 1)])
		}
		if _, err := app.Launch.Sealer.OpenContext(context.Background(), l.ID, l.Sealed); err != nil {
			t.Errorf("worker launcher %s: %v", l.ID, err)
		}
	}
	if rows != 1 || keys.byOrg["acme"] == "" {
		t.Fatalf("%d worker launcher rows, keys %v", rows, keys.byOrg)
	}

	// A copy that can't read the keys: the wait answers, no row is made.
	other, otherSrv, otherDB := workHubServer(t)
	other.Launch.Sealer.UseOrgKeys(&memOrgKeys{fail: true}, true)
	otok, _ := worker(t, other, "builder")
	if st, out := getJSON(t, otherSrv.URL+"/api/v1/work/wait?tiers=standard", otok); st != http.StatusOK || out["start"] != nil {
		t.Fatalf("empty wait without the key: %d %v", st, out)
	}
	for _, l := range otherDB.saved {
		if l.Kind == launcher.KindWorker {
			t.Fatalf("a worker launcher was made without the organization's key: %+v", l)
		}
	}
}

func TestWorkerTooOld(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		worker, server string
		old            bool
	}{
		{"v1.5.0", "v1.5.2", false},     // same minor
		{"v1.4.9", "v1.5.0", false},     // previous minor
		{"v1.3.9", "v1.5.0", true},      // two minors older
		{"v1.0.0", "v1.0.0", false},     // first minor: nothing before it
		{"v2.0.0", "v1.5.0", false},     // newer worker
		{"v1.9.0", "v2.0.0", true},      // older major
		{"unknown", "v1.5.0", false},    // dev build worker
		{"", "v1.5.0", false},           // older worker without the field
		{"v1.1.0", "unknown", false},    // dev build server
		{"v1.1.0", "", false},           // server without a version
		{"v1.1", "v1.5.0", false},       // not vX.Y.Z
		{"v1.1.0-rc1", "v1.5.0", false}, // not vX.Y.Z
	} {
		if got := workerTooOld(c.worker, c.server); got != c.old {
			t.Errorf("worker %q on server %q: %v, want %v", c.worker, c.server, got, c.old)
		}
	}
}

// A worker below the supported range is answered upgrade with the line to
// update it, gets no wait, and shows on the Agents screen; one in range
// waits as before and clears it.
func TestWaitAnswersUpgrade(t *testing.T) {
	t.Parallel()

	app, srv, _ := workHubServer(t)
	app.Commit = "v1.5.0"
	app.PublicURL = "https://mergepace.example.com"
	wtok, _ := worker(t, app, "builder")
	base := srv.URL + "/api/v1/work/wait?tiers=standard&version="

	st, out := getJSON(t, base+"v1.3.2", wtok)
	up, _ := out["upgrade"].(map[string]any)
	line, _ := up["line"].(string)
	if st != http.StatusOK || up == nil || up["version"] != "v1.5.0" || !strings.HasPrefix(line, "curl -fsSL https://mergepace.example.com/install ") || strings.Contains(line, "--code") {
		t.Fatalf("too old: %d %v", st, out)
	}
	if out["start"] != nil {
		t.Fatalf("a too-old worker got a start: %v", out)
	}
	if got := app.waitingWorkers("acme/app"); len(got) != 1 || !got[0].Update || got[0].UpdateLine != line || got[0].Role != "builder" {
		t.Fatalf("agents row: %+v", got)
	}

	// Supported versions, dev builds and no version: no upgrade, no row.
	for _, v := range []string{"v1.5.1", "v1.4.0", "unknown", ""} {
		st, out := getJSON(t, base+v, wtok)
		if st != http.StatusOK || out["upgrade"] != nil {
			t.Fatalf("version %q: %d %v", v, st, out)
		}
		for _, l := range app.waitingWorkers("acme/app") {
			if l.Update {
				t.Fatalf("version %q still shows Update: %+v", v, l)
			}
		}
	}
}

func TestOutdatedWorkersAreBounded(t *testing.T) {
	t.Parallel()

	var h workHub
	now := time.Now()
	for i := 0; i < outdatedMax+50; i++ {
		h.noteOutdated(string(rune('a'+i%26))+strings.Repeat("x", i), outdatedWorker{repos: []string{"acme/app"}, at: now.Add(time.Duration(i) * time.Second)}, now)
	}
	if len(h.outdated) != outdatedMax {
		t.Fatalf("%d remembered, want %d", len(h.outdated), outdatedMax)
	}
	if got := h.outdatedIn("acme/app", now.Add(outdatedFor+time.Hour)); len(got) != 0 {
		t.Fatalf("old entries listed: %d", len(got))
	}
}
