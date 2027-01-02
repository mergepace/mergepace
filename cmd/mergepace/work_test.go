package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/prompts"
	mpusage "github.com/mergepace/mergepace/internal/usage"
)

// A fake Mergepace for one builder start: peek says there is work, a start
// key is made, next_task assigns #7, the claim is given back and the start
// key ended.
type fakeWork struct {
	mu    sync.Mutex
	calls []string
	auth  map[string]string // path → Authorization of its last call
	tier  string
	work  bool
	// next and peek answers, when set.
	next   string
	peek   string
	status map[string]int
	// info is start_info's answer (GET /api/v1/starts/…); "" answers 404.
	info string
	// git is POST /api/v1/work/git's answer; "" answers 404, as a server
	// older than git access.
	git string
	// sent is each path's last request body.
	sent map[string]map[string]any
}

func (f *fakeWork) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/api/v1/work/alive" { // sent beside the run's own calls, so not among them
			io.WriteString(w, `{"status":"working"}`)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, r.URL.Path)
		f.auth[r.URL.Path] = r.Header.Get("Authorization")
		if f.sent == nil {
			f.sent = map[string]map[string]any{}
		}
		f.sent[r.URL.Path] = body
		f.mu.Unlock()
		if code := f.status[r.URL.Path]; code != 0 {
			w.WriteHeader(code)
			io.WriteString(w, `{"error":"refused"}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/starts/") && r.Method == http.MethodGet {
			if f.info == "" {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":"no such start"}`)
				return
			}
			io.WriteString(w, f.info)
			return
		}
		switch r.URL.Path {
		case "/api/v1/work/peek":
			if f.peek != "" {
				io.WriteString(w, f.peek)
				return
			}
			f.mu.Lock()
			f.tier, _ = body["tier"].(string)
			f.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"work": f.work})
		case "/api/v1/work/start-key":
			io.WriteString(w, `{"token":"mpt_START","start_id":"`+body["start_id"].(string)+`"}`)
		case "/api/v1/next":
			if f.next != "" {
				io.WriteString(w, f.next)
				return
			}
			io.WriteString(w, `{"status":"assigned","task":{"ref":"#7","title":"Add a thing","url":"https://x/7","paths":["a.go"],"tier":"light"},"lease":{"id":"L1","expires":"`+time.Now().Add(time.Hour).Format(time.RFC3339)+`"}}`)
		case "/api/v1/release", "/api/v1/work/end", "/api/v1/renew":
			io.WriteString(w, `{}`)
		case "/api/v1/work/git":
			if f.git != "" {
				io.WriteString(w, f.git)
				return
			}
			// As a server older than git access (#6510): the computer's
			// own sign-in is used, unchecked.
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
}

func TestWorkRunsTheAgentWithOnlyTheStartKey(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	t.Setenv("MERGEPACE_TOKEN", "mpt_OTHER")
	var gotArgv, gotEnv []string
	var gotStdin string
	w := &workCmd{key: workerKey{Server: srv.URL, Token: "mpt_WORKER", Role: "builder", Repos: []string{"acme/app"}},
		agent: "./my-agent", tiers: map[string]string{"standard": "", "light": "--small"}, name: "worker-box",
		out: io.Discard, client: srv.Client(),
		run: func(_ context.Context, argv, env []string, stdin string, _ io.Writer) error {
			gotArgv, gotEnv, gotStdin = argv, env, stdin
			return nil
		}}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.tier != "standard" {
		t.Fatalf("peek tier %q, want the strongest served", f.tier)
	}
	// Ending the start gives the claim back (after saving a branch the run
	// pushed without handing back, #6510): no release before it.
	want := []string{"/api/v1/work/peek", "/api/v1/work/start-key", "/api/v1/next", "/api/v1/work/git", "/api/v1/work/end"}
	if strings.Join(f.calls, " ") != strings.Join(want, " ") {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
	if f.auth["/api/v1/next"] != "Bearer mpt_START" || f.auth["/api/v1/work/end"] != "Bearer mpt_WORKER" || f.auth["/api/v1/work/peek"] != "Bearer mpt_WORKER" || f.auth["/api/v1/work/git"] != "Bearer mpt_START" {
		t.Fatalf("keys used: %v", f.auth)
	}
	env := strings.Join(gotEnv, "\n")
	if strings.Contains(env, "mpt_WORKER") || strings.Contains(env, "mpt_OTHER") || !strings.Contains(env, "MERGEPACE_TOKEN=mpt_START") ||
		!strings.Contains(env, "MERGEPACE_TIER=light") || !strings.Contains(env, "MERGEPACE_START_ID=s-") {
		t.Fatalf("agent environment:\n%s", env)
	}
	if gotArgv[len(gotArgv)-1] != "./my-agent --small" || !strings.Contains(gotStdin, "task #7") || !strings.Contains(gotStdin, "Title: Add a thing") ||
		!strings.HasPrefix(gotStdin, prompts.Builder("acme/app", "")+"\n\n") || strings.Contains(gotStdin, handOffLine) {
		t.Fatalf("argv %q stdin %q", gotArgv, gotStdin)
	}
}

// #2477: a planner key's start never takes a task: the agent runs with the
// planner's role text (start_info doesn't know a start the worker asked
// for itself), and the start key is ended.
func TestWorkPlannerStartTakesNoTask(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, peek: `{"work":true,"labels":{"question":"ask-us","task":"todo","plan":"idea","strong":"big","light":"small"}}`}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var gotStdin string
	w := newTestWorker(f, srv, "planner", func(_ context.Context, _, _ []string, stdin string, _ io.Writer) error {
		gotStdin = stdin
		return nil
	})
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"/api/v1/work/peek", "/api/v1/work/start-key", "/api/v1/work/end"}
	if strings.Join(f.calls, " ") != strings.Join(want, " ") {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
	// #2500: the repository's own labels, as the peek said, not the
	// defaults.
	if !strings.HasPrefix(gotStdin, prompts.PlannerFor("acme/app", prompts.PlannerLabels{Question: "ask-us", Task: "todo", Plan: "idea", Strong: "big", Light: "small"}, time.Time{}, nil)+"\n\n") || gotStdin == prompts.Planner("acme/app", "", "", "") {
		t.Fatalf("stdin %q", gotStdin)
	}
}

