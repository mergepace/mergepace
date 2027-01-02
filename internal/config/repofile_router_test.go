package config

import (
	"slices"
	"strings"
	"testing"
)

func TestRepoRouter(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		open    bool
		authors []string
	}{
		{"both", "handoff:\n  open_pull_request: true\nagents:\n  authors: [octo-owner, \"my-bot[bot]\"]\n", true, []string{"octo-owner", "my-bot[bot]"}},
		{"none", "pace:\n  max_agents: 4\n", false, nil},
		{"empty", "", false, nil},
		{"not a bool", "handoff:\n  open_pull_request: \"yes\"\n", false, nil},
		{"false", "handoff:\n  open_pull_request: false\n", false, nil},
		{"bad names dropped", "agents:\n  authors: [\"ok-name\", \"has space\", \"-dash\", {a: b}]\n", false, []string{"ok-name"}},
		{"authors not a list", "agents:\n  authors: octo-owner\n", false, nil},
		{"broken file", "handoff: [\n", false, nil},
	}
	for _, c := range cases {
		got := RepoRouter([]byte(c.file))
		if got.HandoffOpen != c.open || !slices.Equal(got.AgentAuthors, c.authors) {
			t.Errorf("%s: got %+v, want open %v authors %v", c.name, got, c.open, c.authors)
		}
	}
	if got := RepoRouter([]byte(strings.Repeat("#", maxRepoFile+1))); got.HandoffOpen || got.AgentAuthors != nil {
		t.Errorf("a file too large gives nothing, got %+v", got)
	}
	var many strings.Builder
	many.WriteString("agents:\n  authors:\n")
	for i := 0; i < MaxRepoAgentAuthors+5; i++ {
		many.WriteString("    - a" + strings.Repeat("b", i%3) + string(rune('a'+i%26)) + "\n")
	}
	if got := RepoRouter([]byte(many.String())); len(got.AgentAuthors) != MaxRepoAgentAuthors {
		t.Errorf("authors capped at %d, got %d", MaxRepoAgentAuthors, len(got.AgentAuthors))
	}
}

func TestRepoRouterApply(t *testing.T) {
	var c Config
	c.Agents.Authors = []string{"Team"}
	out := RepoRouterSettings{HandoffOpen: true, AgentAuthors: []string{"team", "octo-owner"}}.Apply(c)
	if !out.Handoff.OpenPullRequest || !slices.Equal(out.Agents.Authors, []string{"Team", "octo-owner"}) {
		t.Errorf("Apply: got %v %v", out.Handoff.OpenPullRequest, out.Agents.Authors)
	}
	if len(c.Agents.Authors) != 1 {
		t.Errorf("Apply changed its input: %v", c.Agents.Authors)
	}
	c.Handoff.OpenPullRequest = true
	if !(RepoRouterSettings{}).Apply(c).Handoff.OpenPullRequest {
		t.Error("a file without handoff turned a person's own setting off")
	}
}

// #1917: false in a repository's own file, a value Mergepace can't read
// there, or a file it can't read, keeps Mergepace's default off; it never
// undoes a person's own "on". A file that doesn't name it leaves the
// default.
func TestRepoRouterHandoffOff(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		file string
		off  bool
	}{
		{"handoff:\n  open_pull_request: false\n", true},
		{"handoff:\n  open_pull_request: \"yes\"\n", true},
		{"handoff: [\n", true},
		{"handoff:\n  open_pull_request: true\n", false},
		{"pace:\n  max_agents: 4\n", false},
		{"", false},
	} {
		s := RepoRouter([]byte(c.file))
		if s.HandoffOff != c.off {
			t.Errorf("%q: off %v, want %v", c.file, s.HandoffOff, c.off)
		}
		out := s.Apply(Default())
		if out.HandoffOpenDefault() != (!c.off && !s.HandoffOpen) || out.Handoff.OpenPullRequestOff != c.off {
			t.Errorf("%q: applied, by default %v, off %v", c.file, out.HandoffOpenDefault(), out.Handoff.OpenPullRequestOff)
		}
	}
	if s := RepoRouter([]byte(strings.Repeat("#", maxRepoFile+1))); !s.HandoffOff {
		t.Error("a file too large left the default on")
	}
	on := Default()
	on.Handoff.OpenPullRequest = true
	if out := RepoRouter([]byte("handoff:\n  open_pull_request: false\n")).Apply(on); !out.Handoff.OpenPullRequest || out.Handoff.OpenPullRequestOff {
		t.Errorf("false in the file undid a person's own on: %+v", out.Handoff)
	}
}
