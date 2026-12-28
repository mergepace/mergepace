// Package docpick finds, in the file list Mergepace keeps of a repository, the
// documents, folders and skills a person can add for agents to read
// (docs/design/knowledge/README.md, "The picker"). It reads nothing itself.
package docpick

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
)

// Kind is what an Item is.
type Kind string

// The kinds: a text file, a folder with text files directly in it, and a
// folder with a SKILL.md.
const (
	Document Kind = "document"
	Folder   Kind = "folder"
	Skill    Kind = "skill"
)

// Item is one thing that can be added.
type Item struct {
	Kind Kind
	Path string
	// Files is how many text files are directly in a Folder.
	Files int
}

// Name is the last part of its path.
func (i Item) Name() string { return path.Base(i.Path) }

// IsText reports whether p is a file agents can read as a document.
func IsText(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown", ".txt":
		return true
	}
	return false
}

// Whole reports whether every file of the repository is in t.
func Whole(t *codehost.Tree) bool { return t.Complete && len(t.Files) == t.AllFiles }

// Find gives the first most items of t that hold every word of q, in any
// order and case, and how many there are. Without words, what is under docs/
// and skills/ comes first; with words, what has them all in its own name. A
// skill's files are never items of their own: the skill is.
func Find(t *codehost.Tree, q string, most int) (items []Item, total int) {
	words := strings.Fields(strings.ToLower(q))
	for _, i := range all(t) {
		if holds(strings.ToLower(i.Path), words) {
			items = append(items, i)
		}
	}
	rank := func(i Item) int {
		if len(words) == 0 {
			if usual(i.Path) {
				return 0
			}
			return 1
		}
		if holds(strings.ToLower(i.Name()), words) {
			return 0
		}
		return 1
	}
	depth := func(i Item) int {
		if i.Kind == Folder { // beside the files in it
			return strings.Count(i.Path, "/") + 1
		}
		return strings.Count(i.Path, "/")
	}
	slices.SortFunc(items, func(a, b Item) int {
		return cmp.Or(rank(a)-rank(b), depth(a)-depth(b), strings.Compare(a.Path, b.Path))
	})
	return items[:min(most, len(items))], len(items)
}

func holds(s string, words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(s, w) })
}

// usual reports whether p is where documents and skills usually are.
func usual(p string) bool {
	top, _, _ := strings.Cut(strings.ToLower(p), "/")
	return top == "docs" || slices.Contains(strings.Split(strings.ToLower(path.Dir(p)), "/"), "skills")
}

// all are the items of t, in no order.
func all(t *codehost.Tree) (out []Item) {
	skills := map[string]bool{}
	for _, f := range t.Files {
		if dir := path.Dir(f); dir != "." && strings.EqualFold(path.Base(f), agentrules.SkillFile) && !skills[dir] {
			skills[dir] = true
			out = append(out, Item{Kind: Skill, Path: dir})
		}
	}
	inSkill := func(p string) bool {
		for ; p != "."; p = path.Dir(p) {
			if skills[p] {
				return true
			}
		}
		return false
	}
	texts := map[string]int{}
	for _, f := range t.Files {
		if !IsText(f) || inSkill(path.Dir(f)) || strings.EqualFold(path.Base(f), agentrules.SkillFile) {
			continue
		}
		out = append(out, Item{Kind: Document, Path: f})
		if dir := path.Dir(f); dir != "." {
			texts[dir]++
		}
	}
	for dir, n := range texts {
		out = append(out, Item{Kind: Folder, Path: dir, Files: n})
	}
	return out
}

// first are the documents a new repository's agents need most, by a word of
// their name.
var first = []string{"architecture", "contributing", "security"}

// Start gives what to offer when agents get little of t yet: its
// architecture, contributing and security documents, the nearest to the top of
// each, then its skills.
func Start(t *codehost.Tree) (out []Item) {
	for _, word := range first {
		found, _ := Find(t, word, 1000)
		i := slices.IndexFunc(found, func(i Item) bool {
			name := strings.ToLower(strings.TrimSuffix(i.Name(), path.Ext(i.Name())))
			return i.Kind == Document && (name == word || word == first[0] && strings.Contains(name, word))
		})
		if i >= 0 {
			out = append(out, found[i])
		}
	}
	skills := slices.DeleteFunc(all(t), func(i Item) bool { return i.Kind != Skill })
	slices.SortFunc(skills, func(a, b Item) int { return strings.Compare(a.Path, b.Path) })
	return append(out, skills...)
}