// #2535: a planner key's own start is for what the peek said (a question,
// a plan, follow-ups): the worker sends that rule and task with its
// start-key call, so Mergepace can record the start as one, and tells the
// agent the same. A rule that isn't a planner's, or none (an older
// server), is a plain planner start, and no rule is sent.
func TestWorkPlannerStartUsesPeekRule(t *testing.T) {
	t.Parallel()
	labels := `"labels":{"question":"needs-answer","task":"agent-ready","plan":"plan"}`
	for _, c := range []struct {
		peek, rule, task string
		sent             bool
	}{
		{`"rule":"follow_ups","task":"#5"`, "follow_ups", "#5", true},
		{`"rule":"plan","task":"#12"`, "plan", "#12", true},
		{`"rule":"planner","task":"#11"`, "planner", "#11", true},
		{`"rule":"merge","task":"#5"`, "planner", "", false},
		{``, "planner", "", false},
	} {
		peek := `{"work":true,` + labels + `}`
		if c.peek != "" {
			peek = `{"work":true,` + c.peek + `,` + labels + `}`
		}
		f := &fakeWork{auth: map[string]string{}, peek: peek}
		srv := httptest.NewServer(f.handler(t))
		var gotStdin string
		w := newTestWorker(f, srv, "planner", func(_ context.Context, _, _ []string, stdin string, _ io.Writer) error {
			gotStdin = stdin
			return nil
		})
		err := w.pass(context.Background())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		body := f.sent["/api/v1/work/start-key"]
		rule, hasRule := body["rule"]
		if c.sent && (rule != c.rule || body["task"] != c.task) || !c.sent && hasRule {
			t.Errorf("peek %s: start-key sent %v", c.peek, body)
		}
		want := "why.rule is " + c.rule
		if c.task != "" {
			want += ", why.task is " + c.task
		}
		if !strings.Contains(gotStdin, want+".\n") {
			t.Errorf("peek %s: agent told %q, want %q", c.peek, gotStdin, want)
		}
	}
}

// #2500: when Mergepace doesn't say the repository's labels (an older
// server, or it couldn't read them), no planner runs on the default
// labels: the worker makes no start for it and says why in one line; an
// offered start start_info doesn't know ends without running the agent.
func TestWorkPlannerNoLabelsRunsNothing(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	ran := false
	var out strings.Builder
	w := newTestWorker(f, srv, "planner", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	w.out = &out
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	line := "Couldn't read the labels of acme/app; the planner waits for the next start.\n"
	if ran || strings.Join(f.calls, " ") != "/api/v1/work/peek" || out.String() != line {
		t.Fatalf("peek without labels: ran %v, calls %v, out %q", ran, f.calls, out.String())
	}

	out.Reset()
	if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true}); err != nil {
		t.Fatal(err)
	}
	if ran || out.String() != line {
		t.Fatalf("offered start, no role text: ran %v, out %q", ran, out.String())
	}
}

// #2554: an improver key's start that start_info can't tell about (its own
// start, or an offered one whose lookup fails) runs with the improver's
// role text, never a builder's.
func TestWorkImproverStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/starts/s-0000000001": http.StatusInternalServerError}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var stdins []string
	w := newTestWorker(f, srv, "improver", func(_ context.Context, _, _ []string, stdin string, _ io.Writer) error {
		stdins = append(stdins, stdin)
		return nil
	})
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.calls, "/api/v1/starts/s-0000000001") {
		t.Fatalf("start_info not asked: calls %v", f.calls)
	}
	if len(stdins) != 2 {
		t.Fatalf("agent ran %d times, want 2", len(stdins))
	}
	for i, stdin := range stdins {
		if !strings.HasPrefix(stdin, prompts.Improver("acme/app")+"\n\n") || strings.Contains(stdin, prompts.Builder("acme/app", "")) {
			t.Errorf("start %d: stdin %q, want the improver's role text", i, stdin)
		}
	}
}

