package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/workerstate"
)

const deniedResult = `{"type":"result","result":"I can't call it.","permission_denials":[{"tool_name":"mcp__claude_ai_mergepace__can_merge"}]}` + "\n"
const okResult = `{"type":"result","result":"` + preflightOK + `","permission_denials":[]}` + "\n"

var preflightStart = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

// preflightWith is a preflight whose tries answer *said and *err, on a clock
// the test moves.
func preflightWith(out io.Writer, said *string, err *error, runs *int) *preflight {
	p := newPreflight(out, "Codex", func(context.Context) (string, error) { *runs++; return *said, *err })
	p.now = func() time.Time { return preflightStart }
	return p
}

// An agent that can't work: the worker says what it said and takes no
// work, until a later try is answered. Each failed one waits longer.
func TestPreflightFailedTryTakesNoWork(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	said, err, runs := "Not inside a trusted directory", errors.New("exit status 1"), 0
	p := preflightWith(&out, &said, &err, &runs)
	if p.allowed(context.Background()) {
		t.Fatal("an agent that can't start must take no work")
	}
	for _, want := range []string{"Codex can't work on this computer yet", "Not inside a trusted directory", "takes no work", "Fix that here"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, &out)
		}
	}
	// Not tried again before its time; the wait says why and when.
	if p.allowed(context.Background()) || runs != 1 {
		t.Fatalf("runs %d: a failed try waits for its next one", runs)
	}
	want := agentHold{state: workerstate.Failed, why: said, next: failBackoffMin}
	if got := p.hold(context.Background()); got != want {
		t.Fatalf("hold %+v, want %+v", got, want)
	}
	at := preflightStart.Add(failBackoffMin)
	p.now = func() time.Time { return at }
	if p.allowed(context.Background()) || runs != 2 || strings.Count(out.String(), "can't work") != 1 {
		t.Fatalf("runs %d, output %q: the same cause is said once", runs, &out)
	}
	if got := p.hold(context.Background()).next; got != 2*failBackoffMin {
		t.Fatalf("second wait %s, want %s", got, 2*failBackoffMin)
	}
	// After the fix: answered, says so, and not tried again.
	said, err, at = preflightOK, nil, at.Add(2*failBackoffMin)
	if !p.allowed(context.Background()) || runs != 3 || !strings.Contains(out.String(), "works now") {
		t.Fatalf("runs %d, output %q", runs, &out)
	}
	at = at.Add(48 * time.Hour)
	if !p.allowed(context.Background()) || runs != 3 || p.hold(context.Background()) != (agentHold{}) {
		t.Fatalf("runs %d: an answered try stands, each one costs the person", runs)
	}
}

// A waiting worker goes on waiting while its agent is tried, and says so.
func TestPreflightHoldTriesBesideTheWait(t *testing.T) {
	t.Parallel()
	answer, started, runs := make(chan string), make(chan bool, 1), 0
	p := newPreflight(io.Discard, "Codex", func(context.Context) (string, error) {
		runs++
		started <- true
		return <-answer, nil
	})
	for range 3 {
		if got := p.hold(context.Background()); got != (agentHold{state: workerstate.Trying}) {
			t.Fatalf("hold %+v, want trying", got)
		}
	}
	<-started
	answer <- preflightOK
	p.done()
	if got := p.hold(context.Background()); got != (agentHold{}) || runs != 1 {
		t.Fatalf("hold %+v after %d tries, want one that was answered", got, runs)
	}
}

// Fail closed: no answer, an error, the failed word or another reply is no
// pass, and what the agent said of it is kept.
func TestPreflightFailsClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		said string
		err  error
		why  string
	}{
		"nothing":      {"", nil, ""},
		"failed":       {preflightFailed + ": no shell here", nil, "no shell here"},
		"both words":   {"Answer " + preflightOK + " or " + preflightFailed + " why", nil, "why"},
		"an error":     {"", errors.New("exit status 1"), "exit status 1"},
		"other words":  {"I stopped.", nil, "I stopped."},
		"a secret out": {"bad token ghp_" + strings.Repeat("a1B2", 9), nil, "bad token [hidden]"},
	} {
		said, err, runs := c.said, c.err, 0
		p := preflightWith(io.Discard, &said, &err, &runs)
		if p.allowed(context.Background()) {
			t.Errorf("%s passed", name)
		}
		if got := p.hold(context.Background()); got.state != workerstate.Failed || got.why != c.why {
			t.Errorf("%s: hold %+v, want why %q", name, got, c.why)
		}
	}
}

// A run that ended as soon as it started: no work for its wait, then a try
// before any.
func TestPreflightAfterARunThatEndedAtOnce(t *testing.T) {
	t.Parallel()
	said, err, runs := preflightOK, error(nil), 0
	p := preflightWith(io.Discard, &said, &err, &runs)
	p.allowed(context.Background())
	p.stopped("model not found", 10*time.Minute)
	if got, want := p.hold(context.Background()), (agentHold{state: workerstate.Failed, why: "model not found", next: 10 * time.Minute}); got != want || p.allowed(context.Background()) {
		t.Fatalf("hold %+v, want %+v and no work", got, want)
	}
	p.now = func() time.Time { return preflightStart.Add(10 * time.Minute) }
	if !p.allowed(context.Background()) || runs != 2 {
		t.Fatalf("runs %d, want a try before the next work", runs)
	}
}

