package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

func writeAgentUsers(t *testing.T, au agentUsers, mode os.FileMode) {
	t.Helper()
	old, oldOwner := agentUsersRoot, agentUsersOwner
	t.Cleanup(func() { agentUsersRoot, agentUsersOwner = old, oldOwner })
	agentUsersRoot, agentUsersOwner = t.TempDir(), os.Getuid()
	dir := filepath.Join(agentUsersRoot, agentUsersDir)
	os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(au)
	p := filepath.Join(dir, "agents-"+au.Worker+".json")
	if err := os.WriteFile(p, b, mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, mode)
}

// #654: the worker reads its agent users only from a file that names them
// for it and that only root can change; a broken one stops the worker (the
// admin meant agents to run separately), a missing one is a plain install.
func TestLoadAgentUsers(t *testing.T) {
	good := agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}
	writeAgentUsers(t, good, 0o644)
	if au, err := loadAgentUsers("alice"); err != nil || au == nil || *au != good {
		t.Fatalf("%+v %v", au, err)
	}
	if au, err := loadAgentUsers("bob"); err != nil || au != nil {
		t.Fatalf("no file for bob: %+v %v", au, err)
	}
	// #2499: a planner user is read when there is one; a file without
	// one (an older setup) still loads.
	withPlanner := good
	withPlanner.Planner = "mpa-planner"
	writeAgentUsers(t, withPlanner, 0o644)
	if au, err := loadAgentUsers("alice"); err != nil || au == nil || *au != withPlanner {
		t.Fatalf("with a planner: %+v %v", au, err)
	}
	writeAgentUsers(t, good, 0o644)
	for name, c := range map[string]struct {
		au   agentUsers
		mode os.FileMode
	}{
		"writable by others": {good, 0o666},
		"another worker":     {agentUsers{Worker: "alice", Builder: "x", Reviewer: "mpa-reviewer", Runner: agentRunner}, 0o644},
		"relative runner":    {agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: "mergepace"}, 0o644},
		"roles swapped":      {agentUsers{Worker: "alice", Builder: "mpa-reviewer", Reviewer: "mpa-builder", Runner: agentRunner}, 0o644},
		"planner is builder": {agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Planner: "mpa-builder", Runner: agentRunner}, 0o644},
	} {
		writeAgentUsers(t, c.au, c.mode)
		if au, err := loadAgentUsers("alice"); err == nil || au != nil || !strings.Contains(err.Error(), setupCmd(os.Executable, "")) {
			t.Errorf("%s: %+v %v", name, au, err)
		}
	}
}

// #1067: a file root doesn't own isn't trusted, and an account the worker
// can't tell doesn't quietly mean "no agent users" when there are some.
func TestLoadAgentUsersOwnerAndAccount(t *testing.T) {
	oldOwner := agentUsersOwner
	t.Cleanup(func() { agentUsersOwner = oldOwner })
	good := agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}
	writeAgentUsers(t, good, 0o644)
	agentUsersOwner = os.Getuid() + 1 // someone else, as root would be
	if au, err := loadAgentUsers("alice"); err == nil || au != nil || !strings.Contains(err.Error(), "isn't trusted") {
		t.Fatalf("owned by another user: %+v %v", au, err)
	}
	agentUsersOwner = os.Getuid()
	alice := func() (*user.User, error) { return &user.User{Username: "alice"}, nil }
	if au, err := agentUsersFor(alice); err != nil || au == nil || *au != good {
		t.Fatalf("alice: %+v %v", au, err)
	}
	unknown := func() (*user.User, error) { return nil, errors.New("user: unknown userid 4242") }
	if au, err := agentUsersFor(unknown); err == nil || au != nil || !strings.Contains(err.Error(), "can't tell which account") || !strings.Contains(err.Error(), "setup --agent-user") {
		t.Fatalf("unknown account with agent users set up: %+v %v", au, err)
	}
	// No agent users on this computer: a plain install, whoever this is.
	agentUsersRoot = t.TempDir()
	if au, err := agentUsersFor(unknown); err != nil || au != nil {
		t.Fatalf("plain install: %+v %v", au, err)
	}
}

