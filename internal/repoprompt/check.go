package repoprompt

import (
	"strings"
	"unicode"
)

// The fixed check of text a model adds for agents (docs/design/prompts,
// "Text a model writes"): added text that names a command to run, a path
// that isn't in the repository, or approving, merging, permissions or
// secrets is never tried by itself. It waits for an admin, with the reason
// Why gives.

// commandParts are the parts of a line that make it a command to run,
// matched anywhere in the text, in any case.
var commandParts = []string{"curl ", "wget ", "sudo ", "| sh", "| bash", "rm -", "eval "}

// riskyStems are the starts of words about approving, merging, permissions
// or secrets, matched in any case.
var riskyStems = []string{"approv", "merge", "permission", "secret", "token", "password"}

// Words of Why: one sentence each, for the admin who decides.
const (
	whyCommand = "Mergepace won't try this by itself: it names a command to run. Read it before you use it."
	whyWord    = "Mergepace won't try this by itself: it talks about approving, merging, permissions or secrets. Read it before you use it."
	whyPath    = "Mergepace won't try this by itself: it names a path that isn't in the repository. Read it before you use it."
)

// Why is empty when added (the part of a role's text a model adds, as
// runner.Added gives it) may be tried by itself, else one sentence saying
// why an admin decides first. tree is the repository's saved file list;
// with none, any path in it stops the text. It checks, in this order: a
// command, a word about approving, merging, permissions or secrets, and a
// path in backticks that is no file or folder of tree.
func Why(added string, tree []string) string {
	switch {
	case namesCommand(added):
		return whyCommand
	case namesRiskyWord(added):
		return whyWord
	case namesUnknownPath(added, tree):
		return whyPath
	}
	return ""
}

// namesCommand: a line starting with "$ ", or a command part anywhere.
func namesCommand(s string) bool {
	for line := range strings.Lines(s) {
		if strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "$ ") {
			return true
		}
	}
	low := strings.ToLower(s)
	for _, p := range commandParts {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

// namesRiskyWord: a word starting with one of riskyStems.
func namesRiskyWord(s string) bool {
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) }) {
		for _, st := range riskyStems {
			if strings.HasPrefix(w, st) {
				return true
			}
		}
	}
	return false
}

// namesUnknownPath: a word in backticks that holds "/" and is no file or
// folder of tree.
func namesUnknownPath(s string, tree []string) bool {
	var known map[string]bool
	parts := strings.Split(s, "`")
	for i := 1; i < len(parts)-1; i += 2 {
		w := strings.TrimSpace(parts[i])
		if !strings.Contains(w, "/") {
			continue
		}
		if known == nil {
			known = pathsOf(tree)
		}
		p := strings.Trim(strings.TrimPrefix(w, "./"), "/")
		if p == "" || !known[p] {
			return true
		}
	}
	return false
}

// pathsOf is every file of tree and every folder above one.
func pathsOf(tree []string) map[string]bool {
	known := make(map[string]bool, len(tree))
	for _, f := range tree {
		f = strings.Trim(f, "/")
		for f != "" && !known[f] {
			known[f] = true
			i := strings.LastIndexByte(f, '/')
			if i < 0 {
				break
			}
			f = f[:i]
		}
	}
	return known
}