// #2477: with keys for several roles, one --role picks one; work and
// logout name the roles signed in, and an unknown --role is refused.
func TestPickKeyPlanner(t *testing.T) {
	withKeyDir(t)
	exp := time.Now().Add(time.Hour)
	if loggedIn("planner") || loggedIn("") {
		t.Fatal("logged in with no key")
	}
	if _, err := saveKey(workerKey{Server: "https://mp.example.com", Token: "p", Role: "planner", Repos: []string{"a/b"}, Expires: exp}); err != nil {
		t.Fatal(err)
	}
	if k, err := pickKey(""); err != nil || k.Role != "planner" || !loggedIn("planner") || !loggedIn("") || loggedIn("builder") {
		t.Fatalf("one planner key: %+v %v", k, err)
	}
	saveKey(workerKey{Server: "https://mp.example.com", Token: "b", Role: "builder", Repos: []string{"a/b"}, Expires: exp})
	if _, err := pickKey(""); err == nil || err.Error() != "a builder and planner are signed in: say which with --role builder or --role planner (run one worker for each)" {
		t.Fatalf("two keys: %v", err)
	}
	if k, err := pickKey("planner"); err != nil || k.Token != "p" {
		t.Fatalf("--role planner: %+v %v", k, err)
	}
	if err := runLogout(nil); err == nil || !strings.Contains(err.Error(), "--role builder or --role planner") {
		t.Fatalf("logout with two keys: %v", err)
	}
	if err := runLogout([]string{"--role", "../x"}); err == nil || !strings.Contains(err.Error(), "isn't a role") {
		t.Fatalf("logout with an unknown role: %v", err)
	}
	if _, err := saveKey(workerKey{Token: "q", Role: "qa"}); err == nil {
		t.Fatal("saved a key of an unknown role")
	}
}

func TestWorkNoWorkRunsNothing(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	ran := false
	w := &workCmd{key: workerKey{Server: srv.URL, Token: "mpt_WORKER", Role: "builder", Repos: []string{"acme/app"}},
		agent: "claude", tiers: map[string]string{"standard": "", "strong": "--model big"}, name: "w", out: io.Discard, client: srv.Client(),
		run: func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil }}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ran || len(f.calls) != 1 || f.tier != "strong" {
		t.Fatalf("ran %v, calls %v, tier %q", ran, f.calls, f.tier)
	}
}

func TestWorkPresets(t *testing.T) {
	w := &workCmd{key: workerKey{Server: "http://x"}, agent: "claude", tiers: map[string]string{"standard": "", "strong": "--model big"}}
	var argv []string
	w.run = func(_ context.Context, a, _ []string, _ string, _ io.Writer) error { argv = a; return nil }
	w.out = io.Discard
	w.runOne(context.Background(), "acme/app", "w-s-1", "tok", "s-1", "strong", "do it", "", "")
	if strings.Join(argv, " ") != "claude -p --output-format json --strict-mcp-config --model big -- do it"+commandsLine {
		t.Fatalf("claude argv %q", argv)
	}
	w.agent = "codex"
	w.runOne(context.Background(), "acme/app", "w-s-1", "tok", "s-1", "standard", "do it", "", "")
	if strings.Join(argv, " ") != "codex exec --json --skip-git-repo-check -- do it"+commandsLine+w.folderLine("acme/app") {
		t.Fatalf("codex argv %q", argv)
	}
}

func newTestWorker(f *fakeWork, srv *httptest.Server, role string, run func(context.Context, []string, []string, string, io.Writer) error) *workCmd {
	return &workCmd{key: workerKey{Server: srv.URL, Token: "mpt_WORKER", Role: role, Repos: []string{"acme/app"}},
		agent: "./a", tiers: map[string]string{"standard": "--std", "strong": "--big"}, name: "w", out: io.Discard, client: srv.Client(), run: run}
}

// next_task answering wait: nothing runs and the start key is ended.
func TestWorkTaskGoneEndsTheStart(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, work: true, next: `{"status":"wait","reason":"taken"}`}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	ran := false
	w := newTestWorker(f, srv, "builder", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	if err := w.pass(context.Background()); err != nil || ran {
		t.Fatalf("err %v, ran %v", err, ran)
	}
	if strings.Join(f.calls, " ") != "/api/v1/work/peek /api/v1/work/start-key /api/v1/next /api/v1/work/end" {
		t.Fatalf("calls %v", f.calls)
	}
}

// Only the worker key being refused stops the worker.
func TestWorkStopsOnlyWhenTheWorkerKeyIsRefused(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/next": http.StatusUnauthorized}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", func(context.Context, []string, []string, string, io.Writer) error { return nil })
	if err := w.pass(context.Background()); err == nil || errors.Is(err, errKeyStopped) {
		t.Fatalf("start key refused: %v, want a plain error", err)
	}
	f.status = map[string]int{"/api/v1/work/peek": http.StatusUnauthorized}
	if err := w.pass(context.Background()); !errors.Is(err, errKeyStopped) {
		t.Fatalf("access key refused: %v, want errKeyStopped", err)
	}
}

// The claim is renewed while the agent runs, and given back after.
func TestWorkRenewsWhileTheAgentRuns(t *testing.T) {
	old := renewMin
	renewMin = 10 * time.Millisecond
	t.Cleanup(func() { renewMin = old })
	f := &fakeWork{auth: map[string]string{}, work: true,
		next: `{"status":"assigned","task":{"ref":"#7","title":"t"},"lease":{"id":"L1","expires":"` + time.Now().Add(30*time.Millisecond).Format(time.RFC3339Nano) + `"}}`}
	h := f.handler(t)
	firstRenewal := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(rw, r)
		if r.URL.Path == "/api/v1/renew" {
			once.Do(func() { close(firstRenewal) })
		}
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, _, _ []string, _ string, _ io.Writer) error {
		// The agent runs until the first renewal has reached the server.
		select {
		case <-firstRenewal:
		case <-time.After(time.Minute): // a safety net, far longer than the test needs
		}
		return nil
	})
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// The worker waits for its renewal loop to stop before it gives the
	// claim back, but a renewal it gave up on (its request cancelled) may
	// still reach the fake server after the release under load: the
	// server logs requests, not what the worker sent last. So the order is
	// checked on the other calls, renewals and usage snapshots left out.
	renewed := -1
	var others []string
	for _, c := range f.calls {
		switch c {
		case "/api/v1/renew":
			if renewed < 0 {
				renewed = len(others)
			}
		case "/api/v1/usage":
		default:
			others = append(others, c)
		}
	}
	if renewed < 0 || len(others) < 1 || others[len(others)-1] != "/api/v1/work/end" || renewed > len(others)-1 {
		t.Fatalf("calls %v: want a renewal while the agent ran, then the start ended", f.calls)
	}
}

