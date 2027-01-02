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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// The argv each start runs, per adapter and tier, from the worker's choices.
func TestWorkTiersArgv(t *testing.T) {
	str := func(s string) *string { return &s }
	cases := []struct {
		name  string
		agent string
		c     tierChoice
		want  map[string]string // tier → argv
	}{
		{"claude default: standard only, with defaults and preset", "claude", tierChoice{}, map[string]string{
			"standard": "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model sonnet -- T",
		}},
		{"claude --tiers serves all three with presets", "claude", tierChoice{tiers: "light, standard,strong"}, map[string]string{
			"light":    "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model haiku -- T",
			"standard": "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model sonnet -- T",
			"strong":   "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model opus -- T",
		}},
		{"--strong replaces the preset and serves strong; --args come before the tier's", "claude",
			tierChoice{override: map[string]string{"strong": "--model my-big", "light": ""}, base: "--max-turns 9"}, map[string]string{
				"standard": "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --max-turns 9 --model sonnet -- T",
				"strong":   "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --max-turns 9 --model my-big -- T",
			}},
		// Saved before --standard existed: the standard model in --args, the
		// strong one in --strong. The tier's own --model must come last, so
		// strong tasks still run on it, and the preset mustn't replace X.
		{"saved --args model and --strong model keep their tiers", "claude",
			tierChoice{base: "--model X", override: map[string]string{"strong": "--model Y"}}, map[string]string{
				"standard": "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model X -- T",
				"strong":   "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model X --model Y -- T",
			}},
		{"codex --args reasoning effort leaves the presets out", "codex",
			tierChoice{tiers: "light,standard", base: "-c model_reasoning_effort=high"}, map[string]string{
				"light":    "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=high -- T",
				"standard": "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=high -- T",
			}},
		{"--agent-args replaces the defaults", "claude", tierChoice{agentArgs: str("--allowedTools Read")}, map[string]string{
			"standard": "claude -p --output-format json --strict-mcp-config --allowedTools Read --model sonnet -- T",
		}},
		{"--agent-args \"\" drops them", "codex", tierChoice{agentArgs: str(""), tiers: "strong"}, map[string]string{
			"strong": "codex exec --json --skip-git-repo-check -c model_reasoning_effort=high -- T",
		}},
		{"codex tiers set reasoning effort only", "codex", tierChoice{tiers: "light,standard,strong"}, map[string]string{
			"light":    "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=low -- T",
			"standard": "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=medium -- T",
			"strong":   "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=high -- T",
		}},
		{"codex --standard override", "codex", tierChoice{override: map[string]string{"standard": "-m my-model"}}, map[string]string{
			"standard": "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -m my-model -- T",
		}},
		{"any command: no defaults, no presets", "./a", tierChoice{base: "--x", override: map[string]string{"light": "--small"}}, map[string]string{
			"light":    "sh -c ./a --x --small",
			"standard": "sh -c ./a --x",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := agentpkg.For(c.agent)
			tiers, err := workTiers(a, c.c)
			if err != nil {
				t.Fatal(err)
			}
			if len(tiers) != len(c.want) {
				t.Fatalf("serves %v, want %d tiers", tiers, len(c.want))
			}
			w := &workCmd{agent: c.agent, tiers: tiers}
			for tier, want := range c.want {
				argv, stdin := w.argv(tier, "T")
				if strings.HasPrefix(c.agent, "./") {
					if stdin != "T" || len(argv) != 3 {
						t.Fatalf("%s: argv %q stdin %q", tier, argv, stdin)
					}
					if runtime.GOOS == "windows" {
						continue
					}
				}
				if got := strings.Join(argv, " "); got != want {
					t.Errorf("%s:\n got %q\nwant %q", tier, got, want)
				}
			}
		})
	}
}

func TestWorkTiersRefused(t *testing.T) {
	claude, _ := agentpkg.For("claude")
	s := ""
	for _, c := range []struct {
		a    agentpkg.Adapter
		c    tierChoice
		want string
	}{
		{claude, tierChoice{tiers: "huge"}, `"huge" isn't a tier`},
		{claude, tierChoice{tiers: "light,"}, `"" isn't a tier`},
		{nil, tierChoice{tiers: "strong"}, `--strong "<args>"`},
		{nil, tierChoice{agentArgs: &s}, "has none"},
	} {
		if _, err := workTiers(c.a, c.c); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.c, err, c.want)
		}
	}
	// A command serving strong with its own arguments is fine.
	if got, err := workTiers(nil, tierChoice{tiers: "standard,strong", override: map[string]string{"strong": "--big"}}); err != nil || got["strong"] != "--big" {
		t.Fatalf("%v %v", got, err)
	}
}