// A run whose result lists a refused Mergepace tool blocks work and gives
// the claim back as one that ended fast; other refused tools don't.
func TestRunRefusedMergepaceToolBlocksWork(t *testing.T) {
	t.Parallel()
	f, w, out := fastWork(t, false, func() error { return nil })
	w.run = func(_ context.Context, _ []string, _ []string, _ string, o io.Writer) error {
		io.WriteString(o, deniedResult)
		return nil
	}
	var runs int
	said, err := preflightOK, error(nil)
	w.pre = preflightWith(out, &said, &err, &runs)
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	rel := f.sent["/api/v1/release"]
	f.mu.Unlock()
	if rel == nil || rel["ended_fast"] != true {
		t.Fatalf("release %v: want the claim given back with ended_fast", rel)
	}
	if !strings.Contains(out.String(), "mcp__claude_ai_mergepace") {
		t.Fatalf("output: %s", out)
	}
	// No more work until a try is answered, and none is due yet: pass asks
	// nothing of the server.
	f.mu.Lock()
	before := len(f.calls)
	f.mu.Unlock()
	w.pass(context.Background())
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != before {
		t.Fatalf("calls %v: a refused agent must take no work", f.calls[before:])
	}
}

func TestMergepaceToolsAndPrefix(t *testing.T) {
	t.Parallel()
	got := mergepaceTools([]string{"WebFetch", "mcp__claude_ai_mergepace__can_merge", "mcp__other__x", "mergepace"})
	if len(got) != 1 || toolPrefix(got[0]) != "mcp__claude_ai_mergepace" {
		t.Fatalf("got %v", got)
	}
	var none *preflight
	if !none.allowed(context.Background()) || none.hold(context.Background()) != (agentHold{}) {
		t.Fatal("a nil check allows")
	}
}

// probeWork is a worker whose agent is Claude Code (so its output is read)
// and whose runs go to run.
func probeWork(t *testing.T, run func(context.Context, []string, []string, string, io.Writer) error) (*fakeWork, *workCmd, *bytes.Buffer) {
	t.Helper()
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	w := newTestWorker(f, srv, "builder", run)
	w.agent, w.out, w.dir = "claude", &out, t.TempDir()
	w.pre = newPreflight(&out, "Claude Code", w.probe)
	return f, w, &out
}

// The worker's own try, with an agent that ends with an error and says why
// only on its error output: it is printed and no work is taken (no start
// asked for). The try runs in an empty folder made like a start's, on the
// smallest task size served, with a run's address, repository and command
// but no key.
func TestWorkerTryFailedTakesNoWork(t *testing.T) {
	t.Parallel()
	var argv, env []string
	var dir string
	f, w, out := probeWork(t, func(ctx context.Context, a []string, e []string, _ string, _ io.Writer) error {
		argv, env = a, e
		dir, _ = ctx.Value(dirKey{}).(string)
		io.WriteString(errorOutput(ctx), "starting\n\x1b[31mNot inside a trusted directory\x1b[0m\n")
		return errors.New("exit status 1")
	})
	w.clone = "https://forge.example/{repo}.git" // not cloned for a try
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `It said: "Not inside a trusted directory".`) {
		t.Fatalf("output: %s", out)
	}
	f.mu.Lock()
	calls := strings.Join(f.calls, " ")
	f.mu.Unlock()
	if strings.Contains(calls, "/api/v1/next") || strings.Contains(calls, "start-key") {
		t.Fatalf("calls %s: an agent that can't work must take no work", calls)
	}
	if cmd := strings.Join(argv, " "); !strings.Contains(cmd, "mergepace version") || !strings.Contains(cmd, "--std") {
		t.Fatalf("argv %v: the try runs one command on the smallest size served", argv)
	}
	if dir == "" || !strings.HasPrefix(dir, w.dir) || !isStartDirName(filepath.Base(dir)) {
		t.Fatalf("dir %q: want a folder made like a start's under %s", dir, w.dir)
	}
	has := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		has[k] = v
	}
	for k, want := range map[string]string{"MERGEPACE_URL": w.key.Server, "MERGEPACE_REPO": "acme/app", "MERGEPACE_TIER": "standard"} {
		if has[k] != want {
			t.Errorf("env has %s=%q, want %q", k, has[k], want)
		}
	}
	for _, k := range []string{"MERGEPACE_TOKEN", "MERGEPACE_START_ID"} {
		if _, ok := has[k]; ok {
			t.Errorf("env has %s: a try never gets a run's key", k)
		}
	}
}

// A working agent passes the worker's check silently and the worker asks
// Mergepace for work.
func TestWorkerCheckWorkingAgentTakesWork(t *testing.T) {
	t.Parallel()
	_, w, out := probeWork(t, func(_ context.Context, _ []string, _ []string, _ string, o io.Writer) error {
		io.WriteString(o, okResult)
		return nil
	})
	if !w.pre.allowed(context.Background()) || out.Len() != 0 {
		t.Fatalf("output %q", out)
	}
}

