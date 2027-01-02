package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSetup is a machine for setup: users by name, the commands run, every
// path under a temporary root.
type fakeSetup struct {
	users map[string]*user.User
	ran   [][]string
	fail  string // a command that fails ("visudo", "useradd")
}

func (f *fakeSetup) sys(t *testing.T) setupSys {
	exe := filepath.Join(t.TempDir(), "mergepace")
	os.WriteFile(exe, []byte("binary"), 0o700)
	return setupSys{goos: "linux", euid: func() int { return 0 }, root: t.TempDir(), out: io.Discard,
		getenv: func(k string) string {
			if k == "SUDO_USER" {
				return "alice"
			}
			return ""
		},
		lookup: func(name string) (*user.User, error) {
			if u, ok := f.users[name]; ok {
				return u, nil
			}
			return nil, user.UnknownUserError(name)
		},
		exe: func() (string, error) { return exe, nil },
		run: func(argv ...string) error {
			f.ran = append(f.ran, argv)
			if argv[0] == f.fail {
				return errors.New(argv[0] + " failed")
			}
			if argv[0] == "useradd" {
				name := argv[len(argv)-1]
				f.users[name] = &user.User{Username: name, Uid: fmt.Sprint(990 + len(f.users))}
			}
			return nil
		}}
}

func newFakeSetup() *fakeSetup {
	return &fakeSetup{users: map[string]*user.User{"alice": {Username: "alice", Uid: "1000"}}}
}

// #654: setup makes one agent user per role, installs a root-owned runner,
// a sudoers drop-in checked by visudo that lets the worker's user run only
// the runner, only as those users, and the file the worker reads.
func TestSetupAgentUsers(t *testing.T) {
	f := newFakeSetup()
	sys := f.sys(t)
	if err := setupAgentUsers(sys, "mpa", ""); err != nil {
		t.Fatal(err)
	}
	var made []string
	var checked string
	for _, argv := range f.ran {
		switch argv[0] {
		case "useradd":
			made = append(made, argv[len(argv)-1])
			if !strings.Contains(strings.Join(argv, " "), "--user-group") {
				t.Errorf("useradd without its own group: %v", argv)
			}
		case "visudo":
			checked = argv[len(argv)-1]
		}
	}
	if strings.Join(made, " ") != "mpa-builder mpa-reviewer mpa-planner" {
		t.Fatalf("users made: %v", made)
	}
	if !strings.HasPrefix(checked, filepath.Join(sys.root, sudoersDir)) {
		t.Fatalf("visudo checked %q", checked)
	}
	b, err := os.ReadFile(filepath.Join(sys.root, sudoersDir, "mergepace-alice"))
	if err != nil {
		t.Fatal(err)
	}
	rules := string(b)
	for _, want := range []string{
		"alice ALL=(mpa-builder,mpa-reviewer,mpa-planner) NOPASSWD: " + agentRunner + " agent-run *, " + agentRunner + " agent-check *",
		`Defaults!` + agentRunner + ` env_keep += "MERGEPACE_URL MERGEPACE_TOKEN MERGEPACE_START_ID MERGEPACE_TIER MERGEPACE_REPO MERGEPACE_AGENT"`,
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("sudoers rule lacks %q:\n%s", want, rules)
		}
	}
	if strings.Contains(rules, "ALL=(ALL") || strings.Contains(rules, "root") || strings.Count(rules, "NOPASSWD") != 1 {
		t.Fatalf("sudoers rule wider than the runner as the agent users:\n%s", rules)
	}
	for path, mode := range map[string]os.FileMode{
		filepath.Join(sudoersDir, "mergepace-alice"): 0o440,
		agentRunner: 0o755,
		filepath.Join(agentUsersDir, "agents-alice.json"): 0o644,
	} {
		fi, err := os.Stat(filepath.Join(sys.root, path))
		if err != nil || fi.Mode().Perm() != mode {
			t.Fatalf("%s: %v, mode %v, want %v", path, err, fi.Mode().Perm(), mode)
		}
	}
	old, oldOwner := agentUsersRoot, agentUsersOwner
	t.Cleanup(func() { agentUsersRoot, agentUsersOwner = old, oldOwner })
	agentUsersRoot, agentUsersOwner = sys.root, os.Getuid()
	au, err := loadAgentUsers("alice")
	if err != nil || au == nil || au.Builder != "mpa-builder" || au.Reviewer != "mpa-reviewer" || au.Planner != "mpa-planner" || au.Runner != agentRunner {
		t.Fatalf("the worker reads %+v %v", au, err)
	}
	// #2499: each role runs as its own user, a planner never as the
	// builder's.
	for role, want := range map[string]string{"builder": "mpa-builder", "reviewer": "mpa-reviewer", "planner": "mpa-planner", "admin": ""} {
		if got := au.forRole(role); got != want {
			t.Errorf("forRole(%q) = %q, want %q", role, got, want)
		}
	}
	// Run again: the users are there, nothing is made twice.
	f.ran = nil
	if err := setupAgentUsers(sys, "mpa", ""); err != nil {
		t.Fatal(err)
	}
	for _, argv := range f.ran {
		if argv[0] == "useradd" {
			t.Fatalf("made a user again: %v", argv)
		}
	}
}