// A reviewer run lists the pull requests and uses the strong tier when
// one needs it.
func TestWorkReviewer(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, peek: `{"work":true,"prs":[4,9],"strong":true}`}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var argv, env []string
	var stdin string
	w := newTestWorker(f, srv, "reviewer", func(_ context.Context, a, e []string, in string, _ io.Writer) error {
		argv, env, stdin = a, e, in
		return nil
	})
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdin, "#4 #9") || argv[len(argv)-1] != "./a --big" || !strings.Contains(strings.Join(env, " "), "MERGEPACE_TIER=strong") {
		t.Fatalf("argv %q stdin %q", argv, stdin)
	}
	if strings.Contains(strings.Join(f.calls, " "), "/api/v1/next") {
		t.Fatal("a reviewer took a task")
	}
}

// Waiting: Mergepace offers a start, the worker acknowledges it and runs it
// with the start key the ack gave; an older server without waits says so.
func TestWorkWaitsAndAcks(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	var tiers string
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			tiers = r.URL.Query().Get("tiers")
			f.mu.Lock()
			f.calls = append(f.calls, r.URL.Path)
			f.mu.Unlock()
			io.WriteString(w, `{"start":{"start_id":"s-0000abcd","repo":"acme/app","role":"reviewer","tier":"strong","pr":12}}`)
		case "/api/v1/work/ack":
			f.mu.Lock()
			f.calls = append(f.calls, r.URL.Path)
			f.mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","start_id":"s-0000abcd","tier":"strong","pr":12}`)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	var env []string
	var stdin string
	w := newTestWorker(f, srv, "reviewer", func(_ context.Context, _, e []string, in string, _ io.Writer) error { env, stdin = e, in; return nil })
	if err := w.waitOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tiers != "standard,strong" {
		t.Fatalf("tiers %q", tiers)
	}
	if !strings.Contains(stdin, "#12") || !strings.Contains(strings.Join(env, " "), "MERGEPACE_TOKEN=mpt_START") || !strings.Contains(strings.Join(env, " "), "MERGEPACE_TIER=strong") {
		t.Fatalf("stdin %q env %v", stdin, env)
	}
	if strings.Join(f.calls, " ") != "/api/v1/work/wait /api/v1/work/ack /api/v1/starts/s-0000abcd /api/v1/work/end" {
		t.Fatalf("calls %v", f.calls)
	}
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	w.key.Server = old.URL
	if err := w.waitOnce(context.Background()); !errors.Is(err, errNoWaits) {
		t.Fatalf("server without waits: %v", err)
	}
}

// --max-minutes stops the agent, gives the task back and exits with a plain
// message.
func TestWorkMaxMinutes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs sh")
	}
	noLogin(t)
	f := &fakeWork{auth: map[string]string{}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	t.Setenv("MERGEPACE_URL", srv.URL)
	t.Setenv("MERGEPACE_TOKEN", "mpt_REPOKEY")
	if err := runWork([]string{"--once", "--max-minutes", "-1", "--agent", "./a"}); err == nil || !strings.Contains(err.Error(), "--max-minutes") {
		t.Fatalf("negative limit: %v", err)
	}
	// The agent leaves a child behind that holds a pipe open: stopping the
	// agent's process group stops it too, and the pipe's reader then sees
	// the end of the file (no timer: that happens when the last holder dies).
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if out, err := exec.Command("mkfifo", pipe).CombinedOutput(); err != nil {
		t.Skipf("no mkfifo here: %v %s", err, out)
	}
	opened, closed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(closed)
		r, err := os.Open(pipe) // returns once the agent opened the other end
		close(opened)
		if err != nil {
			return
		}
		defer r.Close()
		io.Copy(io.Discard, r) // returns when every holder of the pipe is gone
	}()
	agent := fmt.Sprintf("exec 3>%s; sleep 600 & sleep 600; wait", pipe)
	// The limit ends once the agent has started (not after a timer, which
	// slow machines can beat sh to).
	limitAfter(t, opened)
	err := runWork([]string{"--once", "--max-minutes", "1", "--role", "builder", "--repo", "acme/app", "--agent", agent})
	if err == nil || !strings.Contains(err.Error(), "the time limit (--max-minutes 1) was reached") {
		t.Fatalf("err %v", err)
	}
	select {
	case <-opened:
	default:
		t.Fatal("the agent didn't run")
	}
	// A program the agent started that kept running would hold the pipe
	// for its ten minutes: a regression ends in the test run's timeout.
	<-closed
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.calls, " ") != "/api/v1/next /api/v1/release" {
		t.Fatalf("calls %v: the task wasn't given back", f.calls)
	}
}