// The worker checks each role's agent user through sudo and the runner
// before taking work, naming its keys; a failed check says how to fix it.
func TestCheckAgentUser(t *testing.T) {
	old, oldDir := runCheck, keyDir
	t.Cleanup(func() { runCheck, keyDir = old, oldDir })
	dir := t.TempDir()
	keyDir = func() (string, error) { return dir, nil }
	var got []string
	var fail error
	runCheck = func(_ context.Context, argv []string) error { got = argv; return fail }
	au := &agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Planner: "mpa-planner", Runner: agentRunner}
	if err := checkAgentUser(context.Background(), au, "reviewer"); err != nil {
		t.Fatal(err)
	}
	bk, _ := keyPath("builder")
	rk, _ := keyPath("reviewer")
	pk, _ := keyPath("planner")
	// #2499: the planner's key is one of the paths no agent user may open.
	want := []string{"sudo", "-n", "-H", "-u", "mpa-reviewer", "--", agentRunner, "agent-check", "--worker-uid", strconv.Itoa(os.Getuid()), "--", dir, bk, rk, pk}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("check ran %q\nwant %q", got, want)
	}
	// #2499: a planner is checked as its own user.
	if err := checkAgentUser(context.Background(), au, "planner"); err != nil || got[4] != "mpa-planner" {
		t.Fatalf("planner checked as %q: %v", got, err)
	}
	// Agent users an older setup made have no planner user: the planner
	// is refused, never checked (or run) as another user, and the error
	// says the one command to run.
	older := &agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}
	got = nil
	if err := checkAgentUser(context.Background(), older, "planner"); err == nil || got != nil || !strings.Contains(err.Error(), setupCmd(os.Executable, "mpa")) {
		t.Fatalf("older setup, planner: %v (ran %q)", err, got)
	}
	if older.forRole("planner") != "" {
		t.Fatal("a planner without its own user borrows another")
	}
	if err := checkAgentUser(context.Background(), older, "builder"); err != nil {
		t.Fatalf("older setup, builder: %v", err)
	}
	fail = io.ErrUnexpectedEOF
	if err := checkAgentUser(context.Background(), au, "builder"); err == nil || !strings.Contains(err.Error(), "run as mpa-builder") || !strings.Contains(err.Error(), setupCmd(os.Executable, "mpa")) {
		t.Fatalf("failed check: %v", err)
	}
	if !strings.Contains(separationLine(au, []string{"builder", "reviewer"}, "https://mp.example.com"), "builder agents as mpa-builder, reviewer agents as mpa-reviewer") ||
		!strings.Contains(separationLine(nil, []string{"builder"}, "https://mp.example.com"), "could read this worker's keys") {
		t.Fatal("start line")
	}
}

// agent-check refuses root and the worker's own account, and any path it
// can open.
func TestAgentCheck(t *testing.T) {
	open := filepath.Join(t.TempDir(), "readable")
	os.WriteFile(open, []byte("x"), 0o644)
	missing := filepath.Join(t.TempDir(), "missing")
	if err := runAgentCheck([]string{"--worker-uid", strconv.Itoa(os.Getuid()), "--", missing}, io.Discard); err == nil || !strings.Contains(err.Error(), "root or the worker's own account") {
		t.Fatalf("as the worker itself: %v", err)
	}
	if os.Getuid() == 0 {
		if err := runAgentCheck([]string{"--worker-uid", "12345", "--", missing}, io.Discard); err == nil {
			t.Fatal("agent-check passed as root")
		}
		return
	}
	if err := runAgentCheck([]string{"--worker-uid", "12345", "--", missing}, io.Discard); err != nil {
		t.Fatalf("a path it can't open: %v", err)
	}
	if err := runAgentCheck([]string{"--worker-uid", "12345", "--", missing, open}, io.Discard); err == nil || !strings.Contains(err.Error(), open) {
		t.Fatalf("a path it can open: %v", err)
	}
}