// Every refusal says what to do, and none leaves a sudoers rule behind.
func TestSetupAgentUsersRefuses(t *testing.T) {
	for _, c := range []struct {
		name, base, want string
		change           func(f *fakeSetup, s *setupSys)
	}{
		{"not linux", "mpa", "Linux only", func(_ *fakeSetup, s *setupSys) { s.goos = "darwin" }},
		{"not root", "mpa", "run sudo /usr/local/bin/mergepace setup --agent-user mpa from", func(_ *fakeSetup, s *setupSys) {
			s.euid = func() int { return 1000 }
			s.exe = func() (string, error) { return "/usr/local/bin/mergepace", nil }
		}},
		{"worker name sudo can't take", "mpa", "a name a sudo rule can't take", func(f *fakeSetup, s *setupSys) {
			f.users["al,ice"] = &user.User{Username: "al,ice", Uid: "1000"}
			s.getenv = func(string) string { return "al,ice" }
		}},
		{"worker name sudo reads as its own word (ALL)", "mpa", "isn't all capitals", func(f *fakeSetup, s *setupSys) {
			f.users["ALL"] = &user.User{Username: "ALL", Uid: "1000"}
			s.getenv = func(string) string { return "ALL" }
		}},
		{"worker name sudo reads as its own word (BOB_2)", "mpa", "isn't all capitals", func(f *fakeSetup, s *setupSys) {
			f.users["BOB_2"] = &user.User{Username: "BOB_2", Uid: "1000"}
			s.getenv = func(string) string { return "BOB_2" }
		}},
		{"worker name sudo reads as its own word (Defaults)", "mpa", "isn't all capitals", func(f *fakeSetup, s *setupSys) {
			f.users["Defaults"] = &user.User{Username: "Defaults", Uid: "1000"}
			s.getenv = func(string) string { return "Defaults" }
		}},
		{"worker name sudo reads as its own word (cmnd_alias)", "mpa", "isn't all capitals", func(f *fakeSetup, s *setupSys) {
			f.users["cmnd_alias"] = &user.User{Username: "cmnd_alias", Uid: "1000"}
			s.getenv = func(string) string { return "cmnd_alias" }
		}},
		{"no sudo user", "mpa", "from the account that runs the worker", func(_ *fakeSetup, s *setupSys) { s.getenv = func(string) string { return "" } }},
		{"root as sudo user", "mpa", "from the account that runs the worker", func(_ *fakeSetup, s *setupSys) { s.getenv = func(string) string { return "root" } }},
		{"worker is root under another name", "mpa", "is root under another name", func(f *fakeSetup, s *setupSys) {
			f.users["toor"] = &user.User{Username: "toor", Uid: "0"}
			s.getenv = func(string) string { return "toor" }
		}},
		{"bad name", "Bad Name", "can't be a user name", nil},
		{"too long", strings.Repeat("a", 24), "can't be a user name", nil},
		{"agent user is root", "mpa", "is root or the worker's own account", func(f *fakeSetup, _ *setupSys) {
			f.users["mpa-builder"] = &user.User{Username: "mpa-builder", Uid: "0"}
		}},
		{"agent user is the worker", "mpa", "is root or the worker's own account", func(f *fakeSetup, _ *setupSys) {
			f.users["mpa-reviewer"] = &user.User{Username: "mpa-reviewer", Uid: "1000"}
		}},
		{"planner's agent user is root", "mpa", "mpa-planner is root or the worker's own account", func(f *fakeSetup, _ *setupSys) {
			f.users["mpa-planner"] = &user.User{Username: "mpa-planner", Uid: "0"}
		}},
		{"visudo refuses", "mpa", "didn't pass visudo's check", func(f *fakeSetup, _ *setupSys) { f.fail = "visudo" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeSetup()
			sys := f.sys(t)
			if c.change != nil {
				c.change(f, &sys)
			}
			err := setupAgentUsers(sys, c.base, "")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if left, _ := os.ReadDir(filepath.Join(sys.root, sudoersDir)); len(left) != 0 {
				t.Fatalf("sudoers files left: %v", left)
			}
		})
	}
}

