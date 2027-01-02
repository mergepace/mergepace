package main

import (
	"strings"
	"testing"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// TestAgentHelpNamesEveryAgent: the --agent help of mergepace work and the
// usage line name every agent adapter Mergepace knows (copilot included,
// #1949), so people see all the choices.
func TestAgentHelpNamesEveryAgent(t *testing.T) {
	t.Parallel()
	var line string
	for _, l := range strings.Split(usage, "\n") {
		if strings.Contains(l, "mergepace work --agent ") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("usage has no mergepace work --agent line")
	}
	help := agentFlagHelp()
	if !strings.HasSuffix(help, ", or any command (gets the task on stdin)") {
		t.Errorf("--agent help %q doesn't end with any command", help)
	}
	names := agentpkg.Names()
	if len(names) == 0 {
		t.Fatal("no agent adapters registered")
	}
	for _, name := range append(names, "copilot") {
		if !strings.Contains(help, name+",") {
			t.Errorf("--agent help %q doesn't name %s", help, name)
		}
		if !strings.Contains(line, "--agent "+name+"|") && !strings.Contains(line, "|"+name+"|") {
			t.Errorf("usage line %q doesn't name %s", line, name)
		}
	}
}
