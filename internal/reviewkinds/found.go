package reviewkinds

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Which files, in any language (docs/design/kinds/README.md, owner,
// 2026-12-27): one of the team's own agents reads the default branch and
// proposes patterns for a kind. Mergepace keeps only the patterns that match
// files there, each with how many, and says which matched nothing. What the
// agent sent is outside text: patterns are only matched against file paths,
// never read as anything else.

// Limits of what an agent proposes for a kind.
const (
	MaxProposed   = 30  // most patterns in one proposal
	MaxPatternLen = 200 // most characters in one pattern
)

// Found is one proposed pattern that matches files on the default branch,
// with how many.
type Found struct {
	Pattern string `json:"pattern"`
	Files   int    `json:"files"`
}

// FoundPatterns is the patterns of found, in order.
func FoundPatterns(found []Found) []string {
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.Pattern)
	}
	return out
}

// CheckProposed says what is wrong with proposed patterns, in plain words, or
// nil: at least one, at most MaxProposed, none blank, too long or with
// characters that can't be kept, and not the pattern for every pull request
// (an admin picks that themselves).
func CheckProposed(proposed []string) error {
	switch {
	case len(proposed) == 0:
		return fmt.Errorf("Send at least one file pattern for the kind, such as **/migrations/**.")
	case len(proposed) > MaxProposed:
		return fmt.Errorf("Send at most %d file patterns, and you sent %d. Keep the ones that say most.", MaxProposed, len(proposed))
	}
	for _, p := range proposed {
		t := strings.TrimSpace(p)
		switch {
		case t == "":
			return fmt.Errorf("One of the file patterns is empty. Remove it and send them again.")
		case !utf8.ValidString(p) || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }):
			return fmt.Errorf("A file pattern has characters Mergepace can't keep. Remove them and send them again.")
		case utf8.RuneCountInString(t) > MaxPatternLen:
			return fmt.Errorf("A file pattern is longer than %d characters. Shorten it and send it again.", MaxPatternLen)
		case strings.Trim(t, "/") == EveryPull:
			return fmt.Errorf("%s matches every file. Send the patterns of the kind's own files; an admin picks Every pull request themselves.", EveryPull)
		}
	}
	return nil
}

// Keep is proposed as Mergepace keeps it against tree, the default branch's
// files: the patterns that match at least one file, each with how many, and
// those that match none (dropped), both in the order sent, each pattern once.
// Nothing is kept from an empty tree.
func Keep(proposed, tree []string) (kept []Found, dropped []string) {
	files := cleanTree(tree)
	seen := map[string]bool{}
	for _, p := range proposed {
		p = strings.Trim(strings.TrimSpace(p), "/")
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if n := countCalled([]string{p}, files); n > 0 {
			kept = append(kept, Found{Pattern: p, Files: n})
		} else {
			dropped = append(dropped, p)
		}
	}
	return kept, dropped
}

// CountFiles is how many files of tree patterns match together, each file
// once.
func CountFiles(patterns, tree []string) int { return countCalled(patterns, cleanTree(tree)) }

// WithFiles is ks with the kind called name reading files in place of its
// own patterns; a kind called on every pull request stays so. on is false
// when no kind in ks has that name: then ks is returned as it is, and
// nothing is turned on.
func WithFiles(ks []Kind, name string, files []string) (out []Kind, on bool) {
	out = make([]Kind, len(ks))
	for i, k := range ks {
		out[i] = clone(k)
		if key(k.Name) != key(name) {
			continue
		}
		on = true
		every := k.Every()
		out[i].Files = slices.Clone(files)
		if every && !slices.Contains(out[i].Files, EveryPull) {
			out[i].Files = append(out[i].Files, EveryPull)
		}
	}
	return out, on
}

// FilesFor is the name of the kind of work name means, as files can be
// proposed for it: one of the ready-made kinds with a reviewer, or one of on
// (the kinds in force) that reads files. ok is false for any other name, and
// for a kind only builders use (it is called by a label).
func FilesFor(name string, on []Kind) (string, bool) {
	for _, k := range append(ReadyMade(), on...) {
		if key(k.Name) == key(name) && !k.NoReview {
			return k.Name, true
		}
	}
	return "", false
}