// #1067: names sudoers reads as its own words are refused; names that
// merely look like them are the accounts they name.
func TestOKWorkerName(t *testing.T) {
	for name, want := range map[string]bool{"alice": true, "Alice": true, "first.last": true, "All": true, "ALL": false, "A1": false, "Defaults": false, "DEFAULTS": false, "runas_alias": false, "_x": true, "al,ice": false, "": false} {
		if got := okWorkerName(name); got != want {
			t.Errorf("okWorkerName(%q) = %v, want %v", name, got, want)
		}
	}
}

// #654: sudo's #includedir skips files with a '.' in their name, so a
// worker account such as first.last gets a drop-in named first_last, and
// never replaces another worker's rule of the same file name.
func TestSetupDottedWorkerName(t *testing.T) {
	f := newFakeSetup()
	f.users["first.last"] = &user.User{Username: "first.last", Uid: "1001"}
	f.users["first_last"] = &user.User{Username: "first_last", Uid: "1002"}
	sys := f.sys(t)
	sys.getenv = func(string) string { return "first.last" }
	if err := setupAgentUsers(sys, "mpa", ""); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(sys.root, sudoersDir))
	if len(entries) != 1 || entries[0].Name() != "mergepace-first_last" || strings.ContainsAny(entries[0].Name(), ".~") {
		t.Fatalf("sudoers files: %v", entries)
	}
	b, _ := os.ReadFile(filepath.Join(sys.root, sudoersDir, "mergepace-first_last"))
	if !strings.Contains(string(b), "\nfirst.last ALL=(mpa-builder,mpa-reviewer,mpa-planner) NOPASSWD: ") {
		t.Fatalf("rule:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(sys.root, agentUsersDir, "agents-first.last.json")); err != nil {
		t.Fatal(err)
	}
	// Again for first.last: its own file is replaced.
	if err := setupAgentUsers(sys, "mpa", ""); err != nil {
		t.Fatal(err)
	}
	// first_last shares the file name: refused, first.last's rule kept.
	sys.getenv = func(string) string { return "first_last" }
	if err := setupAgentUsers(sys, "mpb", ""); err == nil || !strings.Contains(err.Error(), "another worker's rule") {
		t.Fatalf("first_last replacing first.last's rule: %v", err)
	}
	if b2, _ := os.ReadFile(filepath.Join(sys.root, sudoersDir, "mergepace-first_last")); string(b2) != string(b) {
		t.Fatalf("rule changed:\n%s", b2)
	}
}

