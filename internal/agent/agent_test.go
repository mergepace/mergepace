package agent_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agent/agenttest"
	"github.com/mergepace/mergepace/internal/integration"
)

func TestAdaptersPassTheKit(t *testing.T) {
	for _, a := range agent.All() {
		t.Run(a.Name(), func(t *testing.T) { agenttest.Run(t, a) })
	}
}

func TestRegistered(t *testing.T) {
	if got := strings.Join(agent.Names(), ","); got != "antigravity,claude,codex,copilot,grok,opencode" {
		t.Fatalf("names %q", got)
	}
	// A machine with several agents keeps the one it ran before.
	var order []string
	for _, a := range agent.All() {
		order = append(order, a.Name())
	}
	if got := strings.Join(order, ","); got != "claude,codex,opencode,antigravity,copilot,grok" {
		t.Errorf("order %q", got)
	}
	if _, ok := agent.For("nope"); ok {
		t.Fatal("found an agent that isn't there")
	}
}

// The arguments are exactly those the worker passed before the adapters.
func TestCommands(t *testing.T) {
	cases := map[string]struct {
		extra []string
		want  string
	}{
		"antigravity": {[]string{"--model", "big"}, "agy --output-format stream-json --model big -p do it"},
		"claude":      {[]string{"--model", "big"}, "claude -p --output-format json --strict-mcp-config --model big -- do it"},
		"codex":       {nil, "codex exec --json --skip-git-repo-check -- do it"},
		"opencode":    {[]string{"-m", "p/m"}, "opencode run --format json --title Mergepace -m p/m -- do it"},
	}
	for name, c := range cases {
		a, ok := agent.For(name)
		if !ok {
			t.Fatalf("%s isn't registered", name)
		}
		if got := strings.Join(a.Command(c.extra, "do it"), " "); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if _, err := os.Stat(filepath.Join("..", "..", a.Spec().Docs)); err != nil {
			t.Errorf("%s: its docs page: %v", name, err)
		}
		if a.Spec().Area != integration.AreaAgent {
			t.Errorf("%s: area %q", name, a.Spec().Area)
		}
	}
}

// The headless defaults and tier presets, as they run: defaults, the tier's
// preset, then the person's own arguments.
func TestDefaultsAndTiers(t *testing.T) {
	want := map[string]map[string]string{
		"claude": {
			"light":    "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model haiku -- do it",
			"standard": "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model sonnet -- do it",
			"strong":   "claude -p --output-format json --strict-mcp-config --permission-mode acceptEdits --allowedTools Read,Edit,Write,Glob,Grep,Bash --model opus -- do it",
		},
		"codex": {
			"light":    "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=low -- do it",
			"standard": "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=medium -- do it",
			"strong":   "codex exec --json --skip-git-repo-check --sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=high -- do it",
		},
	}
	for name, tiers := range want {
		a, _ := agent.For(name)
		for _, tier := range agent.Tiers {
			got := strings.Join(a.Command(append(a.Defaults(), a.Tier(tier)...), "do it"), " ")
			if got != tiers[tier] {
				t.Errorf("%s %s:\n got %q\nwant %q", name, tier, got, tiers[tier])
			}
		}
		if su := a.Setup(); su.Check[0] != name {
			t.Errorf("%s: the check runs %q", name, su.Check)
		}
	}
}

// SetByDefaults finds the options the defaults set, in their spellings,
// and nothing else.
func TestSetByDefaults(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"claude", []string{"--allowedTools", "Bash(git:*)", "--model", "x"}, []string{"--allowedTools"}},
		{"claude", []string{"--allowed-tools=Read", "--permission-mode", "plan"}, []string{"--allowed-tools=Read", "--permission-mode"}},
		{"claude", []string{"--disallowedTools", "Bash", "--max-turns", "9"}, nil},
		{"codex", []string{"--sandbox", "read-only", "-c", "model_reasoning_effort=high"}, []string{"--sandbox"}},
		{"codex", []string{"-c", "sandbox_workspace_write.network_access=false"}, []string{"sandbox_workspace_write.network_access=false"}},
		{"codex", []string{"--config=sandbox_mode=read-only", "-m", "x"}, []string{"sandbox_mode=read-only"}},
		{"codex", []string{"-m", "x", "-c"}, nil},
		{"claude", []string{"--settings", "perms.json"}, []string{"--settings"}},
		{"claude", []string{"--settings=perms.json"}, []string{"--settings=perms.json"}},
		{"codex", []string{"-p", "readonly"}, []string{"-p"}},
		{"codex", []string{"--profile=readonly"}, []string{"--profile=readonly"}},
		{"codex", []string{"-csandbox_mode=read-only"}, []string{"sandbox_mode=read-only"}},
		{"codex", []string{"-c=sandbox_mode=read-only"}, []string{"sandbox_mode=read-only"}},
		{"codex", []string{"-cmodel_reasoning_effort=high"}, nil},
	} {
		a, _ := agent.For(c.name)
		if got := a.SetByDefaults(c.args); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: %q, want %q", c.name, c.args, got, c.want)
		}
	}
}

