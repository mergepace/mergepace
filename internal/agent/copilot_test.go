package agent_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agent/agenttest"
)

func TestCopilotConforms(t *testing.T) {
	t.Parallel()
	agenttest.Run(t, agent.Copilot{})
}

func TestCopilotLooser(t *testing.T) {
	t.Parallel()
	const (
		noAsk   = "no --no-ask-user: Copilot may stop to ask, and a run can't answer"
		noTools = "no tool rules for the run: the ones in Copilot's own settings apply, which Mergepace can't compare"
	)
	c := agent.Copilot{}
	for _, cs := range []struct {
		args []string
		want []string
	}{
		{append(c.Defaults(), "--model", "m", "--deny-tool=shell(git push)", "--silent"), nil},
		{nil, []string{noAsk, noTools}},
		{[]string{"--allow-tool", "write", "shell", "--no-ask-user"}, nil},
		{append(c.Defaults(), "--allow-all-tools"), []string{"every tool runs without asking"}},
		{append(c.Defaults(), "--yolo"), []string{"every tool, path and address is allowed"}},
		{append(c.Defaults(), "--allow-tool=mcp"), []string{"it may also use mcp without asking"}},
		{append(c.Defaults(), "--add-dir", "/srv"), []string{"it may also write in /srv"}},
		{append(c.Defaults(), "--allow-url=example.com"), []string{"it may also reach example.com"}},
	} {
		if got := c.Looser(cs.args); !slices.Equal(got, cs.want) {
			t.Errorf("%q:\n got %q\nwant %q", cs.args, got, cs.want)
		}
	}
	if got := c.SetByDefaults([]string{"--allow-all=x", "--model", "x", "--allow-tool", "--allow-all-paths"}); !slices.Equal(got, []string{"--allow-all=x", "--allow-tool", "--allow-all-paths"}) {
		t.Errorf("SetByDefaults: %q", got)
	}
}

// The task is the value of -p, after the person's own arguments.
func TestCopilotCommand(t *testing.T) {
	t.Parallel()
	got := agent.Copilot{}.Command([]string{"--model", "m"}, "do it")
	want := []string{"copilot", "--no-color", "--model", "m", "-p", "do it"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Its output has no usage, so a run says that usage isn't known.
func TestCopilotUsageNotKnown(t *testing.T) {
	t.Parallel()
	c := agent.Copilot{}.Collector()
	_, _ = c.Write([]byte("Done.\n"))
	if _, ok := c.Report(true); ok {
		t.Error("Copilot's text output has no usage: the report must not be known")
	}
}

// The install line is the vendor's own package.
func TestCopilotSetup(t *testing.T) {
	t.Parallel()
	su := agent.Copilot{}.Setup()
	if !strings.HasPrefix(su.Install, "npm install -g @") || !strings.HasSuffix(su.Install, "/copilot") || su.SignIn != "copilot login" {
		t.Errorf("install %q, sign in %q", su.Install, su.SignIn)
	}
}
