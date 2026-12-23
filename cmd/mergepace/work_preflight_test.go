package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const deniedResult = `{"type":"result","result":"I can't call it.","permission_denials":[{"tool_name":"mcp__claude_ai_mergepace__can_merge"}]}` + "\n"
const okResult = `{"type":"result","result":"` + preflightOK + `","permission_denials":[]}` + "\n"

func preflightWith(out io.Writer, tail *string, err *error, runs *int) *preflight {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	p := newPreflight(out, func(context.Context) (string, error) { *runs++; return *tail, *err })
	p.now = func() time.Time { return now }
	return p
}

// An agent refused a Mergepace tool: the worker prints what to allow and
// takes no work, until a later check passes.
func TestPreflightDeniedToolTakesNoWork(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	tail, err, runs := deniedResult, error(nil), 0
	p := preflightWith(&out, &tail, &err, &runs)
	if p.allowed(context.Background()) {
		t.Fatal("an agent refused Mergepace's tools must take no work")
	}
	for _, want := range []string{"mcp__claude_ai_mergepace", "can_merge", "takes no work", "permission settings"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, &out)
		}
	}
	// Not asked again before the retry time; still no work.
	if p.allowed(context.Background()) || runs != 1 {
		t.Fatalf("runs %d: a failed check waits for its retry", runs)
	}
	// After the fix and the retry time: passes, says so.
	tail = okResult
	now := p.now()
	p.now = func() time.Time { return now.Add(preflightRetry) }
	if !p.allowed(context.Background()) || runs != 2 || !strings.Contains(out.String(), "taking work") {
		t.Fatalf("runs %d, output %q", runs, &out)
	}
}

// A working agent passes silently, and is checked again only a day later.
func TestPreflightWorkingAgentPassesSilently(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	tail, err, runs := okResult, error(nil), 0
	p := preflightWith(&out, &tail, &err, &runs)
	first, second := p.allowed(context.Background()), p.allowed(context.Background())
	if !first || !second || runs != 1 || out.Len() != 0 {
		t.Fatalf("runs %d, output %q", runs, &out)
	}
	now := p.now()
	p.now = func() time.Time { return now.Add(preflightEvery) }
	p.allowed(context.Background())
	if runs != 2 {
		t.Fatalf("runs %d, want a new check after a day", runs)
	}
}

// Fail closed: no answer, an error or a reply without the word is no pass.
func TestPreflightFailsClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tail string
		err  error
	}{
		"empty":     {"", nil},
		"failed":    {`{"result":"PREFLIGHT_FAILED: no connector"}`, nil},
		"error":     {okResult, errors.New("exit status 1")},
		"no answer": {`{"result":"I stopped."}`, nil},
	} {
		if name == "error" {
			c.tail = ""
		}
		if v := preflightVerdict(c.tail, c.err); v == "" {
			t.Errorf("%s passed", name)
		}
	}
	if v := preflightVerdict(okResult, nil); v != "" {
		t.Fatalf("a working agent: %q", v)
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
	tail, err := okResult, error(nil)
	w.pre = preflightWith(out, &tail, &err, &runs)
	w.pre.passed, w.pre.at = true, w.pre.now()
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
	// No more work until a check passes: pass takes nothing (it re-checks
	// only after the retry time, so this asks nothing of the server).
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
	if !none.allowed(context.Background()) || !none.wait(context.Background()) {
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
	w.pre = newPreflight(&out, w.probe)
	return f, w, &out
}

// The worker's own check, with a fake agent whose result lists a refused
// Mergepace tool: the fix is printed and no work is taken (no start asked
// for). The check runs in a folder made like a start's, with a run's
// address, repository and tier but no key.
func TestWorkerCheckDeniedToolTakesNoWork(t *testing.T) {
	t.Parallel()
	var argv, env []string
	var dir string
	f, w, out := probeWork(t, func(ctx context.Context, a []string, e []string, _ string, o io.Writer) error {
		argv, env = a, e
		dir, _ = ctx.Value(dirKey{}).(string)
		io.WriteString(o, deniedResult)
		return nil
	})
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "mcp__claude_ai_mergepace") {
		t.Fatalf("output: %s", out)
	}
	f.mu.Lock()
	calls := strings.Join(f.calls, " ")
	f.mu.Unlock()
	if strings.Contains(calls, "/api/v1/next") || strings.Contains(calls, "start-key") {
		t.Fatalf("calls %s: a refused agent must take no work", calls)
	}
	if !strings.Contains(strings.Join(argv, " "), "repo_status") {
		t.Fatalf("argv %v: the check calls repo_status", argv)
	}
	if dir == "" || !strings.HasPrefix(dir, w.dir) {
		t.Fatalf("dir %q: want a folder made like a start's under %s", dir, w.dir)
	}
	has := map[string]bool{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		has[k] = true
	}
	for _, k := range []string{"MERGEPACE_URL", "MERGEPACE_REPO", "MERGEPACE_TIER"} {
		if !has[k] {
			t.Errorf("env lacks %s", k)
		}
	}
	for _, k := range []string{"MERGEPACE_TOKEN", "MERGEPACE_START_ID"} {
		if has[k] {
			t.Errorf("env has %s: a check never gets a run's key", k)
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