// A task offered on a tier the worker doesn't serve runs with the nearest
// served tier upward.
func TestWorkTierArgsNearestUpward(t *testing.T) {
	w := &workCmd{tiers: map[string]string{"standard": "S", "strong": "B"}}
	for tier, want := range map[string]string{"light": "S", "standard": "S", "strong": "B", "": "S", "odd": "S"} {
		if got := w.tierArgs(tier); got != want {
			t.Errorf("%q: %q, want %q", tier, got, want)
		}
	}
	w.tiers = map[string]string{"light": "L"}
	if got := w.tierArgs("strong"); got != "L" {
		t.Errorf("above every served tier: %q, want the strongest", got)
	}
	// A tier name the worker doesn't know never runs on a weaker tier.
	w.tiers = map[string]string{"light": "L", "strong": "B"}
	for _, tier := range []string{"odd", ""} {
		if got := w.tierArgs(tier); got != "B" {
			t.Errorf("unknown tier %q: %q, want the strongest", tier, got)
		}
	}
}

// Arguments saved for --args or a --<tier> before the headless defaults
// existed must not quietly get looser next to them (a repeated tool list adds
// up): the worker refuses them unless --agent-args replaces the defaults.
func TestWorkTiersArgsClashWithDefaults(t *testing.T) {
	for _, c := range []struct {
		agent string
		c     tierChoice
		want  string
	}{
		{"claude", tierChoice{base: `--allowedTools Bash(git:*)`}, "--args sets --allowedTools"},
		{"claude", tierChoice{base: "--permission-mode=plan"}, "--permission-mode=plan"},
		{"claude", tierChoice{override: map[string]string{"strong": "--model opus --allowed-tools Read"}}, "--strong sets --allowed-tools"},
		{"codex", tierChoice{base: "--sandbox read-only"}, "--args sets --sandbox"},
		{"codex", tierChoice{base: "-s read-only"}, "-s"},
		{"codex", tierChoice{base: "-c sandbox_workspace_write.network_access=false"}, "sandbox_workspace_write.network_access=false"},
		{"codex", tierChoice{base: "--config=sandbox_mode=read-only"}, "sandbox_mode=read-only"},
		{"codex", tierChoice{tiers: "light", override: map[string]string{"light": "--full-auto"}}, "--light sets --full-auto"},
		{"claude", tierChoice{base: "--settings perms.json"}, "--args sets --settings"},
		{"codex", tierChoice{base: "-p readonly"}, "--args sets -p"},
		{"codex", tierChoice{base: "--profile readonly"}, "--args sets --profile"},
		{"codex", tierChoice{base: "-csandbox_mode=read-only"}, "sandbox_mode=read-only"},
		{"codex", tierChoice{override: map[string]string{"strong": "-c=sandbox_mode=read-only"}}, "--strong sets sandbox_mode=read-only"},
	} {
		a, _ := agentpkg.For(c.agent)
		_, err := workTiers(a, c.c)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "--agent-args") {
			t.Errorf("%s %+v: %v, want a refusal naming %q and --agent-args", c.agent, c.c, err, c.want)
		}
		// With --agent-args the person chose every option themselves.
		own := "--agent-args-chosen"
		c.c.agentArgs = &own
		if _, err := workTiers(a, c.c); err != nil {
			t.Errorf("%s %+v with --agent-args: %v", c.agent, c.c, err)
		}
	}
	// Options the defaults don't set are fine.
	for agent, base := range map[string]string{"claude": "--max-turns 40 --disallowedTools WebFetch", "codex": "-c model_reasoning_effort=high -m gpt"} {
		a, _ := agentpkg.For(agent)
		if _, err := workTiers(a, tierChoice{base: base}); err != nil {
			t.Errorf("%s %q: %v", agent, base, err)
		}
	}
}

func TestWorkPrint(t *testing.T) {
	a, _ := agentpkg.For("claude")
	tiers, _ := workTiers(a, tierChoice{tiers: "light,strong"})
	var b bytes.Buffer
	(&workCmd{agent: "claude", tiers: tiers}).printWork(&b)
	out := b.String()
	for _, want := range []string{
		"Agent: Claude Code (claude, docs/agents/claude.md)",
		"light:    claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model haiku -- '<task>'",
		"strong:   claude",
		"Headless defaults: --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash (replace them with --agent-args",
		"don't limit the network",
		"Tier presets: light: --model haiku · standard: --model sonnet · strong: --model opus",
		"Check: claude --version · Install: npm install -g @anthropic-ai/claude-code · Sign in: claude",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "standard: claude") {
		t.Errorf("standard isn't served:\n%s", out)
	}
	b.Reset()
	(&workCmd{agent: "./my agent", tiers: map[string]string{"standard": ""}}).printWork(&b)
	if !strings.Contains(b.String(), "the command './my agent'") || !strings.Contains(b.String(), "no headless defaults") {
		t.Errorf("any command:\n%s", b.String())
	}
}

