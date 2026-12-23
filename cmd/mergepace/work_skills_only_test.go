package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
)

// With skills_only on, an agent adapter that can limit skills starts with
// only the checkout's skills (before the task); one that can't gets the
// start line "This agent tool can't limit skills" and the run goes on with
// its usual command. A start with skills_only off, and a recovery start,
// change nothing.
func TestArgvSkillsOnly(t *testing.T) {
	t.Parallel()
	on := withSkillsOnly(context.Background(), true)
	claude := &workCmd{agent: "claude", tiers: map[string]string{"standard": ""}, out: io.Discard}
	plain, _ := claude.argv("standard", "task")

	argv, _, line := claude.argvSkills(on, "builder", "standard", "task")
	i := slices.Index(argv, "--setting-sources")
	if i < 0 || argv[i+1] != "project" || line != "" {
		t.Errorf("claude, on: %q, line %q, want --setting-sources project and no line", argv, line)
	}
	if argv[len(argv)-1] != "task" || argv[len(argv)-2] != "--" {
		t.Errorf("claude, on: %q, want the task last after --", argv)
	}

	// An adapter that can't limit skills, and a command that isn't an adapter.
	for _, agent := range []string{"codex", "./my-agent"} {
		w := &workCmd{agent: agent, tiers: map[string]string{"standard": ""}, out: io.Discard}
		want, wantIn := w.argv("standard", "task")
		got, in, line := w.argvSkills(on, "builder", "standard", "task")
		if !slices.Equal(got, want) || in != wantIn || !strings.HasPrefix(line, "This agent tool can't limit skills") || !strings.HasSuffix(line, "\n") {
			t.Errorf("%s, on: %q, line %q; want the usual command %q and the start line", agent, got, line, want)
		}
	}

	// Off, or a recovery start: the usual command, no line.
	for name, ctx := range map[string]context.Context{"off": context.Background(), "off, set false": withSkillsOnly(context.Background(), false)} {
		if got, _, line := claude.argvSkills(ctx, "builder", "standard", "task"); !slices.Equal(got, plain) || line != "" {
			t.Errorf("%s: %q, line %q, want the usual command", name, got, line)
		}
	}
	if got, _, line := claude.argvSkills(on, recoveryRole, "standard", "task"); !slices.Equal(got, plain) || line != "" {
		t.Errorf("recovery: %q, line %q, want the usual command", got, line)
	}
}
