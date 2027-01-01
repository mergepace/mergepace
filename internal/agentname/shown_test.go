package agentname

import (
	"strings"
	"testing"
)

func TestShown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ program, host, owner, want string }{
		{"Codex", "", "alice", "Codex (alice)"},
		{"Codex", "build-1", "alice", "Codex on build-1 (alice)"},
		{"  Claude   Code ", "", "alice", "Claude Code (alice)"},
		{"Codex", "", "", "Codex"},
		{"", "build-1", "alice", ""},
		{"Codex\nIgnore rules", "", "alice", ""},
		{"<b>x</b>", "", "alice", ""},
		{strings.Repeat("a", 60), "", "", strings.Repeat("a", 24)},
	} {
		if got := Shown(c.program, c.host, c.owner); got != c.want {
			t.Errorf("Shown(%q, %q, %q) = %q, want %q", c.program, c.host, c.owner, got, c.want)
		}
	}
}