// A pass that succeeded as the time limit came is a success; a failure
// then says the limit was reached.
func TestWorkTimeUpErr(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(context.Background(), time.Nanosecond, errTimeLimit)
	defer cancel()
	<-ctx.Done()
	if err := timeUpErr(ctx, nil, 5); err != nil {
		t.Fatalf("success at the limit: %v", err)
	}
	if err := timeUpErr(ctx, errors.New("x"), 5); err == nil || !strings.Contains(err.Error(), "--max-minutes 5") {
		t.Fatalf("failure at the limit: %v", err)
	}
	other := errors.New("other")
	if err := timeUpErr(context.Background(), other, 5); err != other {
		t.Fatalf("before the limit: %v", err)
	}
}

// --max-minutes also ends the loops that wait for Mergepace (and --poll's
// asking every --every), not only --once.
func TestWorkMaxMinutesEndsTheLoops(t *testing.T) {
	for _, mode := range []string{"wait", "poll"} {
		t.Run(mode, func(t *testing.T) {
			noLogin(t)
			f := &fakeWork{auth: map[string]string{}}
			h := f.handler(t)
			// The limit ends once the loop has asked the server (not after a
			// timer, which a slow machine can run out of order with the loop).
			asked := make(chan struct{}, 1)
			limitAfter(t, asked)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case asked <- struct{}{}:
				default:
				}
				if r.URL.Path == "/api/v1/work/wait" {
					<-r.Context().Done() // nothing to start before the limit
					return
				}
				h.ServeHTTP(w, r)
			}))
			defer srv.Close()
			if _, err := saveKey(workerKey{Server: srv.URL, Token: "mpt_W", Role: "builder", Repos: []string{"acme/app"}, Expires: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			args := []string{"--max-minutes", "1", "--agent", "./a", "--dir", t.TempDir()}
			if mode == "poll" {
				args = append(args, "--poll", "--every", "1h")
			}
			err := runWork(args)
			// The loop ended at the limit. A --poll pass that finished as the
			// limit came is a success, which stays a success (timeUpErr), so
			// only an ended pass or wait carries the limit's message.
			if err != nil && !strings.Contains(err.Error(), "the time limit (--max-minutes 1) was reached") {
				t.Fatalf("err %v", err)
			}
			if err == nil && mode != "poll" {
				t.Fatalf("the %s loop ended without the time limit's message", mode)
			}
		})
	}
}

// The first Ctrl-C stops catching signals, so a second one quits at once;
// the worker ending by itself says nothing.
func TestWorkSecondSignalQuits(t *testing.T) {
	old := notifyContext
	t.Cleanup(func() { notifyContext = old })
	var fire context.CancelFunc
	stopped := make(chan struct{}, 2)
	notifyContext = func(parent context.Context, _ ...os.Signal) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		fire = cancel
		return ctx, func() { stopped <- struct{}{}; cancel() }
	}
	r, wr := io.Pipe()
	ctx, stop := signalContext(context.Background(), wr)
	fire() // the first signal
	<-ctx.Done()
	line, _ := bufio.NewReader(r).ReadString('\n')
	if !strings.Contains(line, "Ctrl-C again") {
		t.Fatalf("message %q", line)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("signals still caught after the first")
	}
	stop()

	var buf strings.Builder
	var mu sync.Mutex
	ctx, stop = signalContext(context.Background(), writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	<-stopped // from the stop() above
	stop()    // returns once the watcher has finished
	<-ctx.Done()
	mu.Lock()
	defer mu.Unlock()
	if buf.Len() != 0 {
		t.Fatalf("message on a normal end: %q", buf.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// #1391: --json is a way to --print, for scripts.
func TestWorkJSONNeedsPrint(t *testing.T) {
	if err := runWork([]string{"--json", "--agent", "claude"}); err == nil || !strings.Contains(err.Error(), "--json goes with --print") {
		t.Fatalf("got %v", err)
	}
}

// #1450: a held key's wait answer with a Retry-After is printed once and
// waited out (here until Ctrl-C), not retried with the same line each try;
// one without a Retry-After is an error, retried with backoff as before.
func TestWaitOffersHeldWaitsUntilRetryAfter(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	var mu sync.Mutex
	retry := "3600"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/work/wait" {
			mu.Lock()
			retry := retry
			mu.Unlock()
			if retry != "" {
				w.Header().Set("Retry-After", retry)
			}
			io.WriteString(w, `{"problem":"Your agent hit or came close to GitHub's limit; it gets work again at 13:00 UTC."}`)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", nil)
	var out strings.Builder
	w.out = &out
	var slept []time.Duration
	w.sleep = func(_ context.Context, d time.Duration) bool { slept = append(slept, d); return true }
	if offers, err := w.waitOffers(context.Background()); offers != nil || err != nil {
		t.Fatalf("offers %v err %v", offers, err)
	}
	if len(slept) != 1 || slept[0] < time.Hour {
		t.Fatalf("waited %v, want the Retry-After (an hour) once", slept)
	}
	if got := strings.Count(out.String(), "GitHub's limit"); got != 1 {
		t.Fatalf("printed %d times: %q", got, out.String())
	}

	mu.Lock()
	retry = ""
	mu.Unlock()
	if _, err := w.waitOffers(context.Background()); err == nil || !strings.Contains(err.Error(), "GitHub's limit") {
		t.Fatalf("without Retry-After: err %v", err)
	}
	for _, c := range []struct {
		in string
		ok bool
	}{{"60", true}, {"0", true}, {"", false}, {"-1", false}, {"soon", false}, {"86401", false}} {
		if _, ok := problemWait(c.in); ok != c.ok {
			t.Errorf("problemWait(%q) ok = %v, want %v", c.in, ok, c.ok)
		}
	}
	if d, _ := problemWait("60"); d < time.Minute || d > time.Minute+30*time.Second {
		t.Errorf("problemWait(60) = %v, want 60–90 s", d)
	}
}

// #1644: a run's report IDs carry a random part made once per run, so
// nobody can send a report under them first: two runs of the same start
// never share an ID, and a report sent again keeps its ID.
func TestUsageReportIDsAreRandomPerRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUsageReportIDsAreRandomPerRun)
}

// testUsageReportIDsAreRandomPerRun runs in a bubble: the retry wait is fake time.
func testUsageReportIDsAreRandomPerRun(t *testing.T) {
	run := func(fail int) []string {
		t.Helper()
		col := mpusage.NewClaudeCollector()
		io.WriteString(col, `{"type":"result","is_error":false,"num_turns":1,"session_id":"s","usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}`+"\n")
		var ids []string
		w := &workCmd{report: func(_ context.Context, _ string, r mpusage.Report) error {
			ids = append(ids, r.ReportID)
			if fail > 0 {
				fail--
				return fmt.Errorf("%w: couldn't reach Mergepace", errUsageTryAgain)
			}
			return nil
		}}
		w.cur = &runUsage{col: col, token: "mpt_START", base: mpusage.Report{Repo: "acme/app", StartID: "s-0000abcd"}}
		w.sendUsage(context.Background(), "snapshot", "")
		w.sendUsage(context.Background(), "final", "done")
		return ids
	}
	a, b := run(0), run(0)
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("reports: %v, %v", a, b)
	}
	part, ok := strings.CutSuffix(a[1], "-final")
	if !ok || !strings.HasPrefix(part, "s-0000abcd-") || len(strings.TrimPrefix(part, "s-0000abcd-")) < 16 || a[0] != part+"-snap-1" {
		t.Fatalf("one run's IDs: %v", a)
	}
	if a[0] == b[0] || a[1] == b[1] {
		t.Fatalf("two runs share report IDs: %v, %v", a, b)
	}
	// Mergepace couldn't be reached: the report goes once more, same ID.
	c := run(1)
	if len(c) != 3 || c[0] != c[1] || c[2] == c[1] || !strings.HasSuffix(c[2], "-final") {
		t.Fatalf("a report sent again: %v", c)
	}
}

