package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	mpusage "github.com/mergepace/mergepace/internal/usage"
)

// #6199: an improver start with rule setup that start_info can't tell about
// runs with the setup run's text; other rules keep the improver's.
func TestWorkSetupStartWithoutStartInfo(t *testing.T) {
	t.Parallel()
	for rule, want := range map[string]string{"setup": prompts.Setup("acme/app"), "improver": prompts.Improver("acme/app")} {
		f := &fakeWork{auth: map[string]string{}, work: true, status: map[string]int{"/api/v1/starts/s-0000000001": http.StatusInternalServerError}}
		srv := httptest.NewServer(f.handler(t))
		var stdin string
		w := newTestWorker(f, srv, "improver", func(_ context.Context, _, _ []string, in string, _ io.Writer) error {
			stdin = in
			return nil
		})
		if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{rule: rule, lookup: true}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if !strings.HasPrefix(stdin, want+"\n\n") {
			t.Errorf("rule %q: stdin %q, want its own role text", rule, stdin)
		}
	}
}

// #6587: a run never loads the person's Mergepace connector. With an agent
// adapter, the argv and environment the adapter asks for turn the account's
// connectors off, the run's mergepace is this binary, and the start text
// names the mergepace command, though this run has no git access from
// Mergepace (an older server: no handOffLine).
func TestWorkRunUsesTheMergepaceCommand(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var gotArgv, gotEnv []string
	w := newTestWorker(f, srv, "builder", func(_ context.Context, argv, env []string, _ string, _ io.Writer) error {
		gotArgv, gotEnv = argv, env
		return nil
	})
	w.agent, w.tiers = "claude", map[string]string{"standard": ""}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(gotArgv, "--strict-mcp-config") {
		t.Errorf("argv %q has no --strict-mcp-config", gotArgv)
	}
	if task := gotArgv[len(gotArgv)-1]; !strings.HasSuffix(task, commandsLine) || strings.Contains(task, handOffLine) {
		t.Errorf("start text %q, want it to end with the command line only", task)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := lastEnv(gotEnv, "ENABLE_CLAUDEAI_MCP_SERVERS"); got != "false" {
		t.Errorf("ENABLE_CLAUDEAI_MCP_SERVERS=%q, want false", got)
	}
	if path := lastEnv(gotEnv, "PATH"); !strings.HasPrefix(path, filepath.Dir(exe)+string(os.PathListSeparator)) {
		t.Errorf("PATH %q doesn't start with this mergepace's folder %q", path, filepath.Dir(exe))
	}
}

// Any command, and any role, gets the command line too (on stdin), and no
// adapter's variables.
func TestWorkAnyCommandGetsTheCommandLine(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var gotStdin string
	var gotEnv []string
	w := newTestWorker(f, srv, "reviewer", func(_ context.Context, _, env []string, stdin string, _ io.Writer) error {
		gotStdin, gotEnv = stdin, env
		return nil
	})
	if err := w.runStart(context.Background(), "acme/app", "mpt_START", "s-0000000001", []int{7}, "standard"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(gotStdin, commandsLine) {
		t.Errorf("stdin %q, want it to end with the command line", gotStdin)
	}
	if lastEnv(gotEnv, "ENABLE_CLAUDEAI_MCP_SERVERS") != "" {
		t.Error("a command that isn't an adapter got an adapter's variables")
	}
}

// The command line names only commands mergepace has, each for the tool
// it stands for.
func TestCommandsLineNamesRealCommands(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"start-info", "next", "claim", "add-files", "renew", "release", "can-merge", "approve", "MERGEPACE_TOKEN", "Don't use a Mergepace connector"} {
		if !strings.Contains(commandsLine, c) {
			t.Errorf("command line lacks %q", c)
		}
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"start-info", "next", "claim", "add-files", "renew", "release", "can-merge", "approve"} {
		if !strings.Contains(string(src), `"`+c+`"`) {
			t.Errorf("main.go has no %q command", c)
		}
	}
}

func TestAgentPath(t *testing.T) {
	t.Parallel()
	sep := string(os.PathListSeparator)
	self := func() (string, error) { return filepath.Join("opt", "mp", "mergepace"), nil }
	if got, want := agentPath(self, "a"+sep+"b"), filepath.Join("opt", "mp")+sep+"a"+sep+"b"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := agentPath(self, ""); got != filepath.Join("opt", "mp") {
		t.Errorf("empty PATH: got %q", got)
	}
	broken := func() (string, error) { return "", errors.New("no") }
	if got := agentPath(broken, "a"); got != "a" {
		t.Errorf("unknown binary: got %q, want PATH as it is", got)
	}
}

// lastEnv is the value env gives name (the last one wins, as exec does).
func lastEnv(env []string, name string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == name {
			v = val
		}
	}
	return v
}