// An agent set up with its own MCP config may need a run's key, which a
// check doesn't have: the check doesn't run the agent for it.
func TestWorkerCheckSkippedForOwnMCPConfig(t *testing.T) {
	t.Parallel()
	ran := false
	_, w, _ := probeWork(t, func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
	w.tiers = map[string]string{"standard": "--mcp-config x.json"}
	if !w.pre.allowed(context.Background()) || ran {
		t.Fatalf("ran %v: want no check run", ran)
	}
}

// The whole way with a stand-in for Codex that refuses a folder that isn't a
// git repository, as the real one does: the worker starts it once in its own
// empty folder before it asks for work, in the spelling its help lists.
func TestWorkTriesCodexOnceBeforeWork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	noLogin(t)
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := `#!/bin/sh
case "$1 $2" in
"--version "|"login status") exit 0;;
"exec --help") echo "      --effort <LEVEL>"; exit 0;;
esac
echo "$@" >>"` + log + `"
case " $* " in
*" --skip-git-repo-check "*) ;;
*) echo "Not inside a trusted directory and --skip-git-repo-check was not specified." >&2; exit 1;;
esac
echo '{"type":"item.completed","item":{"type":"agent_message","text":"` + preflightOK + `"}}'
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := &fakeWork{auth: map[string]string{}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	if _, err := saveKey(workerKey{Server: srv.URL, Token: "mpt_W", Role: "reviewer", Repos: []string{"acme/app"}, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := runWork([]string{"--once", "--agent", "codex", "--tiers", "light,strong", "--dir", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	ran, _ := os.ReadFile(log)
	if got := string(ran); strings.Count(got, "exec --json") != 1 || !strings.Contains(got, "--effort low -- ") || strings.Contains(got, "model_reasoning_effort") {
		t.Fatalf("Codex ran as %q, want one try on the light size", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.calls, "/api/v1/work/peek") {
		t.Fatalf("calls %v: an agent that answered takes work", f.calls)
	}
}

// Each wait says what the worker knows of its agent: that it is being tried,
// why it can't work and when it is tried again, and nothing once it works.
func TestWaitSaysHowTheAgentIs(t *testing.T) {
	t.Parallel()
	var asked []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r)
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	answer := make(chan string)
	w := newTestWorker(&fakeWork{}, srv, "builder", nil)
	w.agent, w.slots, w.machine = "codex", newSlots(1), "build-1"
	w.pre = newPreflight(io.Discard, "Codex", func(context.Context) (string, error) { return <-answer, nil })
	w.pre.now = func() time.Time { return preflightStart }
	wait := func(state, why, next string) {
		t.Helper()
		if _, err := w.waitOffers(context.Background()); err != nil {
			t.Fatal(err)
		}
		r := asked[len(asked)-1]
		q := r.URL.Query()
		if q.Get("agent_state") != state || q.Get(workerstate.NextParam) != next || q.Get(workerstate.MachineParam) != "build-1" || q.Get("agent_name") != "codex" {
			t.Fatalf("wait %s, want state %q next %q", r.URL.RawQuery, state, next)
		}
		if got := workerstate.ReadWhy(r.Header.Get(workerstate.WhyHeader)); got != why || why != "" && strings.Contains(r.URL.String(), "model") {
			t.Fatalf("why %q, address %s: want %q, in a header only", got, r.URL, why)
		}
	}
	wait(workerstate.Trying, "", "")
	answer <- preflightFailed + ": no model"
	w.pre.done()
	wait(workerstate.Failed, "no model", "301")
	w.pre.now = func() time.Time { return preflightStart.Add(failBackoffMin) }
	wait(workerstate.Trying, "", "")
	answer <- preflightOK
	w.pre.done()
	wait("", "", "")
}

// An agent that can't make a branch in the folder it starts in gets its
// clone in a subfolder, and is told; any other starts in its clone.
func TestStartDirClonesBelowForCodex(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	gitRepo(t, filepath.Join(src, "acme", "app"))
	for _, c := range []struct{ agent, openPR, at, line string }{
		{"codex", "", "app", "cloned in the subfolder app"},
		{"codex", "gh pr create", "", ""},
		{"claude", "", "", ""},
	} {
		w := &workCmd{agent: c.agent, openPR: c.openPR, dir: t.TempDir(), clone: filepath.Join(src, "{repo}")}
		dir, err := w.startDir(context.Background(), "acme/app", "s-0000abcd")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, c.at, ".git")); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
		if got := w.folderLine("acme/app"); (got == "") != (c.line == "") || !strings.Contains(got, c.line) {
			t.Errorf("%+v: line %q", c, got)
		}
	}
	if got := (&workCmd{agent: "codex"}).folderLine("acme/app"); !strings.Contains(got, "Clone the repository into a subfolder") {
		t.Errorf("an empty folder: %q", got)
	}
}