// Every command a person is told to run names this program by its full
// path, since sudo's secure_path usually leaves out where it's installed.
func TestSetupCmd(t *testing.T) {
	abs := func() (string, error) { return "/home/al/.local/bin/mergepace", nil }
	if got := setupCmd(abs, "mpa"); got != "sudo /home/al/.local/bin/mergepace setup --agent-user mpa" {
		t.Fatal(got)
	}
	spaced := func() (string, error) { return "/home/al/my bin/mergepace", nil }
	if got := setupCmd(spaced, ""); got != "sudo '/home/al/my bin/mergepace' setup --agent-user <name>" {
		t.Fatal(got)
	}
	for _, exe := range []func() (string, error){nil, func() (string, error) { return "", errors.New("no") }, func() (string, error) { return "mergepace", nil }} {
		if got := setupCmd(exe, "mpa"); got != `sudo "$(command -v mergepace)" setup --agent-user mpa` {
			t.Fatal(got)
		}
	}
}

// fakeSetupServer answers a setup code like Mergepace: pending for
// pending polls, then answer (or an error body with status).
type fakeSetupServer struct {
	mu      sync.Mutex
	uses    int
	polls   int
	pending int
	status  int
	answer  string
	machine string
	code    string // the code it takes (default BCDF-GHJK)
}

func (f *fakeSetupServer) start(t *testing.T) *url.URL {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/cli/setup":
			f.uses++
			var req struct{ Code, Machine string }
			json.NewDecoder(r.Body).Decode(&req)
			if req.Code != cmpOrStr(f.code, "BCDF-GHJK") {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"This setup code is wrong."}`)
				return
			}
			f.machine = req.Machine
			io.WriteString(w, `{"request":"req-1","interval":3,"expires_in":600}`)
		case "/api/v1/cli/setup/token":
			f.polls++
			if f.polls <= f.pending {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"authorization_pending","interval":3}`)
				return
			}
			if f.status != 0 {
				w.WriteHeader(f.status)
			}
			io.WriteString(w, f.answer)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

// withKeyDir points keyDir at a new folder and replaces startWorker; it
// returns the folder and how many times the worker was started.
func withKeyDir(t *testing.T) (string, *int) {
	dir := filepath.Join(t.TempDir(), "mergepace")
	oldDir, oldStart, oldCheck, oldIO := keyDir, startWorker, checkAgent, setupIO
	t.Cleanup(func() { keyDir, startWorker, checkAgent, setupIO = oldDir, oldStart, oldCheck, oldIO })
	t.Cleanup(keepSetupPick()) // a test that picks a setup leaves no pick behind
	checkAgent = func(context.Context, []string) (string, error) { return "", nil }
	setupIO = func() setupTerm { return setupTerm{in: strings.NewReader(""), out: io.Discard} }
	keyDir = func() (string, error) { return dir, nil }
	starts := 0
	startWorker = func() error { starts++; return nil }
	return dir, &starts
}

