package agent_test

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agent/agenttest"
)

func TestGrokConforms(t *testing.T) {
	t.Parallel()
	agenttest.Run(t, agent.Grok{})
}

// The defaults are the narrowest that edit in the folder, run commands and
// push; what a person adds is listed as looser.
func TestGrokLooser(t *testing.T) {
	t.Parallel()
	g := agent.Grok{}
	for _, cs := range []struct {
		args []string
		want []string
	}{
		{append(g.Defaults(), "--model", "m", "--deny", "Bash(rm -rf *)"), nil},
		{append(g.Defaults(), "--allow", "*"), []string{"a rule for every tool: everything is allowed"}},
		{append(g.Defaults(), "--allow", "WebFetch"), []string{"it may also use WebFetch without asking"}},
		{append(g.Defaults(), "--always-approve"), []string{"every tool runs without asking"}},
		{append(g.Defaults(), "--yolo"), []string{"every tool runs without asking"}},
		{[]string{"--permission-mode", "bypassPermissions", "--sandbox", "workspace"}, []string{"the permission mode bypassPermissions, which lets it do more than what the allow rules name"}},
		{[]string{"--permission-mode", "dontAsk", "--sandbox", "off"}, []string{"the sandbox off, or none: it may write outside its folder"}},
		{[]string{"--permission-mode", "dontAsk"}, []string{"no sandbox: it is off unless Grok Build's own settings set one, and it may write outside its folder"}},
	} {
		if got := g.Looser(cs.args); !slices.Equal(got, cs.want) {
			t.Errorf("%q:\n got %q\nwant %q", cs.args, got, cs.want)
		}
	}
	if got := g.SetByDefaults([]string{"--yolo", "--model", "x", "--allow", "Read"}); !slices.Equal(got, []string{"--yolo", "--allow"}) {
		t.Errorf("SetByDefaults: %q", got)
	}
}

// The task is the value of -p, after the person's own arguments, and the
// run never updates itself.
func TestGrokCommand(t *testing.T) {
	t.Parallel()
	wantCommand(t, agent.Grok{}, []string{"grok", "--no-auto-update", "--model", "m", "-p", "do it"})
}

// The defaults never allow everything, and it signs in with the maker's own command.
func TestGrokSetupAndUsage(t *testing.T) {
	t.Parallel()
	g := agent.Grok{}
	if slices.Contains(g.Defaults(), "*") || slices.Contains(g.Defaults(), "--always-approve") {
		t.Errorf("defaults allow everything: %q", g.Defaults())
	}
	su := g.Setup()
	if su.SignIn != "grok login --device-auth" || su.Check[0] != "grok" {
		t.Errorf("setup %+v", su)
	}
	c := g.Collector()
	_, _ = c.Write([]byte("Done.\n"))
	if _, ok := c.Report(true); ok {
		t.Error("plain output has no usage: the report must not be known")
	}
}

func TestGrokVersionCheck(t *testing.T) {
	t.Parallel()
	su := agent.Grok{}.Setup()
	for out, want := range map[string]bool{"grok 2.1.0": true, "v3.0.0\n": true, "grok 1.9.4": false, "0.8.2": false, "": true, "no version here": true} {
		if got := su.CurrentSays(out); got != want {
			t.Errorf("CurrentSays(%q) = %v, want %v", out, got, want)
		}
	}
	if su.Update == "" || len(su.Legacy) == 0 || su.Legacy[0] != "cursor-agent" {
		t.Errorf("update and legacy command not set: %+v", su)
	}
}