// #654: with an agent user, the start runs through sudo as that user, via
// the runner, with only the start's variables, in no folder of the
// worker's; the wait says the agents run separately.
func TestWorkRunsAsTheAgentUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent users are Linux only")
	}
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var argv, env []string
	var sudo bool
	var dir string
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, a, e []string, _ string, _ io.Writer) error {
		argv, env, sudo = a, e, throughSudo(ctx)
		dir, _ = ctx.Value(dirKey{}).(string)
		return nil
	})
	w.runAs, w.runner, w.clone = "mpa-builder", agentRunner, "https://git.example/{repo}.git"
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(argv, " ")
	if !strings.HasPrefix(line, "sudo -n -H -u mpa-builder -- "+agentRunner+" agent-run --start s-") ||
		!strings.Contains(line, " --repo acme/app --clone https://git.example/{repo}.git --git -- sh -c ./a --std") || !sudo || dir != "" {
		t.Fatalf("argv %q sudo %v dir %q", argv, sudo, dir)
	}
	if e := strings.Join(env, "\n"); !strings.Contains(e, "MERGEPACE_TOKEN=mpt_START") || strings.Contains(e, "mpt_WORKER") {
		t.Fatalf("env %q", env)
	}
}

// A stopped start through sudo is stopped with SIGTERM to sudo, which
// passes it on (the worker may not kill another user's processes).
func TestRunAgentThroughSudoStopsWithSIGTERM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent users are Linux only")
	}
	ctx, cancel := context.WithCancel(withSudo(context.Background()))
	marker := filepath.Join(t.TempDir(), "term")
	// The agent says "ready" once its trap is set; the run is stopped then,
	// not after a timer.
	ready := make(chan struct{})
	var once sync.Once
	out := writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "ready") {
			once.Do(func() { close(ready) })
		}
		return len(p), nil
	})
	go func() { <-ready; cancel() }()
	err := runAgent(ctx, []string{"sh", "-c", `trap 'echo term > ` + marker + `; exit 0' TERM; echo ready; while :; do sleep 0.05; done`}, os.Environ(), "", out)
	if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) != "term" {
		t.Fatalf("the run didn't get SIGTERM: %v", err)
	}
}

// #654: a reviewer slot never takes the review of a pull request a builder
// slot of the same process worked on: the offer isn't acknowledged, and a
// peek's list leaves it out. Waits say whether agents run separately.
func TestReviewerSkipsItsOwnBuildersPR(t *testing.T) {
	var mu sync.Mutex
	var acks int
	var agents string
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			mu.Lock()
			agents = r.URL.Query().Get("agents")
			mu.Unlock()
			io.WriteString(w, `{"start":{"start_id":"s-0000abcd","repo":"Acme/App","tier":"standard","pr":12}}`)
		case "/api/v1/work/ack":
			mu.Lock()
			acks++
			mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","tier":"standard","pr":12}`)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	old := ownSkipPause
	t.Cleanup(func() { ownSkipPause = old })
	ownSkipPause = time.Millisecond
	own := &ownPRs{}
	b := newTestWorker(f, srv, "builder", func(context.Context, []string, []string, string, io.Writer) error { return nil })
	b.own = own
	// A builder start for #12 (fix what a review asked for).
	if err := b.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000abce", "standard", startWhy{rule: "changes", prs: []int{12}}); err != nil {
		t.Fatal(err)
	}
	r := newTestWorker(f, srv, "reviewer", nil)
	r.own, r.separate = own, true
	if o, err := r.waitOffer(context.Background()); o != nil || err != nil || acks != 0 {
		t.Fatalf("reviewer took its own builder's PR: %v %v acks %d", o, err, acks)
	}
	if agents != "separate" {
		t.Fatalf("wait said agents=%q", agents)
	}
	r.separate = false
	r.own = &ownPRs{}
	if o, err := r.waitOffer(context.Background()); o == nil || err != nil || acks != 1 || agents != "same" {
		t.Fatalf("another process's reviewer: %v %v acks %d agents %q", o, err, acks, agents)
	}
	// A peek listing only #12 is no work for this process's reviewer.
	f.peek = `{"work":true,"prs":[12]}`
	r.own = own
	ran := false
	r.run = func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil }
	if err := r.pass(context.Background()); err != nil || ran {
		t.Fatalf("peek: ran %v err %v", ran, err)
	}
}

