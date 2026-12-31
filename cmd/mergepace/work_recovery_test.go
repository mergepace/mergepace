package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recoveryInfo is start_info's answer for a recovery start (#171).
const recoveryInfo = `{"start_id":"s-0000000001","repo":"acme/app","role":"recovery","why":{"rule":"recovery"},"role_text":"RECOVERY TEXT"}`

// claudeResult is a Claude Code result line with usage, so the run reports it.
const claudeResult = `{"type":"result","is_error":false,"num_turns":1,"session_id":"s","usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}` + "\n"

// #171: a recovery start on a builder worker with --open-pr runs as a
// recovery run: it gets the server's recovery text only, asks for no git
// access, takes no task, opens no pull request and pushes nothing, though
// the agent left a change; its usage says role recovery.
func TestWorkRecoveryStartOnABuilderOpensNoPR(t *testing.T) {
	t.Parallel()
	bare := bareOrigin(t)
	f := &fakeWork{auth: map[string]string{}, info: recoveryInfo, git: `{"kind":"none"}`,
		status: map[string]int{"/api/v1/usage": http.StatusForbidden}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	marker := filepath.Join(t.TempDir(), "opened")
	var stdin string
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, argv, _ []string, _ string, out io.Writer) error {
		stdin = argv[len(argv)-1] // Claude Code gets the text as its last argument
		dir, _ := ctx.Value(dirKey{}).(string)
		if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte("left behind\n"), 0o600); err != nil {
			t.Error(err)
		}
		io.WriteString(out, claudeResult)
		return nil
	})
	w.agent, w.tiers = "claude", map[string]string{"standard": ""}
	w.clone, w.openPR, w.dir = bare, "touch "+marker, t.TempDir()
	if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{rule: "recovery", lookup: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stdin, "RECOVERY TEXT\n\n") || strings.Contains(stdin, handOffLine) {
		t.Fatalf("the agent's text:\n%s", stdin)
	}
	f.mu.Lock()
	calls, role := slices.Clone(f.calls), f.sent["/api/v1/usage"]["role"]
	f.mu.Unlock()
	for _, c := range []string{"/api/v1/work/git", "/api/v1/next"} {
		if slices.Contains(calls, c) {
			t.Errorf("calls %v include %s", calls, c)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the --open-pr command ran (%v)", err)
	}
	if b := branches(t, bare); b != "main" {
		t.Errorf("branches %q, want main alone", b)
	}
	if role != "recovery" {
		t.Errorf("usage role %v, want recovery", role)
	}
}

// An agent user's runner gets no --git and no --open-pr for a recovery run.
func TestAgentRunArgvRecovery(t *testing.T) {
	t.Parallel()
	w := &workCmd{key: workerKey{Token: "mpt_WORKER", Role: "builder"}, runAs: "mp-builder", runner: "/opt/mergepace"}
	got := strings.Join(w.agentRunArgv(context.Background(), "recovery", "acme/app", "s-1", []string{"./a"}, nil), " ")
	if strings.Contains(got, "--git") || strings.Contains(got, "--open-pr") {
		t.Fatalf("argv %q", got)
	}
	if got := strings.Join(w.agentRunArgv(context.Background(), "builder", "acme/app", "s-1", []string{"./a"}, nil), " "); !strings.Contains(got, "--git") {
		t.Fatalf("a builder run lost --git: %q", got)
	}
}

// A recovery start whose start_info failed ends without running the agent,
// on a worker of any role: never with that role's own text.
func TestWorkRecoveryStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"builder", "reviewer", "recovery"} {
		f := &fakeWork{auth: map[string]string{}, status: map[string]int{"/api/v1/starts/s-0000000001": http.StatusForbidden}}
		srv := httptest.NewServer(f.handler(t))
		ran := false
		var out bytes.Buffer
		w := newTestWorker(f, srv, role, func(context.Context, []string, []string, string, io.Writer) error { ran = true; return nil })
		w.out = &out
		err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{rule: "recovery", lookup: true})
		srv.Close()
		if err != nil || ran {
			t.Fatalf("%s: err %v, ran %v", role, err, ran)
		}
		if !strings.Contains(out.String(), "ends without running the agent") {
			t.Errorf("%s: out %q", role, out.String())
		}
		if slices.Contains(f.calls, "/api/v1/next") {
			t.Errorf("%s: took a task: %v", role, f.calls)
		}
	}
}

// A CI sign-in for a recovery start is accepted, --role doesn't refuse it,
// and it runs with the server's recovery text only; when start_info fails,
// it ends without running the agent.
func TestCIRecoveryStart(t *testing.T) {
	noLogin(t)
	f := &fakeWork{auth: map[string]string{}, info: recoveryInfo}
	h := f.handler(t)
	login := `{"token":"mpt_CISTART","start_id":"s-0000000001","repo":"acme/app","role":"recovery","tier":"standard","rule":"recovery"}`
	mp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ci-login" {
			h.ServeHTTP(w, r)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, r.URL.Path)
		f.mu.Unlock()
		io.WriteString(w, login)
	}))
	defer mp.Close()
	runner := fakeRunner(t, mp.URL)
	defer runner.Close()
	t.Setenv("MERGEPACE_URL", mp.URL)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", runner.URL+"/token?api-version=2.0")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "REQ-TOKEN")
	var out bytes.Buffer
	var stdin string
	ran := false
	w := &workCmd{agent: "./a", tiers: map[string]string{"standard": ""}, name: "ci", out: &out, client: http.DefaultClient,
		run: func(_ context.Context, _, _ []string, in string, _ io.Writer) error {
			ran, stdin = true, in
			return nil
		}}
	if err := w.ciRun(context.Background(), "builder", ""); err != nil {
		t.Fatalf("recovery start with --role builder: %v", err)
	}
	if !ran || !strings.HasPrefix(stdin, "RECOVERY TEXT\n\n") {
		t.Fatalf("ran %v, the agent's text:\n%s", ran, stdin)
	}
	if want := "/api/v1/ci-login /api/v1/starts/s-0000000001 /api/v1/work/end"; strings.Join(f.calls, " ") != want {
		t.Fatalf("calls %v, want %s", f.calls, want)
	}
	// start_info failed: the run ends without the agent.
	f.calls, ran = nil, false
	f.status = map[string]int{"/api/v1/starts/s-0000000001": http.StatusServiceUnavailable}
	out.Reset()
	if err := w.ciRun(context.Background(), "", ""); err != nil || ran {
		t.Fatalf("without start_info: err %v, ran %v", err, ran)
	}
	if !strings.Contains(out.String(), "ends without running the agent") {
		t.Fatalf("without start_info:\n%s", out.String())
	}
}