// #1930: a repository, tier or start ID from the server can't put escape
// codes on the terminal: not in the line a run starts with, nor in
// setup's line of the keys it saved.
func TestServerValuesCleanedInOutput(t *testing.T) {
	t.Parallel()

	got := startLine("claude", "acme/\x1b[2Japp", "strong\x1b]0;x\u009c", "s-1\u009b31m")
	if want := "Starting claude on acme/app (strong, start s-1).\n"; got != want {
		t.Errorf("startLine = %q, want %q", got, want)
	}
	got = approvedLine([]string{"builder"}, []string{"acme/app", "\x1b]8;;evil\x07acme/b\u202e"}, "/tmp/s.yml")
	if want := "Approved: builder access keys for acme/app, acme/b, settings in /tmp/s.yml.\n"; got != want {
		t.Errorf("approvedLine = %q, want %q", got, want)
	}
	got = testStartLine("s-1\x1b[2J", "acme/\u009b31mapp\n")
	if want := "Start s-1 on acme/app was a test: nothing to run.\n"; got != want {
		t.Errorf("testStartLine = %q, want %q", got, want)
	}
	tasks := []string{"#7"}
	got = endedOwnLine("s-2\u202e", "acme/\x1b]0;x\x07app", 3, &tasks)
	if want := "Ended start s-2 without running the agent: acme/app#3 (a builder on this machine worked on it or on its task), so another worker reviews it.\n"; got != want {
		t.Errorf("endedOwnLine = %q, want %q", got, want)
	}
	got = leftReviewLine("acme/\x1b[1mapp", 4, nil)
	if want := "Left the review of acme/app#4 (a builder on this machine worked in acme/app recently, and Mergepace didn't say which task the pull request is for) to another worker.\n"; got != want {
		t.Errorf("leftReviewLine = %q, want %q", got, want)
	}
	// ownWhy cleans the repository itself, whoever calls it.
	if got := ownWhy("acme/\x1b[2Japp", 5, &tasks); strings.ContainsAny(got, "\x1b") || !strings.HasPrefix(got, "acme/app#5 ") {
		t.Errorf("ownWhy = %q, want acme/app cleaned", got)
	}
}