func TestOwnPRsBounded(t *testing.T) {
	o := &ownPRs{}
	now := time.Now()
	for i := 1; i <= maxOwnPRs+10; i++ {
		o.add("acme/app", i, now.Add(time.Duration(i)*time.Second))
	}
	if len(o.at) != maxOwnPRs || o.has("acme/app", 1, now) || !o.has("ACME/app", maxOwnPRs+10, now) {
		t.Fatalf("held %d", len(o.at))
	}
	if o.has("acme/app", maxOwnPRs+10, now.Add(ownPRsKeep+time.Hour)) {
		t.Fatal("kept past ownPRsKeep")
	}
	var none *ownPRs
	none.add("a/b", 1, now)
	if none.has("a/b", 1, now) {
		t.Fatal("nil ownPRs")
	}
}

// The worker notices when the agents' root-owned copy isn't this program.
func TestRunnerDiffers(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	b, _ := os.ReadFile(self)
	same := filepath.Join(t.TempDir(), "same")
	os.WriteFile(same, b, 0o755)
	other := filepath.Join(t.TempDir(), "other")
	os.WriteFile(other, []byte("older"), 0o755)
	if runnerDiffers(same) || !runnerDiffers(other) || runnerDiffers(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("runnerDiffers")
	}
}

// #654, #1067: the main case. A builder slot takes task #7 and its agent
// opens a new pull request (#13), which the worker never learns the number
// of. A reviewer slot of the same process offered #13 with its tasks
// ("#7") leaves the offer unacknowledged; an offer that doesn't say them
// (an older server) is left too, while the builder's task is recent. One
// whose offer says other tasks but whose start_info says #7 ends without
// running the agent. A peek's list leaves out a pull request for #7, or
// every one when the peek doesn't say their tasks.
func TestReviewerSkipsAPullForItsBuildersTask(t *testing.T) {
	own := &ownPRs{}
	fb := &fakeWork{auth: map[string]string{}, work: true}
	bsrv := httptest.NewServer(fb.handler(t))
	defer bsrv.Close()
	b := newTestWorker(fb, bsrv, "builder", func(context.Context, []string, []string, string, io.Writer) error { return nil })
	b.own = own
	if err := b.pass(context.Background()); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var acks int
	offer := `{"start":{"start_id":"s-0000abcf","repo":"acme/app","tier":"standard","pr":13,"pr_tasks":["#7"]}}`
	fr := &fakeWork{auth: map[string]string{}, info: `{"why":{"rule":"review","pr":13,"pr_tasks":["#7"]},"role_text":"Review."}`}
	h := fr.handler(t)
	rsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			mu.Lock()
			io.WriteString(w, offer)
			mu.Unlock()
		case "/api/v1/work/ack":
			mu.Lock()
			acks++
			mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","tier":"standard","pr":13}`)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer rsrv.Close()
	setOffer := func(o string) { mu.Lock(); offer = o; mu.Unlock() }
	old := ownSkipPause
	t.Cleanup(func() { ownSkipPause = old })
	ownSkipPause = time.Millisecond
	ran := false
	r := newTestWorker(fr, rsrv, "reviewer", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	r.own = own
	if o, err := r.waitOffer(context.Background()); o != nil || err != nil || acks != 0 {
		t.Fatalf("the offer of #13 for #7 was taken: %v %v acks %d", o, err, acks)
	}
	setOffer(`{"start":{"start_id":"s-0000abcf","repo":"acme/app","tier":"standard","pr":13}}`)
	if o, err := r.waitOffer(context.Background()); o != nil || err != nil || acks != 0 {
		t.Fatalf("an offer that doesn't say its tasks was taken while a builder's task is recent: %v %v acks %d", o, err, acks)
	}
	// The offer says another task; start_info, asked after the ack, says #7.
	setOffer(`{"start":{"start_id":"s-0000abcf","repo":"acme/app","tier":"standard","pr":13,"pr_tasks":["#8"]}}`)
	o, err := r.waitOffer(context.Background())
	if o == nil || err != nil || acks != 1 {
		t.Fatalf("the offer of #13 for #8: %v %v acks %d", o, err, acks)
	}
	r.slots.release()
	if err := r.runStartWhy(context.Background(), o.repo, o.token, o.startID, o.tier, o.why); err != nil || ran {
		t.Fatalf("reviewed a pull request for its own builder's task: ran %v err %v", ran, err)
	}
	if !strings.Contains(strings.Join(fr.calls, " "), "/api/v1/work/end") {
		t.Fatalf("the start key wasn't ended: %v", fr.calls)
	}
	if o, err := r.waitOffer(context.Background()); o != nil || err != nil || acks != 1 {
		t.Fatalf("the next offer of #13 was taken: %v %v acks %d", o, err, acks)
	}
	// start_info doesn't answer and the offer said nothing of its tasks:
	// not reviewed while a builder's task is recent.
	fr.info = ""
	if err := r.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000abd0", "standard", startWhy{prs: []int{16}, lookup: true}); err != nil || ran {
		t.Fatalf("reviewed #16 without knowing its tasks: ran %v err %v", ran, err)
	}
	// Peek: #14 closes #7, so nothing runs; nor when the peek doesn't say.
	fr.peek = `{"work":true,"prs":[14],"pr_tasks":{"14":["#7"]}}`
	if err := r.pass(context.Background()); err != nil || ran {
		t.Fatalf("peek: ran %v err %v", ran, err)
	}
	fr.peek = `{"work":true,"prs":[15]}`
	if err := r.pass(context.Background()); err != nil || ran {
		t.Fatalf("peek that doesn't say the tasks: ran %v err %v", ran, err)
	}
	// A pull request for another task is reviewed.
	fr.peek = `{"work":true,"prs":[15],"pr_tasks":{"15":["#8"]}}`
	if err := r.pass(context.Background()); err != nil || !ran {
		t.Fatalf("peek of another task's pull request: ran %v err %v", ran, err)
	}
	// Once the builder's task isn't recent, a pull request whose tasks
	// aren't known is reviewed again (an older server).
	if own.hasRecentTask("acme/app", time.Now().Add(ownRecent+time.Minute)) || !own.hasRecentTask("acme/app", time.Now()) || own.hasRecentTask("acme/other", time.Now()) {
		t.Fatal("hasRecentTask")
	}
	if own.skipReview("acme/app", 17, nil, time.Now().Add(ownRecent+time.Minute)) || !own.skipReview("acme/app", 17, nil, time.Now()) {
		t.Fatal("skipReview with tasks not known")
	}
	if empty := []string{}; own.skipReview("acme/app", 17, &empty, time.Now()) {
		t.Fatal("skipReview of a pull request that closes no task")
	}
}

