package settings

import (
	"sort"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// maxSlug is the longest slug of a suggested branch name; legacySlug is the
// one branches were named with before the shorter names (still accepted for
// claims handed out then, see Naming.Legacy).
const (
	maxSlug    = 24
	legacySlug = 40
)

// SuggestBranch is the branch name and type (fix, feat, docs, test, ci,
// chore) Mergepace suggests for a task, from its issue number, title,
// Paths, and tier (owner, 2026-11-21):
//
//	<type>/<issue>-<slug>   e.g. fix/3331-approved-prs-unmerged
//
// The slug is the title without its "Bug:", "Polish:", "Idea:", "Docs:" or
// type prefix ("feat:", "fix(web):"), in lower case a-z, 0-9 and "-", cut at
// a "-" within 24 characters, never ending in a joining word ("and",
// "the"). A task that isn't an issue ("fix-login") keeps its own name
// as its branch; one with a colon ("mergepace:fix-main") gets
// <type>/<name after the colon>. Nothing but a-z, 0-9 and "-" ever comes
// from the title, so the name is plain text and safe in a branch.
// An existing pull request's branch is not this function's to change.
func SuggestBranch(task, title string, paths []string, tier string) (branch, typ string) {
	return Naming{}.Suggest(task, title, paths, nil, tier)
}

// Naming is a repository's own branch naming (agents.branch_name and
// agents.branch_types, config.Config.Agents). The zero value is Mergepace's
// own: {type}/{issue}-{slug} and the built-in types.
type Naming struct {
	// Pattern has {type}, {issue}, {slug} and {task}; one that can't be
	// used (config.BranchNameError) counts as the default.
	Pattern string
	// Types maps a label ("enhancement") or a title prefix ending in a
	// colon ("Polish:") to a type, over the built-in rules. Entries that
	// can't be used are left out.
	Types map[string]string
	// legacy names as before the shorter names: 40 characters, type
	// prefixes like "feat:" kept in the slug. Set by Legacy.
	legacy bool
}

// Legacy is n naming the way branches were named before the shorter names
// (a slug of up to 40 characters, "feat:"-style prefixes kept in it). A
// task that already had a claim keeps its branch name, so a pushed branch
// with this name is still accepted.
func (n Naming) Legacy() Naming {
	n.legacy = true
	return n
}

// NamingOf is the naming c holds.
func NamingOf(c config.Config) Naming {
	return Naming{Pattern: c.Agents.BranchName, Types: c.Agents.BranchTypes}
}

// Suggest is SuggestBranch with this naming and the task's labels (nil
// when its source has none). The pattern fills in for an issue task; any
// other task keeps the names SuggestBranch gives. Types from Types win over
// the built-in ones: a title prefix first, then a label (in alphabetical
// order, so the choice never varies). A name git would refuse falls back to
// the default pattern, so a task always has a branch.
func (n Naming) Suggest(task, title string, paths, labels []string, tier string) (branch, typ string) {
	types := config.CleanBranchTypes(n.Types)
	rest, prefix := splitTitlePrefix(title, n.legacy)
	custom, rest2, ok := customType(types, title, rest, labels)
	typ = branchType(prefix, rest, paths, labels, tier)
	if ok {
		typ, rest = custom, rest2
	}
	switch {
	case IsIssue(task):
		slug := slugMax(rest, n.slugLen(), !n.legacy)
		pattern := config.BranchNameOrDefault(n.Pattern)
		name := config.ExpandBranchName(pattern, typ, task[1:], slug, task[1:])
		if config.BranchNameProblem(name) != "" {
			name = config.ExpandBranchName(config.DefaultBranchName, typ, task[1:], slug, task[1:])
		}
		return name, typ
	case strings.Contains(task, ":"):
		name := slugMax(task[strings.Index(task, ":")+1:], n.slugLen(), !n.legacy)
		if name == "" {
			return task, typ
		}
		if after, ok := strings.CutPrefix(name, "fix-"); ok && after != "" {
			return "fix/" + after, "fix"
		}
		return typ + "/" + name, typ
	}
	return task, typ
}

// customType is the type types gives a task, and its title without the
// matching title prefix (builtinRest, the title without a built-in prefix,
// for a label): a title prefix ("Polish:", any case) first, then
// a label, in alphabetical order.
func customType(types map[string]string, title, builtinRest string, labels []string) (typ, rest string, ok bool) {
	if len(types) == 0 {
		return "", "", false
	}
	keys := make([]string, 0, len(types))
	for k := range types {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t := strings.TrimSpace(title)
	for _, k := range keys {
		if !strings.HasSuffix(k, ":") || len(t) < len(k) || !strings.EqualFold(t[:len(k)], k) {
			continue
		}
		return types[k], strings.TrimSpace(t[len(k):]), true
	}
	for _, k := range keys {
		if strings.HasSuffix(k, ":") {
			continue
		}
		for _, l := range labels {
			if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(k)) {
				return types[k], builtinRest, true
			}
		}
	}
	return "", "", false
}

// splitTitlePrefix splits a title's "Bug:", "Polish:", "Idea:" or "Docs:"
// prefix (any case) from the rest.
func splitTitlePrefix(title string, legacy bool) (rest, prefix string) {
	t := strings.TrimSpace(title)
	i := strings.IndexByte(t, ':')
	if i < 0 {
		return t, ""
	}
	p := strings.ToLower(strings.TrimSpace(t[:i]))
	switch p {
	case "bug", "polish", "idea", "docs":
		return strings.TrimSpace(t[i+1:]), p
	}
	if legacy {
		return t, ""
	}
	// "feat:", "fix(web):", "feat!:": a type written once, so not again in the slug.
	if j := strings.IndexByte(p, '('); j > 0 && strings.HasSuffix(p, ")") {
		p = p[:j]
	}
	p = strings.TrimSuffix(p, "!")
	switch p {
	case "feat", "fix", "test", "ci", "chore":
		return strings.TrimSpace(t[i+1:]), p
	}
	return t, ""
}

// branchType is the built-in type: a title prefix first, then the "bug"
// (fix) or "documentation" (docs) label, then the files and tier.
func branchType(prefix, rest string, paths, labels []string, tier string) string {
	switch {
	case prefix == "bug":
		if r := strings.ToLower(rest); strings.HasPrefix(r, "docs wrong") || strings.HasPrefix(r, "docs: wrong") {
			return "docs"
		}
		return "fix"
	case prefix == "docs":
		return "docs"
	case prefix == "feat", prefix == "fix", prefix == "test", prefix == "ci", prefix == "chore":
		return prefix
	case prefix == "" && hasLabel(labels, "bug"):
		return "fix"
	case prefix == "" && hasLabel(labels, "documentation"):
		return "docs"
	case tier == "light" && allPaths(paths, isDocPath):
		return "docs"
	case allPaths(paths, isTestPath):
		return "test"
	case allPaths(paths, isCIPath):
		return "ci"
	case prefix == "polish":
		return "chore"
	}
	return "feat"
}

func hasLabel(labels []string, name string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), name) {
			return true
		}
	}
	return false
}