// #6617: a builder start fixing a pull request ends with its agent's last
// words, cleaned of the run's keys and anything like a secret, so
// Mergepace can post why it ended without a fix or an answer; a start for
// anything else ends with its key alone.
func TestWorkEndSendsLastWords(t *testing.T) {
	t.Parallel()
	final := `{"type":"result","result":"I stopped: the test needs a database. My key is mpt_START and the token: ghp_abcdefghijklmnopqrstuvwxyz0123456789."}` + "\n"
	for rule, check := range map[string]bool{"changes": true, "ci_failing": true, "merge": false, "conflict": false} {
		f := &fakeWork{auth: map[string]string{}, work: true,
			info: `{"why":{"rule":"` + rule + `","pr":9},"role_text":"Fix it."}`}
		srv := httptest.NewServer(f.handler(t))
		w := newTestWorker(f, srv, "builder", func(_ context.Context, _, _ []string, _ string, out io.Writer) error {
			io.WriteString(out, final)
			return nil
		})
		if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "standard", startWhy{lookup: true, prs: []int{9}}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		f.mu.Lock()
		sent := f.sent["/api/v1/work/end"]
		f.mu.Unlock()
		if sent["token"] != "mpt_START" {
			t.Fatalf("rule %s: work/end sent %v", rule, sent)
		}
		if !check {
			if _, ok := sent["check_silent"]; ok || sent["last_words"] != nil {
				t.Errorf("rule %s: sent %v, want the key alone", rule, sent)
			}
			continue
		}
		words, _ := sent["last_words"].(string)
		if sent["check_silent"] != true || !strings.HasPrefix(words, "I stopped: the test needs a database.") {
			t.Errorf("rule %s: sent %v, want the check and the last words", rule, sent)
		}
		if strings.Contains(words, "mpt_START") || strings.Contains(words, "ghp_") || !strings.Contains(words, "[hidden]") {
			t.Errorf("rule %s: last words %q show a key", rule, words)
		}
	}
}

// launcher.LastWords keeps the end of a long message, on one line, with
// keys hidden and plain long names kept.
func TestLastWordsCleaned(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 200) + "the end."
	if got := launcher.LastWords(long); len([]rune(got)) > launcher.MaxLastWords || len([]rune(got)) < launcher.MaxLastWords-1 || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "the end.") {
		t.Errorf("long message kept as %q", got)
	}
	for in, want := range map[string]string{
		"line one\nline two\u202e":                        "line one line two",
		"password=hunter2 and Bearer abcdefghijklmnop":    "password=[hidden] and Bearer [hidden]",
		"TestDecideSilentEndsWithAVeryLongNameIndeed ran": "TestDecideSilentEndsWithAVeryLongNameIndeed ran",
		"key 0123456789abcdef0123456789abcdef01234567":    "key [hidden]",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE...":        "[hidden]",
	} {
		if got := launcher.LastWords(in); got != want {
			t.Errorf("LastWords(%q) = %q, want %q", in, got, want)
		}
	}
}

// #83: the worker, not the agent, writes the run's name where the usage hook
// reads it, and only into a clone.
func TestWriteRunName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRunName(dir, "builder-a-s-7f3c01a9b2", "s-7f3c01a9b2")
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatal("wrote under .git in a folder that is no clone")
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRunName(dir, "builder-a-s-7f3c01a9b2", "s-7f3c01a9b2\nagent=evil")
	got, err := os.ReadFile(filepath.Join(dir, ".git", "mergepace-agent"))
	if err != nil {
		t.Fatal(err)
	}
	want := "agent=builder-a-s-7f3c01a9b2\nstart_id=s-7f3c01a9b2-agent-evil\n"
	if string(got) != want {
		t.Errorf("file = %q, want %q", got, want)
	}
}