// #1067: a Mergepace task's ref comes back each time (mergepace:fix-main),
// so it is kept for ownReusedKeep only: the next fix of main is reviewed.
func TestOwnReusedTaskKeep(t *testing.T) {
	o := &ownPRs{}
	now := time.Now()
	o.addTask("acme/app", "mergepace:fix-main", now)
	o.addTask("acme/app", "#7", now)
	later := now.Add(ownReusedKeep + time.Hour)
	if !o.hasAnyTask("acme/app", []string{"mergepace:fix-main"}, now) || o.hasAnyTask("acme/app", []string{"mergepace:fix-main"}, later) {
		t.Fatal("mergepace:fix-main kept for its own time")
	}
	if !o.hasAnyTask("acme/app", []string{"#7"}, later) {
		t.Fatal("an issue's task kept for ownPRsKeep")
	}
}

func TestOwnTasks(t *testing.T) {
	o := &ownPRs{}
	now := time.Now()
	o.addTask("Acme/App", " #7 ", now)
	o.addTask("acme/app", "", now)
	if !o.hasAnyTask("acme/app", []string{"#1", "#7"}, now) || o.hasAnyTask("acme/other", []string{"#7"}, now) ||
		o.hasAnyTask("acme/app", []string{"", "#8"}, now) || o.hasAnyTask("acme/app", []string{"#7"}, now.Add(ownPRsKeep+time.Hour)) {
		t.Fatal("hasAnyTask")
	}
	if len(o.at) != 1 || o.has("acme/app", 7, now) {
		t.Fatalf("a task taken for a pull request: %v", o.at)
	}
	var none *ownPRs
	none.addTask("a/b", "#1", now)
	if none.hasAnyTask("a/b", []string{"#1"}, now) {
		t.Fatal("nil ownPRs")
	}
}