// The worker sends its version in every wait; a server answering upgrade
// stops it with the update line (not 0), and an older server that ignores
// the field keeps working.
func TestWorkWaitUpgrade(t *testing.T) {
	var version string
	answer := `{"upgrade":{"line":"curl -fsSL https://m.example.com/install -o x && sh x","version":"v1.5.0"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version = r.URL.Query().Get("version")
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	f := &fakeWork{auth: map[string]string{}}
	w := newTestWorker(f, srv, "builder", nil)
	w.version = "v1.2.0"
	_, err := w.waitOffers(context.Background())
	if !errors.Is(err, errUpgrade) || version != "v1.2.0" {
		t.Fatalf("err %v, version sent %q", err, version)
	}
	for _, want := range []string{"v1.2.0", "v1.5.0", "curl -fsSL https://m.example.com/install", "start it again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err, want)
		}
	}
	// A line that isn't the install line is not shown.
	answer = `{"upgrade":{"line":"rm -rf /\nx","version":"v1.5.0"}}`
	if _, err := w.waitOffers(context.Background()); !errors.Is(err, errUpgrade) || strings.Contains(err.Error(), "rm -rf") || !strings.Contains(err.Error(), "Install the newest") {
		t.Fatalf("odd line: %v", err)
	}
	// An older server ignores the version: no upgrade, no error.
	answer = `{"start":null}`
	if offers, err := w.waitOffers(context.Background()); err != nil || len(offers) != 0 {
		t.Fatalf("older server: %v %v", offers, err)
	}
	// A dev build still sends what it has.
	w.version = ""
	version = "x"
	w.waitOffers(context.Background())
	if version != "" {
		t.Fatalf("sent %q", version)
	}
}

// A person stopped the run (#2723): the worker ends the agent on the first
// refused renewal, says so once, stops renewing and doesn't try to give the
// claim back (stopping the run did).
func TestWorkEndsTheAgentWhenAPersonStoppedTheRun(t *testing.T) {
	old := renewMin
	renewMin = 5 * time.Millisecond
	t.Cleanup(func() { renewMin = old })
	f := &fakeWork{auth: map[string]string{}, work: true,
		next: `{"status":"assigned","task":{"ref":"#7","title":"t"},"lease":{"id":"L1","expires":"` + time.Now().Add(15*time.Millisecond).Format(time.RFC3339Nano) + `"}}`}
	h := f.handler(t)
	var renewals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/renew" {
			renewals.Add(1)
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":"Stopped by a person: someone stopped this run on the repository's Agents page, so Mergepace answers none of its calls. End the run now; its claims were given back."}`)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	var out syncBuffer // the renewal and the run both write to it
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, _ []string, _ []string, _ string, _ io.Writer) error {
		<-ctx.Done() // a running agent, until the worker ends it
		return ctx.Err()
	})
	w.out = &out
	if err := w.pass(context.Background()); err != nil {
		t.Fatalf("a stopped run is no error of the worker: %v", err)
	}
	if n := strings.Count(out.String(), "A person stopped"); n != 1 {
		t.Fatalf("said %d times that a person stopped the run, want once: %q", n, out.String())
	}
	if n := renewals.Load(); n != 1 {
		t.Fatalf("renewed %d times, want 1 (then no more)", n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == "/api/v1/release" {
			t.Fatalf("calls %v: the stopped run's claim was given back by the worker", f.calls)
		}
	}
}

// endedByRenewal runs one builder start whose renewal answers renewAnswer
// (renewed false), and checks the worker ended the agent once, said said
// once, renewed no more and gave the task back once, by ending the start
// (#6510).
func endedByRenewal(t *testing.T, renewAnswer, said string) {
	t.Helper()
	old := renewMin
	renewMin = 5 * time.Millisecond
	t.Cleanup(func() { renewMin = old })
	f := &fakeWork{auth: map[string]string{}, work: true,
		next: `{"status":"assigned","task":{"ref":"#7","title":"t"},"lease":{"id":"L1","expires":"` + time.Now().Add(15*time.Millisecond).Format(time.RFC3339Nano) + `"}}`}
	h := f.handler(t)
	var renewals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/renew" {
			renewals.Add(1)
			io.WriteString(w, renewAnswer)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	var out syncBuffer // the renewal and the run both write to it
	var ended atomic.Int32
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, _ []string, _ []string, _ string, _ io.Writer) error {
		<-ctx.Done() // a running agent, until the worker ends it
		ended.Add(1)
		return ctx.Err()
	})
	w.out = &out
	if err := w.pass(context.Background()); err != nil {
		t.Fatalf("a run Mergepace ended is no error of the worker: %v", err)
	}
	if n := strings.Count(out.String(), said); n != 1 {
		t.Fatalf("said %q %d times, want once: %q", said, n, out.String())
	}
	if n := ended.Load(); n != 1 {
		t.Fatalf("the agent ended %d times, want once", n)
	}
	if n := renewals.Load(); n != 1 {
		t.Fatalf("renewed %d times, want 1 (then no more)", n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	released := 0
	for _, c := range f.calls {
		if c == "/api/v1/release" || c == "/api/v1/work/end" {
			released++
		}
	}
	if released != 1 {
		t.Fatalf("calls %v: gave the task back %d times, want once", f.calls, released)
	}
}

// A run past its limit (#2873): renewing answers renewed false with
// run_limit, so the worker ends the agent once, says so once, renews no
// more and gives the task back, so it goes back to the queue now.
func TestWorkEndsTheAgentAtItsRunLimit(t *testing.T) {
	endedByRenewal(t, `{"id":"L1","repo":"acme/app","renewed":false,"why":"run_limit","reason":"This run reached its limit (180 min). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."}`,
		"reached its limit, so Mergepace ended the agent: the task goes back to the queue.")
}

// Work no longer needed (its pull request merged, its task closed): renewing
// answers renewed false with why stop, so the worker ends the agent once,
// says so once and renews no more, instead of asking again each tick.
func TestWorkEndsTheAgentWhenToldToStop(t *testing.T) {
	endedByRenewal(t, `{"id":"L1","repo":"acme/app","renewed":false,"why":"stop","stop":"pr_merged","reason":"The pull request for #7 was merged, so this work is done."}`,
		"is no longer needed, so Mergepace ended the agent.")
}

// A renewal that worked (renewed true), or an older server's answer with
// no renewed field and no why, keeps renewing and the agent running.
func TestWorkRenewsOnWithoutRunLimit(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"renewed":      `{"id":"L1","renewed":true}`,
		"older server": `{"id":"L1"}`,
		"another why":  `{"id":"L1","renewed":true,"why":"something_new"}`,
	} {
		var renewals atomic.Int32
		three := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/renew" {
				if renewals.Add(1) >= 3 {
					once.Do(func() { close(three) })
				}
				io.WriteString(w, answer)
				return
			}
			io.WriteString(w, `{}`)
		}))
		w := &workCmd{key: workerKey{Server: srv.URL, Token: "mpt_WORKER"}, client: srv.Client(), out: io.Discard}
		ctx, cancel := context.WithCancel(context.Background())
		var why atomic.Int32
		done := make(chan bool)
		go func() {
			done <- w.renewUntilStopped(ctx, "mpt_START", "L1", time.Millisecond, func(r renewStop) { why.Store(int32(r)) })
		}()
		<-three
		cancel()
		if released := <-done; released || why.Load() != 0 {
			t.Errorf("%s: released %v, stopped %d; want renewing on", name, released, why.Load())
		}
		srv.Close()
	}
}