// A missing agent: mergepace work says how to install it and sign in, and
// exits before signing in or asking for work.
func TestWorkAgentMissing(t *testing.T) {
	noLogin(t)
	old, oldI := checkAgent, workInteractive
	t.Cleanup(func() { checkAgent, workInteractive = old, oldI })
	workInteractive = func() bool { return true }
	var checked []string
	checkAgent = func(_ context.Context, argv []string) (string, error) {
		checked = argv
		return "", errors.New("codex isn't on this computer's PATH")
	}
	err := runWork([]string{"--agent", "codex"})
	if err == nil || !strings.Contains(err.Error(), "Install it with: npm install -g @openai/codex") || !strings.Contains(err.Error(), "sign in with: codex login") {
		t.Fatalf("err %v", err)
	}
	if strings.Join(checked, " ") != "codex --version" {
		t.Fatalf("checked %q", checked)
	}
	// Any command isn't checked; --print checks nothing and signs in to nothing.
	checked = nil
	if err := runWork([]string{"--agent", "codex", "--print", "--tiers", "strong"}); err != nil || checked != nil {
		t.Fatalf("--print: %v, checked %q", err, checked)
	}
	if err := runWork([]string{"--agent", "./a"}); err == nil || checked != nil || !strings.Contains(err.Error(), "mergepace login") {
		t.Fatalf("any command: %v, checked %q", err, checked)
	}
	// Installed: it goes on to signing in.
	checkAgent = func(context.Context, []string) (string, error) { return "", nil }
	if err := runWork([]string{"--agent", "claude"}); err == nil || !strings.Contains(err.Error(), "mergepace login") {
		t.Fatalf("installed: %v", err)
	}
}

