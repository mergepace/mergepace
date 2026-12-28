package web

import (
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// ---- Which pull requests come from agents (#323) --------------------------
//
// docs/design/ui/README.md, new work item 5, and the Rules mockup's "More
// settings": two lists, branch prefixes and accounts, whose pull requests
// count as agents' here (levels.AgentDetection, saved in the repository's
// settings). They are added to the server's lists, never instead of them.
// Each save is made at once and shows the Saved line with Undo (one saving
// model, "Layout (amendment, 2026-11-20)"). Taking an entry off makes fewer
// pull requests count as agents', which is looser (levels' stricter way:
// "more prefixes and accounts"), so that asks "Looser:" first.

// savedAgents is ?saved= after a save of the agents' lists.
const savedAgents = "agents"

// tasksJump is ?open= that opens More settings on Where tasks come from.
const tasksJump = "tasks"

// agentsJump is ?open= that opens More settings on the agents' lists.
const agentsJump = "agents"

// The actions of the agents' lists: Save, and "Use the server's value"
// (both lists cleared).

// agentsView is "Which pull requests come from agents".
type agentsView struct {
	Repo string
	// Prefixes and Authors are the repository's own entries, one per line
	// (or as sent, when a save was refused or asks first).
	Prefixes, Authors string
	// ServerPrefixes and ServerAuthors are the server's lists, one per
	// line: the fields' placeholders when the repository has none.
	ServerPrefixes, ServerAuthors string
	// ServerText says the server's lists in a sentence.
	ServerText string
	// Own: the repository has entries of its own; without them the
	// section shows "From server".
	Own bool
	// CanEdit: an admin, with saved settings read and not being moved.
	// Otherwise the fields are shown disabled (Note says why, when it
	// isn't "not an admin").
	CanEdit bool
	Note    string
	// Version is the version of the repository's own entries shown, sent
	// with every save: a save from a page that is out of date saves
	// nothing.
	Version string
	// PrefixError and AuthorError are the fields' problems.
	PrefixError, AuthorError string
	// Problem is why a save saved nothing (not tied to one field); Stale
	// says the lists changed since the page was shown.
	Problem string
	Stale   bool
	// Looser are the "Looser:" lines of a save not made yet; Confirm and
	// Action are what the yes button sends back.
	Looser          []string
	Confirm, Action string
	// Unchanged: the last save changed nothing.
	Unchanged bool
	// Branch is the "Branch names" row drawn under this section (#3394).
	Branch *branchView
}

// agentsOwn is the repository's own entries in st, less the server's (as a
// level keeps them: levels.Copy).
func agentsOwn(st settings.Settings, base config.Config) levels.Detection {
	return levels.Detection{BranchPrefixes: st.AgentBranchPrefixes, Authors: st.AgentAuthors}.
		Without(levels.Detection{BranchPrefixes: base.Agents.BranchPrefixes, Authors: base.Agents.Authors})
}

// detectionMaxText bounds a Detection in words: longer than other values,
// so two lists that differ late still read differently.
const detectionMaxText = 200

// ownDetectionWords is a repository's own agent entries v (a level's value:
// nil when it adds none) in words: "none added" for none. ok is false for
// a value of another type.
func ownDetectionWords(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "none added", true
	case levels.Detection:
		if len(x.BranchPrefixes)+len(x.Authors) == 0 {
			return "none added", true
		}
		return detectionText(x, detectionMaxText), true
	}
	return "", false
}

// detectionText is d in words, at most max characters: "branches claude/,
// codex/; accounts my-bot", or "none".
func detectionText(d levels.Detection, max int) string {
	var parts []string
	if len(d.BranchPrefixes) > 0 {
		parts = append(parts, "branches "+strings.Join(d.BranchPrefixes, ", "))
	}
	if len(d.Authors) > 0 {
		parts = append(parts, "accounts "+strings.Join(d.Authors, ", "))
	}
	if len(parts) == 0 {
		return "none"
	}
	out := strings.Join(parts, "; ")
	if r := []rune(out); len(r) > max {
		out = string(r[:max]) + "…"
	}
	return out
}

// serverAgentsText is the server's lists in a sentence.
func serverAgentsText(base config.Config) string {
	p, a := "no branch prefixes", "no accounts"
	if l := base.Agents.BranchPrefixes; len(l) > 0 {
		p = "branches starting with " + strings.Join(l, ", ")
	}
	if l := base.Agents.Authors; len(l) > 0 {
		a = "pull requests opened by " + strings.Join(l, ", ")
	}
	return "This server already counts " + p + ", and " + a + ". What you add here counts too."
}
