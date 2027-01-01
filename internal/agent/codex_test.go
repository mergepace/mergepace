package agent_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
)

// Codex starts in any folder, and gets that option once: it refuses one
// given twice. The option is no looser than the defaults, whose sandbox
// stays as it is.
func TestCodexStartsInAnyFolder(t *testing.T) {
	t.Parallel()
	c := agent.Codex{}
	const option = "--skip-git-repo-check"
	for _, extra := range [][]string{nil, c.Defaults(), {option}, append(c.Defaults(), option)} {
		argv := c.Command(extra, "do it")
		n := 0
		for _, a := range argv {
			if a == option {
				n++
			}
		}
		if n != 1 {
			t.Errorf("extra %q: %q", extra, argv)
		}
	}
	argv := strings.Join(c.Command(c.Defaults(), "do it"), " ")
	if !strings.Contains(argv, "--sandbox workspace-write -c sandbox_workspace_write.network_access=true -- do it") {
		t.Errorf("the sandbox changed: %s", argv)
	}
	if l := c.Looser(append(c.Defaults(), option)); l != nil {
		t.Errorf("looser: %q", l)
	}
}

// How hard it reasons goes in the spelling the installed version takes.
func TestCodexEffortFollowsItsHelp(t *testing.T) {
	t.Parallel()
	c := agent.Codex{}
	for _, in := range [][]string{c.Tier("light"), {"--config", `model_reasoning_effort="low"`}} {
		args := append(c.Defaults(), in...)
		if got := agent.ForHelp(c, "", args); !slices.Equal(got, args) {
			t.Errorf("no help: %q", got)
		}
		if got := agent.ForHelp(c, "  -c, --config <key=value>", args); !slices.Equal(got, args) {
			t.Errorf("an older version: %q", got)
		}
		want := append(c.Defaults(), "--effort", "low")
		if got := agent.ForHelp(c, "  -c, --config <key=value>\n      --effort <LEVEL>", args); !slices.Equal(got, want) {
			t.Errorf("a newer version: %q, want %q", got, want)
		}
		if !slices.Equal(c.SetByTier([]string{"--effort", "high"}), []string{"--effort"}) || c.Looser(want) != nil {
			t.Errorf("--effort isn't read as a tier's: %q", c.Looser(want))
		}
	}
	if got := agent.ForHelp(agent.Claude{}, "--effort", []string{"-c", "model_reasoning_effort=low"}); got[0] != "-c" {
		t.Errorf("another agent's arguments changed: %q", got)
	}
}

// The last words an agent wrote, or why it failed, in each one's own output.
func TestLastSaid(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		a         agent.Adapter
		out, want string
	}{
		"codex message": {agent.Codex{}, `{"type":"item.completed","item":{"type":"agent_message","text":"First."}}
{"type":"item.completed","item":{"type":"agent_message","text":"Done."}}
{"type":"item.completed","item":{"type":"command_execution","text":"ls"}}
{"type":"turn.completed","usage":{}}`, "Done."},
		"codex failed": {agent.Codex{}, `{"type":"error","message":"Reconnecting"}
{"type":"turn.failed","error":{"message":"The model is not supported"}}`, "The model is not supported"},
		"opencode message": {agent.OpenCode{}, `{"type":"text","part":{"type":"text","text":"Hello"}}
{"type":"step_finish","part":{"tokens":{}}}`, "Hello"},
		"opencode failed":     {agent.OpenCode{}, `{"type":"error","error":{"name":"ProviderModelNotFoundError","data":{}}}`, "ProviderModelNotFoundError"},
		"not JSON":            {agent.Codex{}, "plain text", ""},
		"one that has no way": {agent.Claude{}, `{"type":"error","message":"x"}`, ""},
	} {
		if got := agent.LastSaid(c.a, c.out); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