// #1070: mergepace setup --code waits for Approve, saves one key per role
// and the screen's choices, then starts the worker; after a restart it
// ignores the code and starts the worker without using it again.
func TestSetupWithCode(t *testing.T) {
	dir, starts := withKeyDir(t)
	exp := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	f := &fakeSetupServer{pending: 2, answer: `{"keys":[` +
		`{"token":"mpt_b","role":"builder","repos":["acme/app"],"login":"octo","expires":"` + exp + `"},` +
		`{"token":"mpt_r","role":"reviewer","repos":["acme/app"],"login":"octo","expires":"` + exp + `"}],` +
		`"agent":"claude","tiers":["standard","strong"],"slots":2}`}
	u := f.start(t)
	// Something the person set before stays.
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "work.json"), []byte(`{"dir":"/srv/work","role":"builder"}`), 0o600)
	var out strings.Builder
	var waits []time.Duration
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box-1", &out, func(d time.Duration) { waits = append(waits, d) }, startWorker, false); err != nil {
		t.Fatal(err)
	}
	if f.machine != "box-1" || len(waits) != 3 || waits[0] != 3*time.Second || *starts != 1 {
		t.Fatalf("machine %q, waits %v, starts %d", f.machine, waits, *starts)
	}
	if !strings.Contains(out.String(), `press Approve for the machine "box-1"`) || !strings.Contains(out.String(), "Approved: builder and reviewer access keys for acme/app") ||
		!strings.Contains(out.String(), "Claude Code is installed and signed in.") {
		t.Fatalf("output:\n%s", out.String())
	}
	for _, role := range []string{"builder", "reviewer"} {
		k, path, err := readKey(role)
		if err != nil || k.Server != u.String() || k.Token != "mpt_"+role[:1] {
			t.Fatalf("%s key: %+v %v", role, k, err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s key file mode %v", role, fi.Mode())
		}
	}
	cfg, err := readWorkSettings("")
	if err != nil || cfg.Agent != "claude" || cfg.Tiers != "standard,strong" || cfg.Slots != 2 || cfg.Dir != "/srv/work" || cfg.Role != "" {
		t.Fatalf("settings: %+v %v", cfg, err)
	}

	// A restart runs the same line again: the code isn't used.
	out.Reset()
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box-1", &out, func(time.Duration) {}, startWorker, false); err != nil {
		t.Fatal(err)
	}
	if f.uses != 1 || *starts != 2 || !strings.Contains(out.String(), "used this line before") {
		t.Fatalf("restart: uses %d, starts %d\n%s", f.uses, *starts, out.String())
	}
}

// #2477: a setup code with the planner picked gives a planner key too:
// setup saves it beside the others and the worker serves it. A role this
// version doesn't know still stops setup, saving nothing.
func TestSetupWithCodePlanner(t *testing.T) {
	dir, starts := withKeyDir(t)
	exp := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	key := func(tok, role string) string {
		return `{"token":"` + tok + `","role":"` + role + `","repos":["acme/app"],"login":"octo","expires":"` + exp + `"}`
	}
	f := &fakeSetupServer{answer: `{"keys":[` + key("mpt_b", "builder") + `,` + key("mpt_q", "qa") + `],"tiers":["standard"],"slots":1}`}
	u := f.start(t)
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box", io.Discard, func(time.Duration) {}, startWorker, false); err == nil || !strings.Contains(err.Error(), "can't read") {
		t.Fatalf("unknown role: %v", err)
	}
	if _, err := os.Stat(dir); err == nil || *starts != 0 {
		t.Fatalf("an unknown role saved something or started the worker (%d)", *starts)
	}

	f = &fakeSetupServer{answer: `{"keys":[` + key("mpt_b", "builder") + `,` + key("mpt_r", "reviewer") + `,` + key("mpt_p", "planner") + `],"tiers":["standard"],"slots":1}`}
	u = f.start(t)
	var out strings.Builder
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box", &out, func(time.Duration) {}, startWorker, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Approved: builder, reviewer and planner access keys for acme/app") || *starts != 1 {
		t.Fatalf("starts %d, output:\n%s", *starts, out.String())
	}
	if k, _, err := readKey("planner"); err != nil || k.Token != "mpt_p" || k.Role != "planner" || k.Server != u.String() {
		t.Fatalf("planner key: %+v %v", k, err)
	}
	if got := setUpFor(u, time.Now()); !slices.Equal(got, []string{"builder", "reviewer", "planner"}) {
		t.Fatalf("set up for %v", got)
	}
	keys, err := pickKeys("")
	if err != nil || len(keys) != 3 || keys[2].Role != "planner" {
		t.Fatalf("the worker serves %+v %v", keys, err)
	}
}