// #1119: with agent users, the worker checks the agent's install and
// sign-in as each of them through the runner; the least ready wins, a
// check it can't read counts as not installed, and an older runner that
// can't check says to update it, once, and changes nothing.
func TestAgentUserState(t *testing.T) {
	old := runAgentStateCheck
	t.Cleanup(func() { runAgentStateCheck = old })
	answers := map[string]struct {
		out string
		err error
	}{}
	var ran [][]string
	var mu sync.Mutex // the roles are checked at the same time
	runAgentStateCheck = func(_ context.Context, argv []string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, argv)
		a := answers[argv[4]] // sudo -n -H -u <user>
		return a.out, a.err
	}
	au := &agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}
	a, _ := agentpkg.For("claude")
	roles := []string{"builder", "reviewer"}
	var out bytes.Buffer
	var once sync.Once
	var who []string
	keyed := false
	state := func() string {
		var st string
		st, who = agentUserState(context.Background(), au, roles, a, keyed, &out, &once)
		return st
	}

	answers["mpa-builder"] = struct {
		out string
		err error
	}{"state: ready\n", nil}
	answers["mpa-reviewer"] = answers["mpa-builder"]
	if st := state(); st != "" || who != nil {
		t.Fatalf("both ready: %q %v", st, who)
	}
	want := []string{"sudo", "-n", "-H", "-u", "mpa-reviewer", "--", agentRunner, "agent-check", "--worker-uid", strconv.Itoa(os.Getuid()), "--agent", "claude"}
	if len(ran) != 2 || !(strings.Join(ran[0], " ") == strings.Join(want, " ") || strings.Join(ran[1], " ") == strings.Join(want, " ")) {
		t.Fatalf("ran %q\nwant %q", ran, want)
	}
	answers["mpa-reviewer"] = struct {
		out string
		err error
	}{"state: not_signed_in\n", nil}
	if st := state(); st != agentNotSignedIn || !slices.Equal(who, []string{"mpa-reviewer"}) {
		t.Fatalf("reviewer not signed in: %q %v, want only mpa-reviewer named", st, who)
	}
	answers["mpa-builder"] = struct {
		out string
		err error
	}{"sudo: a password is required\n", errors.New("exit status 1")}
	if st := state(); st != agentNotInstalled || !slices.Equal(who, []string{"mpa-builder"}) {
		t.Fatalf("a failed check: %q %v, want not installed for mpa-builder", st, who)
	}
	answers["mpa-builder"] = struct {
		out string
		err error
	}{"state: maybe\n", nil}
	if st := state(); st != agentNotInstalled {
		t.Fatalf("an answer it can't read: %q, want not installed", st)
	}
	old2 := struct {
		out string
		err error
	}{"flag provided but not defined: -agent\nUsage of agent-check:\n", errors.New("exit status 2")}
	answers["mpa-builder"], answers["mpa-reviewer"] = old2, old2
	if st := state(); st != "" || state() != "" {
		t.Fatalf("an older runner: %q, want as before (unchecked)", st)
	}
	if n := strings.Count(out.String(), "can't check that Claude Code is signed in"); n != 1 || !strings.Contains(out.String(), setupCmd(os.Executable, "mpa")) {
		t.Fatalf("said %d times: %q", n, out.String())
	}
	// #5843: with the agent's API key passed to the agent users, not being
	// signed in as one doesn't count; not being installed still does.
	keyed = true
	answers["mpa-builder"] = struct {
		out string
		err error
	}{"state: ready\n", nil}
	answers["mpa-reviewer"] = struct {
		out string
		err error
	}{"state: not_signed_in\n", nil}
	if st := state(); st != "" || who != nil {
		t.Fatalf("keyed, reviewer not signed in: %q %v, want ready", st, who)
	}
	answers["mpa-reviewer"] = struct {
		out string
		err error
	}{"state: not_installed\n", nil}
	if st := state(); st != agentNotInstalled || !slices.Equal(who, []string{"mpa-reviewer"}) {
		t.Fatalf("keyed, reviewer not installed: %q %v", st, who)
	}
}

