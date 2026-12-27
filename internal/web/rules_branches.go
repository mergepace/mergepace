package web

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// ---- Rules › More: Branch names (#3394) ------------------------------------
//
// Part 3 of #326: the pattern (agents.branch_name) and the types
// (agents.branch_types) of the branch Mergepace suggests for each task, set
// next to "Which pull requests come from agents" and saved the same way: at
// once, with the Saved line and Undo, and "Use the server's value". A name is
// only a suggestion for agents, so nothing here is looser or stricter.

// The actions of the Branch names row, sent to the agents' address.

// branchView is the "Branch names" row.
type branchView struct {
	Repo string
	// Pattern and Types are the repository's own pattern and types, as the
	// fields show them (Types one "label or title prefix: type" per line),
	// or as sent when a save was refused.
	Pattern, Types string
	// ServerPattern and ServerTypes are the server's, shown as the fields'
	// placeholders.
	ServerPattern, ServerTypes string
	// Own: the repository has a pattern or types of its own.
	Own     bool
	CanEdit bool
	Note    string
	// Version is the version of the own values shown, sent with every
	// save: a save from a page that is out of date saves nothing.
	Version string
	// PatternError and TypesError are the fields' problems; Problem is why
	// a save saved nothing otherwise; Stale says the values changed since
	// the page was shown.
	PatternError, TypesError, Problem string
	Stale                             bool
	// Unchanged: the last save changed nothing.
	Unchanged bool
	// Example is a branch name built from a real open task, with the
	// values shown; ExampleFor says which task ("for #3331") and is empty
	// for a made-up one.
	Example, ExampleFor string
}

// Open says the "More" fold around Branch names starts open: a value of the
// repository's own is set, or a save left a problem or a note to read.
func (v *branchView) Open() bool {
	return v.Own || v.PatternError != "" || v.TypesError != "" || v.Problem != "" || v.Stale || v.Unchanged
}

// branchTypesText is types one "label or title prefix: type" per line, in
// alphabetical order.
func branchTypesText(types map[string]string) string {
	keys := make([]string, 0, len(types))
	for k := range types {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+": "+types[k])
	}
	return strings.Join(lines, "\n")
}

// parseBranchTypes reads the types field: one "label or title prefix: type"
// per line, the type after the last colon (so "Polish:: chore" is the title
// prefix "Polish:"). Blank lines are skipped. A line that isn't in that form
// is a problem, said in words.
func parseBranchTypes(text string) (map[string]string, string) {
	var out map[string]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.LastIndexByte(line, ':')
		if i < 0 {
			return nil, fmt.Sprintf("%q needs a type after a colon, like enhancement: feat. Add one, or take the line off.", line)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
	}
	return out, ""
}

// mergedBranchTypes is the server's types with the repository's own on top
// (settings.Settings.Config does the same).
func mergedBranchTypes(base, own map[string]string) map[string]string {
	out := maps.Clone(base)
	if out == nil && len(own) > 0 {
		out = map[string]string{}
	}
	maps.Copy(out, own)
	return out
}

// branchExample fills in v's example: a name built from the first open
// task with the pattern and types the fields show now (the server's where a
// field is empty). With no open task, or no router, a made-up one.
func (s *Server) branchExample(r *http.Request, repo string, v *branchView, base config.Config) {
	pattern := v.Pattern
	if config.BranchNameError(pattern) != nil || pattern == "" {
		pattern = v.ServerPattern
	}
	types, _ := parseBranchTypes(v.Types)
	n := settings.Naming{Pattern: pattern, Types: mergedBranchTypes(base.Agents.BranchTypes, config.CleanBranchTypes(types))}
	task, title, tier, labels := "#123", "Bug: Login page shows an error", "standard", []string(nil)
	var paths []string
	// A page drawn from kept state never reads the code host (#5658): it shows
	// the made-up example rather than wait on the task list.
	if s.Router != nil && r != nil && afterSaveAnswer(r) {
		// A save's answer uses the tasks last read, never reading them
		// again before it answers (#846).
		for _, t := range s.Router.CachedTasks(repo) {
			if settings.IsIssue(t.Ref) {
				task, title, tier, paths, labels = t.Ref, t.Title, t.Tier, t.Paths, t.Labels()
				v.ExampleFor = "for " + task
				break
			}
		}
	} else if s.Router != nil && r != nil && !keptHost(r.Context()) {
		if q, err := s.Router.Queue(r.Context(), repo); err == nil {
			for _, t := range q.Tasks {
				if settings.IsIssue(t.Task.Ref) {
					task, title, tier, paths, labels = t.Task.Ref, t.Task.Title, t.Task.Tier, t.Task.Paths, t.Task.Labels()
					v.ExampleFor = "for " + task
					break
				}
			}
		}
	}
	v.Example, _ = n.Suggest(task, title, paths, labels, tier)
}