// #1070: a refused code, a "no" on the screen and a code used twice stop
// with the server's words and save nothing; network errors keep waiting.
func TestSetupWithCodeRefused(t *testing.T) {
	for _, c := range []struct {
		name, code, answer, want string
		status                   int
	}{
		{"wrong code", "BBBB-BBBB", "", "This setup code is wrong.", 0},
		{"said no", "BCDF-GHJK", `{"error":"access_denied","error_description":"The person who made the code said no."}`, "said no", http.StatusBadRequest},
		{"used twice", "BCDF-GHJK", `{"error":"used_twice","error_description":"This code was used twice."}`, "used twice", http.StatusBadRequest},
		{"server down", "BCDF-GHJK", ``, "nobody approved it in time", http.StatusBadGateway},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, starts := withKeyDir(t)
			f := &fakeSetupServer{answer: c.answer, status: c.status}
			u := f.start(t)
			ctx := context.Background()
			sleep := func(time.Duration) {}
			if c.status == http.StatusBadGateway {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				n := 0
				sleep = func(time.Duration) {
					if n++; n == 3 {
						cancel()
					}
				}
			}
			err := setupWithCode(ctx, u, c.code, "box", io.Discard, sleep, startWorker, false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if *starts != 0 {
				t.Fatal("worker started")
			}
			if _, err := os.Stat(dir); err == nil {
				t.Fatal("something was saved")
			}
		})
	}
}

// #1070: keys for another server, or expired ones, don't count as set up.
func TestSetUpFor(t *testing.T) {
	withKeyDir(t)
	u, _ := url.Parse("https://mp.example.com")
	now := time.Now()
	saveKey(workerKey{Server: "https://other.example.com", Token: "t", Role: "builder", Repos: []string{"a/b"}, Expires: now.Add(time.Hour)})
	saveKey(workerKey{Server: "https://mp.example.com/", Token: "t", Role: "reviewer", Repos: []string{"a/b"}, Expires: now.Add(-time.Hour)})
	if got := setUpFor(u, now); len(got) != 0 {
		t.Fatalf("set up for %v", got)
	}
	saveKey(workerKey{Server: "https://MP.example.com", Token: "t", Role: "reviewer", Repos: []string{"a/b"}, Expires: now.Add(time.Hour)})
	if got := setUpFor(u, now); len(got) != 1 || got[0] != "reviewer" {
		t.Fatalf("set up for %v", got)
	}
}

// useInstalled makes checkAgent find only the named agents' commands for
// the test, and puts it back afterwards.
func useInstalled(t *testing.T, names ...string) {
	t.Helper()
	old := checkAgent
	t.Cleanup(func() { checkAgent = old })
	checkAgent = installedOnly(names...)
}

// installedOnly makes checkAgent find only the named agents' commands.
func installedOnly(names ...string) func(context.Context, []string) (string, error) {
	return func(_ context.Context, argv []string) (string, error) {
		if slices.Contains(names, argv[0]) {
			return "", nil
		}
		return "", errors.New(argv[0] + " isn't on this computer's PATH")
	}
}

// #1000: the screen doesn't name the agent: setup picks the one installed
// on the machine and saves it, so the worker runs it.
func TestSetupWithCodePicksInstalledAgent(t *testing.T) {
	_, starts := withKeyDir(t)
	useInstalled(t, "codex")
	exp := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	f := &fakeSetupServer{answer: `{"keys":[{"token":"mpt_b","role":"builder","repos":["acme/app"],"login":"octo","expires":"` + exp + `"}],"agent":"","tiers":["standard"],"slots":1}`}
	u := f.start(t)
	var out strings.Builder
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box", &out, func(time.Duration) {}, startWorker, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := readWorkSettings("")
	if err != nil || cfg.Agent != "codex" || *starts != 1 {
		t.Fatalf("settings %+v %v, starts %d", cfg, err, *starts)
	}
	if !strings.Contains(out.String(), "Found Codex on this machine: the worker runs it.") || !strings.Contains(out.String(), "Codex is installed and signed in.") {
		t.Fatalf("output:\n%s", out.String())
	}
	// Run again (a restart): the saved agent stays, nothing is asked.
	useInstalled(t, "claude", "codex")
	out.Reset()
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box", &out, func(time.Duration) {}, startWorker, false); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := readWorkSettings(""); cfg.Agent != "codex" || strings.Contains(out.String(), "Found") {
		t.Fatalf("restart: agent %q\n%s", cfg.Agent, out.String())
	}
}