// next_task's task_fields reach the agent's start message, once (#623).
func TestNextAnswerCarriesTaskFields(t *testing.T) {
	t.Parallel()

	var res nextAnswer
	in := `{"status":"assigned","task":{"ref":"#7","title":"T","body":"b","done_when":"d"},"lease":{"id":"L1"},"task_fields":{"what":"Why.","done_when":["d"],"how_to_check":"go test","not_in_task":"The page."}}`
	if err := json.Unmarshal([]byte(in), &res); err != nil || res.TaskFields == nil {
		t.Fatalf("decode: %v, fields %v", err, res.TaskFields)
	}
	m := prompts.StartMessage(prompts.Start{Repo: "a/b", StartID: "s-1", Given: &prompts.Given{Ref: "#7", Source: "github", Title: "T", ClaimID: "L1", Fields: *res.TaskFields}})
	for _, want := range []string{"Why.\n", "Done when:\n  - d\n", "How to check: go test\n", "Not in this task: The page.\n"} {
		if !strings.Contains(m, want) {
			t.Errorf("message lacks %q:\n%s", want, m)
		}
	}
}

// next_task's resume_note reaches the agent's start message (#1473).
func TestNextAnswerCarriesTheResumeNote(t *testing.T) {
	t.Parallel()
	var res nextAnswer
	in := `{"status":"assigned","task":{"ref":"#7","title":"T","body":"b"},"lease":{"id":"L1"},"resume_note":"Start from its saved branch x.\n"}`
	if err := json.Unmarshal([]byte(in), &res); err != nil {
		t.Fatal(err)
	}
	if m := prompts.StartMessage(prompts.Start{Repo: "a/b", StartID: "s-1", Given: givenTask(res)}); strings.Count(m, "Start from its saved branch x.") != 1 {
		t.Errorf("the message lacks the note:\n%s", m)
	}
}

// #1624: an agent whose provider refused for credits ends its run with a
// final report of end plan_limit, naming the provider and the reset, and
// the worker says on the machine what happens next. The provider's words
// are never sent.
func TestWorkReportsAStopForCredits(t *testing.T) {
	t.Parallel()
	f := &fakeWork{auth: map[string]string{}, work: true,
		next: `{"status":"assigned","task":{"ref":"#7","title":"t"},"lease":{"id":"L1","expires":"` + time.Now().Add(time.Hour).Format(time.RFC3339Nano) + `"}}`}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	var sent []mpusage.Report
	w := newTestWorker(f, srv, "builder", func(_ context.Context, _, _ []string, _ string, out io.Writer) error {
		io.WriteString(out, `{"type":"result","is_error":true,"num_turns":1,"session_id":"s","result":"Claude AI usage limit reached|4102444800 key sk-secret-1"}`+"\n")
		return errors.New("exit status 1")
	})
	var screen strings.Builder
	w.agent, w.out = "claude", &screen
	w.report = func(_ context.Context, _ string, r mpusage.Report) error { sent = append(sent, r); return nil }
	w.pass(context.Background())
	if len(sent) != 1 {
		t.Fatalf("reports: %+v", sent)
	}
	r := sent[0]
	if r.Kind != "final" || r.End != mpusage.EndPlanLimit || r.Provider != "anthropic" || r.ResetsAt != "2100-01-01T00:00:00Z" || *r.Tokens.Read != 0 {
		t.Fatalf("report: %+v", r)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), "sk-secret") || strings.Contains(string(b), "usage limit") {
		t.Fatalf("the provider's words were sent: %s", b)
	}
	if !strings.Contains(screen.String(), "out of credits or of its allowance") || !strings.Contains(screen.String(), "tries again at") {
		t.Fatalf("the machine wasn't told: %q", screen.String())
	}
}
