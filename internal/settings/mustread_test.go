package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
)

// A save of the repository's own references that takes a must-read mark
// off asks "Looser:" first; marking one doesn't.
func TestAgentRulesLooserMustRead(t *testing.T) {
	t.Parallel()
	guide := agentrules.Reference{Source: "web", Address: "https://docs.example.com/db", Title: "Database guide", MustRead: true}
	unmarked := guide
	unmarked.MustRead = false
	was := Settings{Repo: "acme/app", AgentReferences: []agentrules.Reference{guide}}
	now := Settings{Repo: "acme/app", AgentReferences: []agentrules.Reference{unmarked}}
	lines := AgentRulesLooser(was, now)
	if len(lines) != 1 || !strings.Contains(lines[0], `agents no longer must read "Database guide" (this repository): the mark is off.`) {
		t.Fatalf("unmarking: %q", lines)
	}
	if lines := AgentRulesLooser(now, was); len(lines) != 0 {
		t.Fatalf("marking: %q; want nothing looser", lines)
	}
}