// #2274: with no agent installed, setup saves none, so the worker finds an
// agent installed later itself; it still says what to install.
func TestSetupWithCodeNoAgentInstalledSavesNone(t *testing.T) {
	_, starts := withKeyDir(t)
	useInstalled(t)
	exp := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	f := &fakeSetupServer{answer: `{"keys":[{"token":"mpt_b","role":"builder","repos":["acme/app"],"login":"octo","expires":"` + exp + `"}],"tiers":["standard"],"slots":1}`}
	u := f.start(t)
	var out strings.Builder
	if err := setupWithCode(context.Background(), u, "BCDF-GHJK", "box", &out, func(time.Duration) {}, startWorker, true); err != nil {
		t.Fatal(err)
	}
	cfg, err := readWorkSettings("")
	if err != nil || cfg.Agent != "" || *starts != 1 {
		t.Fatalf("settings %+v %v, starts %d", cfg, err, *starts)
	}
	if !strings.Contains(out.String(), "No agent Mergepace knows is installed") || !strings.Contains(out.String(), "Claude Code isn't installed on this machine: run npm install") {
		t.Fatalf("output:\n%s", out.String())
	}
}

// #2274: setup at a terminal with no agent installed saves none, yet the
// worker it starts (or the service's --print step) runs the agent setup
// named, rather than failing with "say which agent to run".
func TestSetupNoAgentInstalledStartsPicked(t *testing.T) {
	withKeyDir(t)
	oldI := workInteractive
	t.Cleanup(func() { workInteractive = oldI })
	workInteractive = func() bool { return true }
	useInstalled(t)
	term := setupTerm{in: strings.NewReader(""), out: io.Discard, interactive: true}
	printed := 0
	service := func() error {
		printed++
		return runWork(append([]string{"--print"}, setupAgentArgs()...))
	}
	if err := readyThenStart(context.Background(), term, service, true); err != nil || printed != 1 {
		t.Fatalf("service, none installed: %v (printed %d)", err, printed)
	}
	var args []string
	worker := func() error { args = setupAgentArgs(); return nil }
	if err := readyThenStart(context.Background(), term, worker, false); err != nil || strings.Join(args, " ") != "--agent claude" {
		t.Fatalf("worker, none installed: %v, args %q", err, args)
	}
	if cfg, err := readWorkSettings(""); err != nil || cfg.Agent != "" || setupPicked != "" {
		t.Fatalf("settings %+v %v, still picked %q", cfg, err, setupPicked)
	}
}

// #1000: setup asks which agent only when several are installed and
// someone is at the terminal; otherwise it picks without asking.
func TestPickAgent(t *testing.T) {
	withKeyDir(t)
	for _, c := range []struct {
		name, installed, in, want, says string
		interactive, look, found        bool
	}{
		{"one", "codex", "", "codex", "Found Codex on this machine", true, true, true},
		{"none", "", "", "claude", "No agent Mergepace knows is installed", true, true, false},
		{"several, Enter", "claude codex", "\n", "claude", "1. Claude Code", true, true, true},
		{"several, 2", "claude codex", "2\n", "codex", "2. Codex", true, true, true},
		{"several, wrong then 2", "claude codex", "9\nx\n2\n", "codex", "Type a number from 1 to 2.", true, true, true},
		{"several, no answer", "claude codex", "", "claude", "No answer: the worker runs Claude Code.", true, true, true},
		{"several, no terminal", "claude codex", "2\n", "claude", "Found Claude Code and Codex on this machine: the worker runs Claude Code.", false, true, true},
		{"agent users", "codex", "", "claude", `The worker runs Claude Code. To run another agent, set "agent" in`, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			useInstalled(t, strings.Fields(c.installed)...)
			var out strings.Builder
			a, found := pickAgent(context.Background(), setupTerm{in: strings.NewReader(c.in), out: &out, interactive: c.interactive}, c.look)
			if a == nil || a.Name() != c.want || found != c.found || !strings.Contains(out.String(), c.says) {
				t.Fatalf("picked %v (installed %v), want %s; output:\n%s", a, found, c.want, out.String())
			}
			if !c.interactive && strings.Contains(out.String(), "Which one") {
				t.Fatalf("asked without a terminal:\n%s", out.String())
			}
		})
	}
}