// SetByTier finds what the tier presets set, in its spellings, and nothing
// else.
func TestSetByTier(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"claude", []string{"--model", "x", "--max-turns", "9"}, []string{"--model"}},
		{"claude", []string{"--model=x"}, []string{"--model=x"}},
		{"claude", []string{"--allowedTools", "Read"}, nil},
		{"codex", []string{"-c", "model_reasoning_effort=high"}, []string{"model_reasoning_effort=high"}},
		{"codex", []string{"-cmodel_reasoning_effort=low", "--config=model_reasoning_effort=high"}, []string{"model_reasoning_effort=low", "model_reasoning_effort=high"}},
		{"codex", []string{"-m", "x", "-c", "sandbox_mode=read-only"}, nil},
	} {
		a, _ := agent.For(c.name)
		if got := a.SetByTier(c.args); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: %q, want %q", c.name, c.args, got, c.want)
		}
	}
}

func TestCollectorsRead(t *testing.T) {
	c, _ := agent.For("codex")
	col := c.Collector()
	col.Write([]byte(`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}` + "\n"))
	if r, ok := col.Report(true); !ok || *r.Tokens.Written != 5 {
		t.Fatalf("report %+v %v", r, ok)
	}
}

// Looser lists what widens the defaults, in plain words, and nothing for
// what is as narrow or narrower.
func TestLooser(t *testing.T) {
	const (
		noMode    = "no permission mode: the one in Claude Code's own settings applies, which Mergepace can't compare"
		noTools   = "no tool list: the tools Claude Code's own settings allow apply, which Mergepace can't compare"
		noSandbox = "no sandbox option: the sandbox in Codex's config.toml applies, which Mergepace can't compare"
	)
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"claude", []string{"--permission-mode", "plan", "--allowedTools", "Read,Bash(git:*)", "--model", "opus"}, nil},
		{"claude", []string{"--permission-mode=bypassPermissions"}, []string{"the permission mode is bypassPermissions instead of acceptEdits", noTools}},
		{"claude", []string{"--allowedTools", "Read", "WebFetch", "mcp__x", "--max-turns", "3"}, []string{"tools also allowed without asking: WebFetch, mcp__x", noMode}},
		{"claude", []string{"--permission-mode", "plan", "--allowedTools", "Read,Edit(//etc/**),Write(./src/**),Edit(),Bash(rm:*)"}, []string{"path rules Mergepace can't compare with the defaults (they may reach files outside the agent's folder): Edit(//etc/**), Write(./src/**)"}},
		{"claude", []string{"--permission-mode", "plan", "--allowedTools", "WebFetch,Read(~/.ssh/**)"}, []string{"tools also allowed without asking: WebFetch; path rules Mergepace can't compare with the defaults (they may reach files outside the agent's folder): Read(~/.ssh/**)"}},
		{"claude", []string{"--add-dir", "/", "--dangerously-skip-permissions"}, []string{"it may also edit files in /", "every permission check is skipped"}},
		{"claude", []string{"--settings", "s.json"}, []string{"a settings file (s.json), whose permissions Mergepace can't compare", noMode, noTools}},
		{"claude", []string{"--new-flag", "x"}, []string{"--new-flag: an option Mergepace can't compare with the headless defaults", "x: an option Mergepace can't compare with the headless defaults", noMode, noTools}},
		// Arguments that replace the defaults and leave out what they set.
		{"claude", nil, []string{noMode, noTools}},
		{"claude", []string{"--model", "opus"}, []string{noMode, noTools}},
		{"codex", nil, []string{noSandbox}},
		{"codex", []string{"-m", "x"}, []string{noSandbox}},
		{"codex", []string{"--sandbox=workspace-write"}, nil},
		{"codex", []string{"--yolo"}, []string{"no sandbox and no approvals"}},
		{"codex", []string{"-s", "read-only", "-m", "x", "-cmodel_reasoning_effort=high", "--full-auto"}, nil},
		{"codex", []string{"--sandbox", "danger-full-access"}, []string{"no sandbox: the agent may change anything this user can"}},
		{"codex", []string{"-c", `sandbox_mode="danger-full-access"`, "--config=sandbox_workspace_write.writable_roots=[\"/\"]"}, []string{"no sandbox: the agent may change anything this user can", `it may also write in ["/"]`}},
		{"codex", []string{"--profile", "work", "-C", "/srv"}, []string{"the profile work, whose sandbox settings Mergepace can't compare", "it works in /srv instead of its own folder", noSandbox}},
		{"codex", []string{"-c", "shell_environment_policy.inherit=all"}, []string{"the setting shell_environment_policy.inherit, which Mergepace can't compare with the defaults", noSandbox}},
	} {
		a, _ := agent.For(c.name)
		if got := a.Looser(c.args); !slices.Equal(got, c.want) {
			t.Errorf("%s %q:\n got %q\nwant %q", c.name, c.args, got, c.want)
		}
	}
}