func TestAgentRunDirSweepsOldStarts(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	base := (&workCmd{}).workBase()
	if !strings.HasPrefix(base, cache) {
		t.Skipf("the cache folder is %s, not the test's", base)
	}
	old := filepath.Join(base, startDirPrefix("s-0a1b2c3d4e")+"1")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-staleStartDir - time.Minute)
	os.Chtimes(old, past, past)
	dir, err := agentRunDir(context.Background(), "", "a/b", "s-ffffffffff")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("an old start folder was left")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("the new start's folder is gone")
	}
}

// #5843: with the agent's API key passed to the agent users, a start goes
// to the runner with --key-env naming the variable and the key as the first
// line of its input, never in its arguments, the worker's output or a call
// to the server. Without the key set any more, nothing runs.
func TestWorkPassesTheAgentKeyToTheAgentUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent users are Linux only")
	}
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	t.Setenv(name, sampleAgentKey)
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var argv []string
	var stdin string
	ran := 0
	w := newTestWorker(f, srv, "builder", func(_ context.Context, a, _ []string, in string, _ io.Writer) error {
		argv, stdin = a, in
		ran++
		return nil
	})
	var out bytes.Buffer
	w.out = &out
	w.runAs, w.runner, w.keyEnv = "mpa-builder", agentRunner, name
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(argv, " ")
	if !strings.Contains(line, " --key-env "+name+" -- sh -c ./a --std") || strings.Contains(line, sampleAgentKey) {
		t.Fatalf("argv %q", argv)
	}
	if !strings.HasPrefix(stdin, sampleAgentKey+"\n") {
		t.Fatalf("the key isn't the first line of the runner's input")
	}
	sent, _ := json.Marshal([]any{f.sent, f.auth, f.calls})
	if strings.Contains(out.String(), sampleAgentKey) || strings.Contains(string(sent), sampleAgentKey) {
		t.Fatalf("the key was shown or sent:\n%s\n%s", out.String(), sent)
	}
	t.Setenv(name, "")
	if err := w.pass(context.Background()); err == nil || !strings.Contains(err.Error(), name+" isn't set any more") || ran != 1 {
		t.Fatalf("key gone: %v, ran %d", err, ran)
	}
}