// #5595: a triage start whose start_info gives no text runs nothing, never
// the builder text, and says why and what happens next.
func TestWorkTriageStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	for _, code := range []int{http.StatusConflict, http.StatusInternalServerError} {
		f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/starts/s-0000000001": code}}
		srv := httptest.NewServer(f.handler(t))
		ran := false
		var out strings.Builder
		w := newTestWorker(f, srv, "triage", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
		w.out = &out
		if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		want := "Couldn't read the triage instructions for acme/app: they come only from Mergepace's start, so the triage agent runs nothing and waits for the next start.\n"
		if ran || out.String() != want {
			t.Fatalf("%d: ran %v, out %q, want %q", code, ran, out.String(), want)
		}
	}
}

// #5710: a security start whose start_info gives no text runs nothing,
// never the builder text, and says why and what happens next.
func TestWorkSecurityStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/starts/s-0000000001": http.StatusInternalServerError}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	ran := false
	var out strings.Builder
	w := newTestWorker(f, srv, "security", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	w.out = &out
	if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true}); err != nil {
		t.Fatal(err)
	}
	want := "Couldn't read the security instructions for acme/app: they come only from Mergepace's start, so the security agent runs nothing and waits for the next start.\n"
	if ran || out.String() != want {
		t.Fatalf("ran %v, out %q, want %q", ran, out.String(), want)
	}
}

// #5393: a QA start whose start_info can't be read runs nothing and says
// why and what happens next.
func TestWorkQAStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/starts/s-0000000001": http.StatusInternalServerError}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	ran := false
	var out strings.Builder
	w := newTestWorker(f, srv, "qa", func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	w.out = &out
	if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true}); err != nil {
		t.Fatal(err)
	}
	want := "Couldn't read what to test for acme/app; the QA tester waits for the next start.\n"
	if ran || out.String() != want {
		t.Fatalf("ran %v, out %q, want %q", ran, out.String(), want)
	}
}

// #6510: a builder run with Mergepace's git access gets git settings, no
// GitHub CLI token, and a start text that ends telling it to hand its
// pushed branch back rather than open the pull request; without access
// the start text is as before.
func TestWorkRunWithGitAccessHandsItsBranchBack(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, work: true,
		git: `{"url":"https://github.com/acme/app.git","token":"ghs_push","opens_pull_requests":true,"note":"x"}`}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var gotEnv []string
	var gotStdin string
	w := &workCmd{key: workerKey{Server: srv.URL, Token: "mpt_WORKER", Role: "builder", Repos: []string{"acme/app"}},
		agent: "./my-agent", tiers: map[string]string{"standard": "", "light": "--small"}, name: "worker-box",
		out: io.Discard, client: srv.Client(),
		run: func(_ context.Context, _, env []string, stdin string, _ io.Writer) error {
			gotEnv, gotStdin = env, stdin
			return nil
		}}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(gotEnv, "\n")
	// The token never reaches the agent's environment (git asks the
	// helper); a GH_TOKEN the computer already had is its own.
	if !strings.HasSuffix(gotStdin, handOffLine) || !strings.Contains(env, "MERGEPACE_GIT_HOST=github.com") || strings.Contains(env, "ghs_push") {
		t.Fatalf("stdin suffix ok=%v\nenv:\n%s", strings.HasSuffix(gotStdin, handOffLine), env)
	}
}

// limitAfter makes the time limit end once ev is ready (or closed), instead
// of after a timer that a slow machine can run out of order.
func limitAfter(t *testing.T, ev <-chan struct{}) {
	t.Helper()
	old := workLimitContext
	t.Cleanup(func() { workLimitContext = old })
	workLimitContext = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancelCause(ctx)
		go func() {
			select {
			case <-ev:
			case <-ctx.Done():
			}
			cancel(errTimeLimit)
		}()
		return ctx, func() { cancel(nil) }
	}
}
