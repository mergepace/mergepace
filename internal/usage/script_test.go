package usage

// Runs docs/agents/claude-code/mergepace-usage.sh on fixed transcripts
// against an httptest server. Skipped when sh or jq is missing.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const marker = "TOP-SECRET-TRANSCRIPT-TEXT"

const mainTranscript = `{"type":"user","message":{"role":"user","content":"` + marker + ` user"},"timestamp":"2026-11-05T10:00:00Z"}
{"type":"assistant","timestamp":"2026-11-05T10:00:05Z","message":{"id":"msg_1","model":"model-a","content":[{"type":"text","text":"` + marker + ` a"},{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"echo ` + marker + `"}}],"usage":{"input_tokens":10,"output_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"assistant","timestamp":"2026-11-05T10:00:06Z","message":{"id":"msg_1","model":"model-a","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{}}],"usage":{"input_tokens":10,"output_tokens":7,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
not json ` + marker + `
{"type":"assistant","timestamp":"2026-11-05T10:01:00Z","message":{"id":"msg_2","model":"model-b","content":[{"type":"tool_use","id":"tu_2","name":"Read","input":{}}],"usage":{"input_tokens":5,"output_tokens":4,"cache_read_input_tokens":200,"cache_creation_input_tokens":0}}}
`

const subTranscript = `{"type":"assistant","timestamp":"2026-11-05T10:02:00Z","message":{"id":"msg_3","model":"model-a","content":[{"type":"tool_use","id":"tu_3","name":"Grep","input":{}}],"usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}}
`

type scriptRun struct {
	code   int
	stdout string
	stderr string
}

func runScript(t *testing.T, input map[string]any, env []string) scriptRun {
	t.Helper()
	script, err := filepath.Abs("../../docs/agents/claude-code/mergepace-usage.sh")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(input)
	cmd := exec.Command("sh", script)
	cmd.Stdin = strings.NewReader(string(b))
	cmd.Env = append(os.Environ(), "MERGEPACE_URL=", "MERGEPACE_TOKEN=", "MERGEPACE_USAGE_MODE=")
	cmd.Env = append(cmd.Env, env...)
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return scriptRun{code, so.String(), se.String()}
}

type fixture struct {
	dir, transcript string
	srv             *httptest.Server
	mu              sync.Mutex
	bodies          []string
	auth            []string
}