// #1391: an image build runs as root, with no sudo: --worker names the
// worker's account instead of SUDO_USER.
func TestSetupAgentUsersWorkerFlag(t *testing.T) {
	f := newFakeSetup()
	f.users["worker"] = &user.User{Username: "worker", Uid: "1000"}
	sys := f.sys(t)
	sys.getenv = func(string) string { return "" } // root, no sudo
	if err := setupAgentUsers(sys, "mpagent", ""); err == nil || !strings.Contains(err.Error(), "--worker <account>") {
		t.Fatalf("no sudo, no --worker: %v", err)
	}
	if err := setupAgentUsers(sys, "mpagent", "worker"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(sys.root, agentUsersDir, "agents-worker.json"))
	if err != nil {
		t.Fatal(err)
	}
	var au agentUsers
	if err := json.Unmarshal(b, &au); err != nil || au.Worker != "worker" || au.Builder != "mpagent-builder" {
		t.Fatalf("agents file %s: %+v %v", b, au, err)
	}
	// --worker wins over SUDO_USER.
	sys.getenv = func(k string) string { return map[string]string{"SUDO_USER": "alice"}[k] }
	f2 := newFakeSetup()
	f2.users["worker"] = &user.User{Username: "worker", Uid: "1001"}
	sys2 := f2.sys(t)
	sys2.getenv = sys.getenv
	if err := setupAgentUsers(sys2, "mpagent", "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sys2.root, agentUsersDir, "agents-worker.json")); err != nil {
		t.Fatalf("--worker with SUDO_USER set: %v", err)
	}
	for worker, want := range map[string]string{"root": "can't run as root", "ALL": "a sudo rule can't take", "nobody-here": "nobody-here (given with --worker) can't be found"} {
		if err := setupAgentUsers(f.sys(t), "mpagent", worker); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("--worker %s: %v, want %q", worker, err, want)
		}
	}
	if err := runSetup([]string{"--worker", "worker"}); err == nil || !strings.Contains(err.Error(), "--worker goes with --agent-user") {
		t.Errorf("--worker alone: %v", err)
	}
}

// #2499: agent users an older setup made have no planner user. When the
// machine now has a planner key, setup starts no worker (whose planner
// would have no user of its own) and says the one command to run.
func TestReadyThenStartOlderAgentUsersWithPlanner(t *testing.T) {
	withKeyDir(t)
	me, err := user.Current()
	if err != nil {
		t.Skip("no current user")
	}
	writeAgentUsers(t, agentUsers{Worker: me.Username, Builder: "mpa-builder", Reviewer: "mpa-reviewer", Runner: agentRunner}, 0o644)
	key := func(role string) {
		t.Helper()
		if _, err := saveKey(workerKey{Server: "http://127.0.0.1:1", Token: "mpt_" + role, Role: role, Repos: []string{"acme/app"}, Expires: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	key("builder")
	started := 0
	start := func() error { started++; return nil }
	term := setupTerm{in: strings.NewReader(""), out: io.Discard}
	// No planner key: an older setup keeps working.
	if err := readyThenStart(context.Background(), term, start, false); err != nil || started != 1 {
		t.Fatalf("builder only: err %v, started %d", err, started)
	}
	key("planner")
	err = readyThenStart(context.Background(), term, start, false)
	if err == nil || started != 1 || !strings.Contains(err.Error(), setupCmd(os.Executable, "mpa")) || !strings.Contains(err.Error(), "planner") {
		t.Fatalf("with a planner key: err %v, started %d", err, started)
	}
}