// The real check finds a program on PATH and runs it.
func TestCheckAgentRuns(t *testing.T) {
	if _, err := checkAgent(context.Background(), []string{"no-such-agent-mergepace"}); err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Fatalf("missing: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if _, err := checkAgent(context.Background(), []string{"sh", "-c", "exit 3"}); err == nil {
		t.Fatal("a failing check passed")
	}
	if _, err := checkAgent(context.Background(), []string{"sh", "-c", "exit 0"}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkSettingsAgentChoices(t *testing.T) {
	p := filepath.Join(t.TempDir(), "work.json")
	os.WriteFile(p, []byte(`{"agent":"claude","tiers":"light,strong","standard":"--model x","agent-args":""}`), 0o600)
	s, err := readWorkSettings(p)
	if err != nil || s.Tiers != "light,strong" || s.Standard != "--model x" || s.AgentArgs == nil || *s.AgentArgs != "" {
		t.Fatalf("%+v %v", s, err)
	}
	os.WriteFile(p, []byte(`{"agent":"claude"}`), 0o600)
	if s, _ := readWorkSettings(p); s.AgentArgs != nil {
		t.Fatal("no agent-args keeps the defaults")
	}
}

func TestPrintWorkNotesPresetReplacedWithoutModel(t *testing.T) {
	a, _ := agentpkg.For("claude")
	tiers, err := workTiers(a, tierChoice{override: map[string]string{"standard": "--verbose"}})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	(&workCmd{agent: "claude", tiers: tiers}).printWork(&b)
	if !strings.Contains(b.String(), "Note: standard tasks run with no model") {
		t.Errorf("missing note:\n%s", b.String())
	}
}

func TestPrintWorkNoNoteWithoutOverride(t *testing.T) {
	a, _ := agentpkg.For("claude")
	tiers, err := workTiers(a, tierChoice{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	(&workCmd{agent: "claude", tiers: tiers}).printWork(&b)
	if strings.Contains(b.String(), "Note:") {
		t.Errorf("a note without any override:\n%s", b.String())
	}
}

// fakeAgent answers checkAgent: installed and signedIn say how each
// check goes.
func fakeAgent(t *testing.T, installed, signedIn *bool) {
	t.Helper()
	old := checkAgent
	t.Cleanup(func() { checkAgent = old })
	checkAgent = func(_ context.Context, argv []string) (string, error) {
		ok := *installed
		if len(argv) > 1 && (argv[1] == "auth" || argv[1] == "login") {
			ok = ok && *signedIn
		}
		if !ok {
			return "", errors.New("no")
		}
		return "", nil
	}
}

// Without a terminal, a worker whose agent isn't signed in keeps waiting:
// each wait says so (Mergepace offers it nothing), it takes no offer an
// older server sends anyway and asks for no work, and once the agent is
// signed in it says so at the next check, a minute on, and takes work.
func TestWorkWaitsUntilAgentSignedIn(t *testing.T) {
	installed, signedIn := true, false
	fakeAgent(t, &installed, &signedIn)
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	var mu sync.Mutex
	var states, names []string
	acks := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			mu.Lock()
			states = append(states, r.URL.Query().Get("agent_state"))
			names = append(names, r.URL.Query().Get("agent_name"))
			mu.Unlock()
			io.WriteString(w, `{"start":{"start_id":"s-0000abcd","repo":"acme/app","tier":"standard"}}`)
		case "/api/v1/work/ack":
			mu.Lock()
			acks++
			mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","tier":"standard"}`)
		case "/api/v1/work/peek":
			t.Error("a worker whose agent isn't signed in asked for work")
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	w := newTestWorker(f, srv, "builder", nil)
	w.agent, w.slots = "claude", newSlots(1)
	var pauses []time.Duration
	w.sleep = func(_ context.Context, d time.Duration) bool { pauses = append(pauses, d); return true }
	a, _ := agentpkg.For("claude")
	w.ready = newAgentWatch(context.Background(), a, func(ctx context.Context) (string, []string) { return agentState(ctx, a, true), nil }, agentFix{}, &out)
	now := time.Now()
	w.ready.now = func() time.Time { return now }
	if !strings.Contains(out.String(), "Claude Code isn't signed in on this machine, so Mergepace offers this worker nothing until you run claude here") {
		t.Fatalf("out %q", out.String())
	}
	if offers, err := w.waitOffers(context.Background()); err != nil || len(offers) != 0 || acks != 0 {
		t.Fatalf("not signed in: offers %v err %v acks %d", offers, err, acks)
	}
	if len(pauses) != 1 || pauses[0] != notReadyPause {
		t.Errorf("an offer to a not-ready worker from an older server: pauses %v, want one of %v before waiting again", pauses, notReadyPause)
	}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	signedIn = true
	w.waitOffers(context.Background()) // checked less than a minute ago: still not ready
	now = now.Add(agentRecheck)
	offers, err := w.waitOffers(context.Background())
	if err != nil || len(offers) != 1 || acks != 1 {
		t.Fatalf("signed in: offers %v err %v acks %d", offers, err, acks)
	}
	if strings.Join(states, ",") != "not_signed_in,not_signed_in," || strings.Join(names, ",") != "claude,claude,claude" {
		t.Fatalf("states %q names %q", states, names)
	}
	if !strings.Contains(out.String(), "Claude Code is ready now: taking work.") {
		t.Fatalf("out %q", out.String())
	}
}

// At a terminal, mergepace work says to sign in and exits; without one it
// waits instead (TestWorkWaitsUntilAgentSignedIn).
func TestWorkAgentNotSignedInAtTerminal(t *testing.T) {
	noLogin(t)
	installed, signedIn := true, false
	fakeAgent(t, &installed, &signedIn)
	old := workInteractive
	t.Cleanup(func() { workInteractive = old })
	workInteractive = func() bool { return true }
	// Signing in to Mergepace comes first, then the agent's sign-in.
	if err := runWork([]string{"--agent", "codex"}); err == nil || !strings.Contains(err.Error(), "mergepace login") {
		t.Fatalf("err %v", err)
	}
	err := agentReady(context.Background(), agentpkg.Codex{}, true)
	if err == nil || !strings.Contains(err.Error(), "Codex isn't signed in on this machine. Sign in with: codex login") {
		t.Fatalf("err %v", err)
	}
	if err := agentReady(context.Background(), agentpkg.Codex{}, false); err != nil {
		t.Fatalf("installed only: %v", err)
	}
	installed = false
	if st := agentState(context.Background(), agentpkg.Codex{}, true); st != agentNotInstalled {
		t.Fatalf("state %q", st)
	}
}

// "Looser:" lists what the arguments of the served tiers allow beyond the
// defaults, once each; nothing when they allow no more.
func TestPrintLooser(t *testing.T) {
	a, _ := agentpkg.For("claude")
	str := func(s string) *string { return &s }
	tiers, err := workTiers(a, tierChoice{tiers: "standard,strong", agentArgs: str("--permission-mode bypassPermissions --allowedTools Read,WebFetch"), base: "--add-dir /srv"})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	printLooser(&b, a, tiers)
	out := b.String()
	for _, want := range []string{"Looser: your arguments allow more than Claude Code's headless defaults",
		"  - the permission mode is bypassPermissions instead of acceptEdits\n",
		"  - tools also allowed without asking: WebFetch\n", "  - it may also edit files in /srv\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "WebFetch") != 1 {
		t.Errorf("a line shown twice:\n%s", out)
	}
	tiers, _ = workTiers(a, tierChoice{tiers: "light,standard,strong"})
	b.Reset()
	printLooser(&b, a, tiers)
	printLooser(&b, nil, map[string]string{"standard": "--anything"})
	if b.Len() != 0 {
		t.Errorf("the defaults and presets, or any command: %q", b.String())
	}
	// --agent-args "" replaces the defaults with nothing: what they set is
	// left to Claude Code's own settings, which counts as looser.
	tiers, err = workTiers(a, tierChoice{tiers: "standard", agentArgs: str("")})
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	printLooser(&b, a, tiers)
	for _, want := range []string{"  - no permission mode: the one in Claude Code's own settings applies, which Mergepace can't compare\n",
		"  - no tool list: the tools Claude Code's own settings allow apply, which Mergepace can't compare\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf(`--agent-args "": missing %q in:\n%s`, want, b.String())
		}
	}
}

// --once and --poll never wait for Mergepace, so without a terminal (a
// cron job, a runner with a saved key) they can't keep waiting either: an
// agent that isn't signed in fails the run with the command to run, before
// asking for any work.
func TestWorkOnceAgentNotSignedInWithoutTerminal(t *testing.T) {
	for _, mode := range []string{"--once", "--poll"} {
		t.Run(mode, func(t *testing.T) {
			noLogin(t)
			installed, signedIn := true, false
			fakeAgent(t, &installed, &signedIn)
			old := workInteractive
			t.Cleanup(func() { workInteractive = old })
			workInteractive = func() bool { return false }
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("asked %s with the agent not signed in", r.URL.Path)
			}))
			defer srv.Close()
			if _, err := saveKey(workerKey{Server: srv.URL, Token: "mpt_W", Role: "builder", Repos: []string{"acme/app"}, Expires: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			err := runWork([]string{mode, "--agent", "claude", "--dir", t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), "Claude Code isn't signed in on this machine. Sign in with: claude") {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// #1119: a ready agent is checked again every agentReadyRecheck, so a
// sign-in that ends later shows (and is offered nothing) instead of failing
// runs; the check runs outside the lock, so another key's wait goes on with
// the last state meanwhile.
func TestAgentWatchRechecksWhileReady(t *testing.T) {
	a, _ := agentpkg.For("claude")
	var mu sync.Mutex
	state, checks := "", 0
	release := make(chan struct{})
	var block chan struct{}
	check := func(context.Context) (string, []string) {
		mu.Lock()
		checks++
		st, b := state, block
		mu.Unlock()
		if b != nil {
			close(b)
			<-release
		}
		return st, nil
	}
	var out bytes.Buffer
	w := newAgentWatch(context.Background(), a, check, agentFix{}, &out)
	now := time.Now()
	w.now = func() time.Time { return now }
	if st := w.current(context.Background()); st != "" || checks != 1 || out.Len() != 0 {
		t.Fatalf("ready at start: %q, %d checks, out %q", st, checks, out.String())
	}
	now = now.Add(agentRecheck) // a minute is soon for a ready agent
	if w.current(context.Background()); checks != 1 {
		t.Fatalf("ready agent checked again after a minute: %d checks", checks)
	}

	// The sign-in ends. The next check, agentReadyRecheck on, blocks: a
	// second key's wait meanwhile gets the last state at once.
	mu.Lock()
	state, block = agentNotSignedIn, make(chan struct{})
	started := block
	mu.Unlock()
	now = now.Add(agentReadyRecheck)
	done := make(chan string, 1)
	go func() { done <- w.current(context.Background()) }()
	<-started
	if st := w.current(context.Background()); st != "" {
		t.Fatalf("while another check runs: %q, want the last state", st)
	}
	close(release)
	if st := <-done; st != agentNotSignedIn {
		t.Fatalf("after the sign-in ended: %q", st)
	}
	mu.Lock()
	n := checks
	mu.Unlock()
	if n != 2 {
		t.Fatalf("%d checks, want 2 (one at a time)", n)
	}
	if !strings.Contains(out.String(), "Claude Code isn't signed in on this machine, so Mergepace offers this worker nothing until you run claude here") {
		t.Fatalf("out %q", out.String())
	}
	if st := w.current(context.Background()); st != agentNotSignedIn {
		t.Fatalf("then: %q", st)
	}

	// A check stopped with its context keeps the last state.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mu.Lock()
	state, block = "", nil
	mu.Unlock()
	now = now.Add(agentRecheck)
	if st := w.current(ctx); st != agentNotSignedIn {
		t.Fatalf("stopped mid-check: %q, want the last state", st)
	}
}

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		``:                                    nil,
		`  `:                                  nil,
		`--model X`:                           {"--model", "X"},
		`--allowedTools "Bash(git commit:*)"`: {"--allowedTools", "Bash(git commit:*)"},
		`--a 'b c' --d`:                       {"--a", "b c", "--d"},
		`'' x`:                                {"", "x"},
		`'it'"'"'s'`:                          {"it's"},
		`"a\"b"`:                              {`a"b`},
		`"a\\b \x"`:                           {`a\b \x`},
		`--add-dir C:\tools`:                  {"--add-dir", `C:\tools`},
		`C:\a\ b`:                             {`C:\a\`, "b"},
		`'C:\tools'`:                          {`C:\tools`},
		`--a "open`:                           {"--a", "open"},
	} {
		if got := splitArgs(in); strings.Join(got, "\x00") != strings.Join(want, "\x00") || len(got) != len(want) {
			t.Errorf("splitArgs(%q) = %q, want %q", in, got, want)
		}
	}
	argv := []string{"--allowedTools", "Bash(git commit:*)", "", "it's", `C:\tools`, `a"b`}
	if got := splitArgs(shellJoin(argv)); strings.Join(got, "\x00") != strings.Join(argv, "\x00") || len(got) != len(argv) {
		t.Errorf("shellJoin round trip = %q", got)
	}
}

// #1391: the "not ready" line gives the whole step to copy: here, as each
// agent user, or in the worker's container with docker exec.
func TestAgentFixStep(t *testing.T) {
	a, _ := agentpkg.For("claude")
	home := func(u string) string { return "/home/worker/agents/" + u }
	env := func(c string) func(string) string {
		return func(k string) string { return map[string]string{containerEnv: c}[k] }
	}
	users := []string{"mpagent-builder", "mpagent-reviewer"}
	for _, c := range []struct {
		name  string
		fix   agentFix
		state string
		line  string
		step  string
	}{
		{"here", newAgentFix(nil, env("")), agentNotSignedIn, "Claude Code isn't signed in on this machine", "run claude here"},
		{"agent users", agentFix{users: users, home: home}, agentNotSignedIn,
			"Claude Code isn't signed in as the agent users (mpagent-builder and mpagent-reviewer)",
			"run claude as each agent user (sudo -iu mpagent-builder; sudo -iu mpagent-reviewer, then the command, then exit)"},
		{"container", agentFix{users: users, container: "mergepace-worker", home: home}, agentNotSignedIn,
			"Claude Code isn't signed in as the agent users (mpagent-builder and mpagent-reviewer)",
			"run, once for each agent user: docker exec -it -u mpagent-builder -w /home/worker/agents/mpagent-builder mergepace-worker claude and docker exec -it -u mpagent-reviewer -w /home/worker/agents/mpagent-reviewer mergepace-worker claude"},
		{"container, one role", agentFix{users: users[:1], container: "mergepace-worker", home: func(string) string { return "" }}, agentNotSignedIn,
			"Claude Code isn't signed in as the agent users (mpagent-builder)",
			"run, once for each agent user: docker exec -it -u mpagent-builder mergepace-worker claude"},
		{"container, not installed", agentFix{users: users, container: "mergepace-worker", home: home}, agentNotInstalled,
			"Claude Code isn't installed for the agent users (mpagent-builder and mpagent-reviewer)",
			"run docker exec -it mergepace-worker sh -c 'npm install -g @anthropic-ai/claude-code'"},
		{"container, no agent users", newAgentFix(nil, env(" mergepace-worker ")), agentNotSignedIn,
			"Claude Code isn't signed in on this machine", "run docker exec -it mergepace-worker claude"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.fix.stateLine(a, c.state); got != c.line {
				t.Errorf("line %q, want %q", got, c.line)
			}
			if got := c.fix.step(a, c.state); got != c.step {
				t.Errorf("step %q, want %q", got, c.step)
			}
		})
	}
	// The watch says it whole, at start and when the state changes.
	var out bytes.Buffer
	fix := agentFix{users: users, container: "mergepace-worker", home: home}
	newAgentWatch(context.Background(), a, func(context.Context) (string, []string) { return agentNotSignedIn, nil }, fix, &out)
	if want := "Claude Code isn't signed in as the agent users (mpagent-builder and mpagent-reviewer), so Mergepace offers this worker nothing until you run, once for each agent user: docker exec -it -u mpagent-builder -w /home/worker/agents/mpagent-builder mergepace-worker claude and "; !strings.HasPrefix(out.String(), want) {
		t.Errorf("watch said %q, want it to start %q", out.String(), want)
	}
	// #1406: only the agent users that aren't signed in are named, at start
	// and when that changes.
	out.Reset()
	who := []string{"mpagent-reviewer"}
	w := newAgentWatch(context.Background(), a, func(context.Context) (string, []string) { return agentNotSignedIn, who }, fix, &out)
	if want := "Claude Code isn't signed in as the agent users (mpagent-reviewer), so Mergepace offers this worker nothing until you run, once for each agent user: docker exec -it -u mpagent-reviewer -w /home/worker/agents/mpagent-reviewer mergepace-worker claude. "; !strings.HasPrefix(out.String(), want) || strings.Contains(out.String(), "mpagent-builder") {
		t.Errorf("one not signed in: watch said %q, want it to start %q", out.String(), want)
	}
	out.Reset()
	now := time.Now()
	w.now = func() time.Time { return now.Add(agentRecheck) }
	who = []string{"mpagent-builder"}
	if st := w.current(context.Background()); st != agentNotSignedIn || !strings.Contains(out.String(), "(mpagent-builder)") || strings.Contains(out.String(), "mpagent-reviewer") {
		t.Errorf("the other one now: %q, said %q", st, out.String())
	}
}

// #1391: mergepace work --print --json is what the container's start
// reads: the agent adapter's commands and whether the keys work, as setup
// counts them.
func TestWorkPrintJSON(t *testing.T) {
	withKeyDir(t)
	t.Setenv("MERGEPACE_URL", "https://mp.example.com/")
	read := func(w *workCmd, err error) workInfo {
		t.Helper()
		var b bytes.Buffer
		if err := printWorkJSON(&b, w, err); err != nil {
			t.Fatal(err)
		}
		if strings.Count(b.String(), "\n") != 1 {
			t.Errorf("not one line: %q", b.String())
		}
		var info workInfo
		dec := json.NewDecoder(&b)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	if info := read(nil, nil); info.Agent != "" || info.KeysWork || info.Keys == nil || len(info.Keys) != 0 || info.Error != "" {
		t.Fatalf("nothing set up: %+v", info)
	}
	saveKey(workerKey{Server: "https://other.example.com", Token: "t", Role: "builder", Repos: []string{"a/b"}, Expires: time.Now().Add(time.Hour)})
	saveKey(workerKey{Server: "https://mp.example.com", Token: "t", Role: "reviewer", Repos: []string{"a/b"}, Expires: time.Now().Add(-time.Hour)})
	if info := read(nil, nil); info.KeysWork {
		t.Fatalf("another server's key and an expired one: %+v", info)
	}
	saveKey(workerKey{Server: "https://MP.example.com", Token: "t", Role: "reviewer", Repos: []string{"a/b"}, Expires: time.Now().Add(time.Hour)})
	a, _ := agentpkg.For("claude")
	tiers, _ := workTiers(a, tierChoice{})
	info := read(&workCmd{agent: "claude", tiers: tiers}, nil)
	if !info.KeysWork || !slices.Equal(info.Keys, []string{"reviewer"}) {
		t.Errorf("keys: %+v", info)
	}
	if info.Agent != "claude" || info.Title != "Claude Code" || info.Check != "claude --version" || info.Install != "npm install -g @anthropic-ai/claude-code" || info.SignIn != "claude" || info.KeyEnv != a.Setup().KeyEnv || info.KeyEnv == "" {
		t.Errorf("agent: %+v", info)
	}
	if run := info.Runs["standard"]; len(run) == 0 || run[0] != "claude" || run[len(run)-1] != "<task>" || len(info.Runs) != 1 {
		t.Errorf("runs: %v", info.Runs)
	}
	info = read(&workCmd{agent: "./my agent", tiers: map[string]string{"standard": ""}}, nil)
	if info.Agent != "./my agent" || info.Check != "" || info.Install != "" || info.SignIn != "" || info.KeyEnv != "" {
		t.Errorf("any command: %+v", info)
	}
	if info := read(nil, errors.New("work.json isn't a valid settings file")); info.Error == "" || !info.KeysWork {
		t.Errorf("broken settings: %+v, want the error and the keys", info)
	}
}

// #1406: mergepace work --print --json answers through runWork itself: no
// agent set is no agent and no error; a settings or flag problem is the
// error, with no agent, and the command still succeeds so the container's
// start can read it.
func TestRunWorkPrintJSON(t *testing.T) {
	dir, _ := withKeyDir(t)
	t.Setenv("MERGEPACE_URL", "https://mp.example.com/")
	run := func(args ...string) workInfo {
		t.Helper()
		out := captureOut(t)
		if err := runWork(append([]string{"--print", "--json"}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var info workInfo
		dec := json.NewDecoder(out)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&info); err != nil {
			t.Fatalf("%v: %v in %q", args, err, out.String())
		}
		return info
	}
	if info := run(); info.Agent != "" || info.Error != "" || info.KeysWork {
		t.Errorf("no agent set: %+v", info)
	}
	if info := run("--agent", "claude", "--slots", "9"); info.Agent != "" || !strings.Contains(info.Error, "--slots must be from 1 to") {
		t.Errorf("a flag error: %+v", info)
	}
	if info := run("--agent", "claude", "--role", "boss"); info.Agent != "" || !strings.Contains(info.Error, "--role must be builder, reviewer or planner") {
		t.Errorf("a bad role: %+v", info)
	}
	if info := run("--agent", "claude", "--role", "planner"); strings.Contains(info.Error, "--role") {
		t.Errorf("a planner key (#2438): %+v", info)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "work.json"), []byte(`{"agent": "claude", "colour": "red"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if info := run(); info.Agent != "" || !strings.Contains(info.Error, "isn't a valid settings file") {
		t.Errorf("broken settings: %+v", info)
	}
	if err := os.WriteFile(filepath.Join(dir, "work.json"), []byte(`{"agent": "claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if info := run(); info.Agent != "claude" || info.Error != "" || info.Install == "" {
		t.Errorf("set up: %+v", info)
	}
	if err := runWork([]string{"--json"}); err == nil || !strings.Contains(err.Error(), "--json goes with --print") {
		t.Errorf("--json alone: %v", err)
	}
}

// sampleAgentKey is a made-up API key the #5843 tests look for in output.
const sampleAgentKey = "sk-test-5843-NEVER-SHOWN"

// #5843: with the adapter's key variable set, the agent counts as signed in
// without running its sign-in command; unset, or not one line, the
// command runs as before. Being installed is still checked.
func TestAgentStateSignedInWithAPIKey(t *testing.T) {
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	installed, signedIn := true, false
	fakeAgent(t, &installed, &signedIn)
	var ran []string
	oldCheck := checkAgent
	t.Cleanup(func() { checkAgent = oldCheck })
	inner := checkAgent
	checkAgent = func(ctx context.Context, argv []string) (string, error) {
		ran = append(ran, shellJoin(argv))
		return inner(ctx, argv)
	}
	t.Setenv(name, "")
	if st := agentState(context.Background(), a, true); st != agentNotSignedIn || len(ran) != 2 {
		t.Fatalf("no key: %q after %q, want not signed in after the sign-in check", st, ran)
	}
	t.Setenv(name, "one\nline too many")
	ran = nil
	if st := agentState(context.Background(), a, true); st != agentNotSignedIn || len(ran) != 2 {
		t.Fatalf("a key on two lines: %q after %q, want the check as before", st, ran)
	}
	t.Setenv(name, sampleAgentKey)
	ran = nil
	if st := agentState(context.Background(), a, true); st != "" || len(ran) != 1 || ran[0] != shellJoin(a.Setup().Check) {
		t.Fatalf("with the key: %q after %q, want ready after the install check only", st, ran)
	}
	installed = false
	if st := agentState(context.Background(), a, true); st != agentNotInstalled {
		t.Fatalf("with the key, not installed: %q", st)
	}
	if err := agentReady(context.Background(), a, true); err == nil || strings.Contains(err.Error(), sampleAgentKey) {
		t.Fatalf("not installed: %v", err)
	}
}

// #5843: --print says the agent signs in with the API key, naming the
// variable only; neither --print nor --json shows the key.
func TestWorkPrintAPIKey(t *testing.T) {
	withKeyDir(t)
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	tiers, _ := workTiers(a, tierChoice{})
	w := &workCmd{agent: "claude", tiers: tiers}
	t.Setenv(name, "")
	var b bytes.Buffer
	w.printWork(&b)
	if strings.Contains(b.String(), "API key") {
		t.Fatalf("no key set:\n%s", b.String())
	}
	t.Setenv(name, sampleAgentKey)
	b.Reset()
	w.printWork(&b)
	if want := "Claude Code signs in with the API key in " + name + ", so its sign-in command isn't needed."; !strings.Contains(b.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, b.String())
	}
	if err := printWorkJSON(&b, w, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), sampleAgentKey) {
		t.Fatalf("the key is shown:\n%s", b.String())
	}
}

// #5843: an agent run as the worker's own user keeps the key variable from
// the worker's environment; the worker key, the MERGEPACE_ variables and
// the CI token variables are still dropped.
func TestAgentEnvKeepsTheAgentKey(t *testing.T) {
	t.Parallel()
	a, _ := agentpkg.For("claude")
	name := a.Setup().KeyEnv
	base := []string{name + "=" + sampleAgentKey, "MERGEPACE_TOKEN=mpt_WORKER", "mergepace_url=https://x", "HOME=/home/w"}
	base = append(base, ciTokenEnv()[0]+"=ci-secret")
	env := agentEnv(base, map[string]string{"MERGEPACE_TOKEN": "mpt_START"})
	got := strings.Join(env, "\n")
	if !slices.Contains(env, name+"="+sampleAgentKey) || !slices.Contains(env, "HOME=/home/w") || !slices.Contains(env, "MERGEPACE_TOKEN=mpt_START") {
		t.Fatalf("env %q", env)
	}
	if strings.Contains(got, "mpt_WORKER") || strings.Contains(got, "https://x") || strings.Contains(got, "ci-secret") || len(env) != 3 {
		t.Fatalf("env %q", env)
	}
}

// #2055: an old Grok Build, or only cursor-agent, gets the update command.
func TestWorkAgentOldGrok(t *testing.T) {
	old := checkAgent
	t.Cleanup(func() { checkAgent = old })
	a, _ := agentpkg.For("grok")
	run := func(version string, have ...string) error {
		checkAgent = func(_ context.Context, argv []string) (string, error) {
			if !slices.Contains(have, argv[0]) {
				return "", errors.New("not found")
			}
			return version, nil
		}
		return agentReady(context.Background(), a, false)
	}
	if err := run("grok 1.4.0", "grok"); err == nil || !strings.Contains(err.Error(), "Update it with: curl -fsSL https://x.ai/cli/install.sh | bash") {
		t.Errorf("old version: %v", err)
	}
	if err := run("", "cursor-agent"); err == nil || !strings.Contains(err.Error(), "cursor-agent") || !strings.Contains(err.Error(), "Update it with:") {
		t.Errorf("only cursor-agent: %v", err)
	}
	if err := run("grok 2.0.1", "grok"); err != nil {
		t.Errorf("current version: %v", err)
	}
	if err := run(""); err == nil || strings.Contains(err.Error(), "Update it") {
		t.Errorf("nothing installed should say install: %v", err)
	}
}