func newFixture(t *testing.T, withSub bool) *fixture {
	t.Helper()
	for _, tool := range []string{"sh", "jq", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is missing", tool)
		}
	}
	f := &fixture{dir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(f.dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript = filepath.Join(f.dir, "sess.jsonl")
	if err := os.WriteFile(f.transcript, []byte(mainTranscript), 0o644); err != nil {
		t.Fatal(err)
	}
	if withSub {
		sd := filepath.Join(f.dir, "sess", "subagents")
		if err := os.MkdirAll(sd, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "agent-x.jsonl"), []byte(subTranscript), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, string(b))
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) run(t *testing.T, event string, extra map[string]any, env ...string) scriptRun {
	in := map[string]any{"hook_event_name": event, "transcript_path": f.transcript, "cwd": f.dir, "session_id": "sess-1"}
	for k, v := range extra {
		in[k] = v
	}
	env = append([]string{"MERGEPACE_URL=" + f.srv.URL, "MERGEPACE_TOKEN=mpt_key", "MERGEPACE_REPO=acme/app"}, env...)
	return runScript(t, in, env)
}

func (f *fixture) report(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) != 1 {
		t.Fatalf("want 1 report, got %d", len(f.bodies))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(f.bodies[0]), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestScriptSumsDedupAndSubagents(t *testing.T) {
	f := newFixture(t, true)
	if r := f.run(t, "SessionEnd", nil); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	m := f.report(t)
	tok := m["tokens"].(map[string]any)
	// msg_1 once (the larger output), msg_2, and the subagent's msg_3.
	want := map[string]float64{"read": 16, "written": 13, "cache_read": 303, "cache_write": 24}
	for k, v := range want {
		if tok[k] != v {
			t.Errorf("tokens.%s = %v, want %v", k, tok[k], v)
		}
	}
	if m["steps"] != float64(3) {
		t.Errorf("steps = %v, want 3", m["steps"])
	}
	if m["kind"] != "final" || m["source"] != "claude-code-hook" || m["repo"] != "acme/app" {
		t.Errorf("unexpected report: %v", m)
	}
	models := m["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %v", models)
	}
	if id, _ := m["report_id"].(string); id == "" {
		t.Error("no report_id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.auth[0] != "Bearer mpt_key" {
		t.Errorf("auth = %q", f.auth[0])
	}
}

func TestScriptWithoutSubagents(t *testing.T) {
	f := newFixture(t, false)
	f.run(t, "SessionEnd", nil)
	m := f.report(t)
	if m["tokens"].(map[string]any)["read"] != float64(15) || m["steps"] != float64(2) {
		t.Errorf("unexpected report: %v", m)
	}
}

func TestScriptSendsNoText(t *testing.T) {
	f := newFixture(t, true)
	f.run(t, "Stop", nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) != 1 || strings.Contains(f.bodies[0], marker) {
		t.Fatalf("body missing or holds transcript text: %v", f.bodies)
	}
}

func TestScriptSnapshotOrFinalByEvent(t *testing.T) {
	for event, kind := range map[string]string{"Stop": "snapshot", "PreToolUse": "snapshot", "SessionEnd": "final"} {
		f := newFixture(t, false)
		f.run(t, event, map[string]any{"tool_name": "mcp__Mergepace__next_task"})
		if got := f.report(t)["kind"]; got != kind {
			t.Errorf("%s sent %v, want %s", event, got, kind)
		}
	}
}

func TestScriptStartIDAndAgentFromFile(t *testing.T) {
	f := newFixture(t, false)
	f.run(t, "Stop", nil)
	m := f.report(t)
	if _, ok := m["start_id"]; ok {
		t.Errorf("start_id sent without .git/mergepace-agent: %v", m)
	}
	if _, ok := m["agent"]; ok {
		t.Errorf("agent sent without .git/mergepace-agent: %v", m)
	}

	f = newFixture(t, false)
	if err := os.WriteFile(filepath.Join(f.dir, ".git", "mergepace-agent"), []byte("agent=Builder-A-s-7f3c01a9b2\nstart_id=s-7f3c01a9b2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.run(t, "Stop", nil)
	m = f.report(t)
	if m["start_id"] != "s-7f3c01a9b2" || m["agent"] != "builder-a" || m["role"] != "builder" {
		t.Errorf("unexpected report: %v", m)
	}
}

func TestScriptServerDownExitsZero(t *testing.T) {
	f := newFixture(t, false)
	url := f.srv.URL
	f.srv.Close()
	r := f.run(t, "SessionEnd", nil, "MERGEPACE_URL="+url)
	if r.code != 0 || r.stdout != "" || strings.Count(strings.TrimSpace(r.stderr), "\n") != 0 || r.stderr == "" {
		t.Errorf("want exit 0, no stdout and one stderr line: %+v", r)
	}
}

func TestScriptBadInputsExitZero(t *testing.T) {
	f := newFixture(t, false)
	r := runScript(t, map[string]any{"hook_event_name": "Stop", "transcript_path": filepath.Join(f.dir, "nope.jsonl"), "cwd": f.dir}, nil)
	if r.code != 0 || r.stderr == "" {
		t.Errorf("missing transcript: %+v", r)
	}
	r = runScript(t, map[string]any{"hook_event_name": "Other", "transcript_path": f.transcript, "cwd": f.dir}, nil)
	if r.code != 0 {
		t.Errorf("unknown event: %+v", r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) != 0 {
		t.Errorf("sent %d reports", len(f.bodies))
	}
}

func TestScriptOptionBBlocksOnce(t *testing.T) {
	f := newFixture(t, false)
	url := f.srv.URL
	f.srv.Close()
	env := []string{"MERGEPACE_URL=" + url, "MERGEPACE_USAGE_MODE=agent"}
	r := f.run(t, "Stop", nil, env...)
	var out struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &out) != nil || out.Decision != "block" {
		t.Fatalf("want a block: %+v", r)
	}
	if !strings.Contains(out.Reason, "report_usage") || !strings.Contains(out.Reason, `"kind":"final"`) || strings.Contains(out.Reason, marker) {
		t.Errorf("reason: %s", out.Reason)
	}
	// The loop guard, and the once-per-session marker.
	if r := f.run(t, "Stop", map[string]any{"stop_hook_active": true}, env...); r.stdout != "" {
		t.Errorf("blocked while stop_hook_active: %s", r.stdout)
	}
	if r := f.run(t, "Stop", nil, env...); r.stdout != "" {
		t.Errorf("blocked twice: %s", r.stdout)
	}
	// PreToolUse never blocks.
	if r := f.run(t, "PreToolUse", nil, env...); r.stdout != "" {
		t.Errorf("blocked a tool call: %s", r.stdout)
	}
}

// Option B doesn't use MERGEPACE_URL, so a SessionEnd with no Stop before it
// doesn't ask for it; option A does.
func TestScriptOptionBNeverAsksForURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	const ask = "MERGEPACE_URL is not set"
	for _, event := range []string{"SessionEnd", "Stop"} {
		if r := f.run(t, event, nil, "MERGEPACE_URL=", "MERGEPACE_USAGE_MODE=agent"); strings.Contains(r.stderr, ask) || r.code != 0 {
			t.Errorf("option B %s asked for MERGEPACE_URL: %+v", event, r)
		}
	}
	if r := f.run(t, "SessionEnd", nil, "MERGEPACE_URL="); !strings.Contains(r.stderr, ask) || r.code != 0 {
		t.Errorf("option A didn't ask for MERGEPACE_URL: %+v", r)
	}
}

// A message with usage but no model and no timestamp still counts in the
// sums; it is only left out of the per-model list.
func TestScriptKeepsMessagesWithoutModelOrTimestamp(t *testing.T) {
	f := newFixture(t, false)
	extra := `{"type":"assistant","message":{"id":"msg_9","content":[],"usage":{"input_tokens":5,"output_tokens":7}}}` + "\n"
	if err := os.WriteFile(f.transcript, []byte(mainTranscript+extra), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, "SessionEnd", nil); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	m := f.report(t)
	tok := m["tokens"].(map[string]any)
	if tok["read"] != float64(20) || tok["written"] != float64(18) {
		t.Errorf("tokens = %v, want read 20 written 18", tok)
	}
	var written float64
	for _, x := range m["models"].([]any) {
		written += x.(map[string]any)["written"].(float64)
	}
	if written != 11 {
		t.Errorf("models written = %v, want 11 (the message without a model left out)", written)
	}
}

// A run Mergepace started without .git/mergepace-agent (a scheduled cloud
// session, #548) names its start ID and agent name in its own Mergepace
// calls: the report carries them, and nothing else from those calls. Other
// tools' inputs are never read for them, and the file wins when it is there.
func TestScriptStartIDAndAgentFromMergepaceCalls(t *testing.T) {
	t.Parallel()
	call := func(id, name, input string) string {
		return `{"type":"assistant","timestamp":"2026-11-05T10:03:00Z","message":{"id":"` + id + `","model":"model-a","content":[{"type":"tool_use","id":"tu_` + id + `","name":"` + name + `","input":` + input + `}],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n"
	}
	other := call("m0", "Bash", `{"start_id":"s-0000aaaa","agent":"planner-z"}`)
	info := call("m1", "mcp__mergepace__start_info", `{"start_id":"s-89fefb9368","why":"`+marker+`"}`)
	next := call("m2", "mcp__mergepace__next_task", `{"agent":"Builder-A-s-89fefb9368","repo":"acme/app"}`)
	for _, tc := range []struct {
		name, transcript, file string
		start, agent, role     string
	}{
		{"start_info and next_task", mainTranscript + other + info + next, "", "s-89fefb9368", "builder-a", "builder"},
		{"start ID from the agent name", mainTranscript + next, "", "s-89fefb9368", "builder-a", "builder"},
		{"another tool only", mainTranscript + other, "", "", "", ""},
		{"a name that isn't one", mainTranscript + call("m3", "mcp__mergepace__next_task", `{"agent":"bad name\nstart_id=s-1234abcd"}`), "", "", "", ""},
		{"the file wins", mainTranscript + info + next, "agent=reviewer-b-s-7f3c01a9b2\nstart_id=s-7f3c01a9b2\n", "s-7f3c01a9b2", "reviewer-b", "reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, false)
			if err := os.WriteFile(f.transcript, []byte(tc.transcript), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(f.dir, ".git", "mergepace-agent"), []byte(tc.file), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if r := f.run(t, "SessionEnd", nil); r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			m := f.report(t)
			for k, want := range map[string]string{"start_id": tc.start, "agent": tc.agent, "role": tc.role} {
				got, ok := m[k]
				if want == "" && ok || want != "" && got != want {
					t.Errorf("%s = %v, want %q", k, got, want)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if strings.Contains(f.bodies[0], marker) {
				t.Errorf("the report holds a tool call's text: %s", f.bodies[0])
			}
		})
	}
}