// #5843: the runner reads the key from the first line of its input when
// told to, and refuses to run without one; it gives the agent the key in
// that variable only, and takes no variable but an agent's key variable.
func TestAgentRunKeyInput(t *testing.T) {
	t.Parallel()
	key, prompt, err := readAgentRunInput(strings.NewReader(sampleAgentKey+"\nthe task\nline 2"), true)
	if err != nil || key != sampleAgentKey || string(prompt) != "the task\nline 2" {
		t.Fatalf("keyed: %q %q %v", key, prompt, err)
	}
	key, prompt, err = readAgentRunInput(strings.NewReader(sampleAgentKey+"\nthe task"), false)
	if err != nil || key != "" || string(prompt) != sampleAgentKey+"\nthe task" {
		t.Fatalf("not keyed: %q %q %v", key, prompt, err)
	}
	for _, in := range []string{"", "no newline", "\nthe task", "  \nthe task", strings.Repeat("k", maxAgentKey+1) + "\nthe task"} {
		if _, _, err := readAgentRunInput(strings.NewReader(in), true); err == nil || strings.Contains(err.Error(), "the task") || strings.Contains(err.Error(), "no newline") {
			t.Errorf("input %.20q: %v, want refused without echoing it", in, err)
		}
	}
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	base := []string{"MERGEPACE_TOKEN=mpt_START", "HOME=/home/a"}
	env := agentRunEnv(base, "/home/a/bin", "/tmp/p", name, sampleAgentKey, nil)
	if !slices.Equal(env, []string{"MERGEPACE_TOKEN=mpt_START", "HOME=/home/a", "PATH=/home/a/bin", "MERGEPACE_PROMPT_FILE=/tmp/p", name + "=" + sampleAgentKey}) || len(base) != 2 {
		t.Fatalf("env %q", env)
	}
	if env := agentRunEnv(base, "/p", "/f", "", "", nil); len(env) != 4 {
		t.Fatalf("no key: %q", env)
	}
	for _, ad := range agentpkg.All() {
		if k := ad.Setup().KeyEnv; k != "" && !isAgentKeyEnv(k) {
			t.Errorf("%s's %s refused", ad.Name(), k)
		}
	}
	for _, bad := range []string{"", "PATH", "LD_PRELOAD", "MERGEPACE_TOKEN", strings.ToLower(name)} {
		if isAgentKeyEnv(bad) {
			t.Errorf("%q taken as a key variable", bad)
		}
	}
	if err := runAgentRun([]string{"--start", "s-1", "--repo", "a/b", "--key-env", "LD_PRELOAD", "--", "true"}); err == nil || !strings.Contains(err.Error(), "not by hand") {
		t.Fatalf("another variable: %v", err)
	}
}

// #5843: the key goes to the agent users only through a runner of this
// version; an older one can't take it, and the worker says so.
func TestRunnerKeyEnv(t *testing.T) {
	t.Parallel()
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	au := &agentUsers{Worker: "alice", Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}
	set := func(k string) string {
		if k == name {
			return sampleAgentKey
		}
		return ""
	}
	unset := func(string) string { return "" }
	var out bytes.Buffer
	if k := runnerKeyEnv(a, au, false, set, &out); k != name || out.Len() != 0 {
		t.Fatalf("same runner: %q %q", k, out.String())
	}
	if k := runnerKeyEnv(a, au, false, unset, &out); k != "" {
		t.Fatalf("no key: %q", k)
	}
	if k := runnerKeyEnv(a, au, true, set, &out); k != "" || !strings.Contains(out.String(), "Until then the API key in "+name+" doesn't reach the agent users") || strings.Contains(out.String(), sampleAgentKey) {
		t.Fatalf("older runner: %q %q", k, out.String())
	}
	out.Reset()
	if runnerKeyEnv(nil, au, true, set, &out); strings.Contains(out.String(), "API key") || !strings.Contains(out.String(), "isn't this version") {
		t.Fatalf("older runner, no adapter: %q", out.String())
	}
}

// #6587: the runner gives an adapter's command that adapter's variables,
// found by its program name, and any other command none.
func TestRunnerAdapterEnv(t *testing.T) {
	t.Parallel()
	if got := runnerAdapterEnv([]string{"claude", "-p", "--", "task"}); got["ENABLE_CLAUDEAI_MCP_SERVERS"] != "false" {
		t.Errorf("claude: %v", got)
	}
	for _, argv := range [][]string{nil, {"sh", "-c", "claude -p"}, {"codex", "exec"}} {
		if got := runnerAdapterEnv(argv); len(got) != 0 {
			t.Errorf("%q: %v", argv, got)
		}
	}
}