// Setup names a sign-in check for every adapter.
func TestSignedInCheck(t *testing.T) {
	for _, a := range agent.All() {
		if su := a.Setup(); len(su.SignedIn) == 0 || su.SignedIn[0] != su.Check[0] {
			t.Errorf("%s: SignedIn %q should run the same program as Check %q", a.Name(), su.SignedIn, su.Check)
		}
	}
}

// #1119: Claude Code's sign-in check reads loggedIn as well as the exit
// code, in case `claude auth status` succeeds when signed out.
func TestClaudeSignedInReadsLoggedIn(t *testing.T) {
	says := agent.Claude{}.Setup().SignedInSays
	if says == nil {
		t.Fatal("no reader for claude auth status")
	}
	for out, want := range map[string]bool{
		`{"loggedIn": true, "authMethod": "oauth_token"}`: true,
		"{\n  \"loggedIn\": false\n}\n":                   false,
		`{"loggedIn": "yes"}`:                             false, // there, but not true
		`{"authMethod": "none"}`:                          true,  // no loggedIn: the exit code decides
		"Logged in as someone":                            true,  // plain text: the exit code decides
	} {
		if got := says(out); got != want {
			t.Errorf("%q: signed in %v, want %v", out, got, want)
		}
	}
}

// The defaults allow no Mergepace connector tool: a connector signs in as
// the person, so a run uses its start key through the mergepace command
// (#6510); allowing one is looser than the defaults.
func TestClaudeDefaultsAllowNoConnectorTools(t *testing.T) {
	if list := strings.Join(agent.Claude{}.Defaults(), " "); strings.Contains(list, "mcp__") {
		t.Errorf("defaults allow a connector tool: %s", list)
	}
	if got := (agent.Claude{}).Looser([]string{"--permission-mode", "acceptEdits", "--allowedTools", "Read,mcp__claude_ai_mergepace__release_claim"}); len(got) == 0 {
		t.Error("allowing a connector tool isn't looser than the defaults")
	}
}

// A skill goes in the folder the adapter's Spec names, else the shared one.
func TestSkillsFolder(t *testing.T) {
	t.Parallel()
	cl, _ := agent.For("claude")
	co, _ := agent.For("codex")
	if got := agent.SkillsFolder(cl); got != ".claude/skills" {
		t.Fatalf("claude: %q", got)
	}
	if got := agent.SkillsFolder(co); got != ".agents/skills" {
		t.Fatalf("codex: %q", got)
	}
	if got := agent.SkillsFolder(nil); got != ".agents/skills" {
		t.Fatalf("no adapter: %q", got)
	}
}

// Only an adapter whose Spec says it can limit skills gives the arguments
// for it (#180); a nil adapter and one that can't give none.
func TestSkillsOnlyArgs(t *testing.T) {
	t.Parallel()
	cl, _ := agent.For("claude")
	co, _ := agent.For("codex")
	if args, ok := agent.SkillsOnlyArgs(cl); !ok || len(args) == 0 || !cl.Spec().CanLimitSkills {
		t.Fatalf("claude: %q, %v", args, ok)
	}
	if args, ok := agent.SkillsOnlyArgs(co); ok || args != nil || co.Spec().CanLimitSkills {
		t.Fatalf("codex: %q, %v", args, ok)
	}
	if _, ok := agent.SkillsOnlyArgs(nil); ok {
		t.Fatal("no adapter can limit skills")
	}
}

// wantCommand checks that a's command for the task is want, with the
// person's own arguments (--model m) before the task.
func wantCommand(t *testing.T, a agent.Adapter, want []string) {
	t.Helper()
	if got := a.Command([]string{"--model", "m"}, "do it"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
