package web

import (
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// The "How it works" strip (#2767): four steps that say what Mergepace does,
// each linking to where it is set up. It shows on All repositories while no
// agent pull request has merged in any of the person's repositories, and on
// the Overview's and Agents' empty states. Nothing is stored: it hides by
// itself after the first merged agent pull request.

// howRepoMax bounds how many repositories the check reads events for, so a
// person with very many repositories never makes the page slow.
const howRepoMax = 100

// howEventsMax is how many of a repository's newest events the check reads.
const howEventsMax = 400

// howStep is one step of the strip.
type howStep struct {
	N          int
	Text, Link string
	Href       string
}

// howData is what the "howitworks" template shows.
type howData struct {
	Label string
	Steps []howStep
}

// howLabel is repo's task label from its settings, "agent-ready" when none
// is set. It reads memory only.
func (s *Server) howLabel(repo string) string {
	if s.Router != nil && repo != "" {
		if cfg, err := s.Router.ConfigOf(repo); err == nil && strings.TrimSpace(cfg.Tasks.Label) != "" {
			return cfg.Tasks.Label
		}
	}
	return "agent-ready"
}

// agentMerged says whether an agent's pull request has merged in any of
// repos (the kept events only).
func (s *Server) agentMerged(repos []string) bool {
	if s.Events == nil {
		return false
	}
	if len(repos) > howRepoMax {
		repos = repos[:howRepoMax]
	}
	for _, repo := range repos {
		for _, e := range s.Events.Recent(repo, howEventsMax) {
			if e.Kind == events.PRMerged && markedAgentMerge(e) {
				return true
			}
		}
	}
	return false
}

// howStrip is the strip for repo, or nil once an agent pull request has
// merged in any of repos (just repo when repos is empty). repo is where the
// links go and whose task label is shown.
func (s *Server) howStrip(repo string, repos ...string) *howData {
	if len(repos) == 0 {
		repos = []string{repo}
	}
	if repo == "" || s.agentMerged(repos) {
		return nil
	}
	label := s.howLabel(repo)
	base := "/r/" + repo
	return &howData{Label: label, Steps: []howStep{
		{N: 1, Text: "Label an issue " + label + ".", Link: "Task label", Href: setupAt(repo) + "#setup-" + setupcheck.KeyTaskLabel},
		{N: 2, Text: "A builder agent takes it and opens a pull request. No two agents touch the same files.", Link: "Add agents", Href: base + "/agents"},
		{N: 3, Text: "A reviewer agent, or you, checks it.", Link: "Who reviews", Href: base + "/agents"},
		{N: 4, Text: "Mergepace merges it once tests pass and your rules allow it.", Link: "Merging", Href: base + "/merging"},
	}}
}