func allPaths(paths []string, ok func(string) bool) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if !ok(p) {
			return false
		}
	}
	return true
}

func isDocPath(p string) bool { return strings.HasPrefix(p, "docs/") }
func isTestPath(p string) bool {
	return strings.HasSuffix(p, "_test.go") || strings.Contains(p, "/testdata/")
}
func isCIPath(p string) bool { return strings.HasPrefix(p, ".github/") }

// Slug is s in lower case a-z, 0-9 and "-": other characters become one
// "-", at most 24 characters, cut between words, with no leading or trailing
// "-" and no joining word ("and", "the", "a", "of", "to"...) at the end.
func Slug(s string) string { return slugMax(s, maxSlug, true) }

func (n Naming) slugLen() int {
	if n.legacy {
		return legacySlug
	}
	return maxSlug
}

// slugMax is Slug cut at max characters; dropJoining says whether a joining
// word at the end goes (the legacy slug kept it).
func slugMax(s string, max int, dropJoining bool) string {
	var b strings.Builder
	dash := true
	for _, c := range strings.ToLower(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			dash = false
		case !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > max {
		if i := strings.LastIndexByte(out[:max+1], '-'); i > 0 {
			out = out[:i]
		} else {
			out = out[:max]
		}
	}
	// Drop joining words left at the end, as long as a word remains.
	for dropJoining {
		i := strings.LastIndexByte(out, '-')
		if i <= 0 || !joiningWords[out[i+1:]] {
			break
		}
		out = out[:i]
	}
	return strings.Trim(out, "-")
}

// joiningWords are words a slug never ends with.
var joiningWords = map[string]bool{
	"a": true, "an": true, "and": true, "or": true, "the": true, "of": true,
	"to": true, "in": true, "on": true, "for": true, "with": true, "at": true,
	"by": true, "from": true, "is": true, "as": true, "into": true,
}
