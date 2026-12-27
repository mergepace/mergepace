// Package reviewkindsui works out what the Reviewers panel shows for kinds
// of reviewers ("Reviewers for some files": docs/design/kinds/README.md,
// "What a person sees") and what each press changes: the rows of kinds that
// are on, what Add one lists, how many of the last pull requests a choice
// would have read, and the "Looser:" lines a change asks about. Facts in,
// answer out: no server, no database, no call to another service.
package reviewkindsui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Every is the pattern saved for "Every pull request" (owner, 2026-12-27).
const Every = "**"

// Pulls are the files each of the last merged pull requests changed, from
// saved data. A pull request whose list was cut short is left out by the
// caller, so every entry here is whole.
type Pulls [][]string

// Read is how many of the pulls a kind with these files would have read.
func (p Pulls) Read(files []string) int {
	set := match.CompileSet(files)
	n := 0
	for _, changed := range p {
		for _, f := range changed {
			if set.Any(strings.Trim(f, "/")) {
				n++
				break
			}
		}
	}
	return n
}

// ReadEvery is how many pulls "Every pull request" reads: all of them that
// changed anything.
func (p Pulls) ReadEvery() int { return p.Read([]string{Every}) }

// EveryPull reports whether k is called on every pull request.
func EveryPull(k reviewkinds.Kind) bool { return slices.Contains(k.Files, Every) }

// Row is one kind that is on.
type Row struct {
	Name string
	// Line is "Database · 12 files · needed · 40 of the last 480".
	Line string
	// Needed is whether its approval is needed (false: advice only).
	Needed bool
	Every  bool
}

// Rows are the kinds in ks, each as one line. tree is the default branch's
// file paths, pulls the last merged pull requests.
func Rows(ks []reviewkinds.Kind, tree []string, pulls Pulls) []Row {
	var out []Row
	for _, k := range ks {
		if k.NoReview {
			continue // it tells builders only: nothing here reads it
		}
		parts := []string{k.Name}
		if EveryPull(k) {
			parts = append(parts, "every pull request")
		} else {
			n := len(filesCalled(k.Files, tree))
			parts = append(parts, count(n, "file", "files"))
		}
		if k.Needed() {
			parts = append(parts, "needed")
		} else {
			parts = append(parts, "advice only")
		}
		if len(pulls) > 0 {
			parts = append(parts, fmt.Sprintf("%d of the last %d", pulls.Read(k.Files), len(pulls)))
		}
		out = append(out, Row{Name: k.Name, Line: strings.Join(parts, " · "), Needed: k.Needed(), Every: EveryPull(k)})
	}
	return out
}

// Choice is one kind Add one lists.
type Choice struct {
	Name string
	// Fits is true when the repository's files give a reason for it; those
	// come first.
	Fits bool
	// Reason is one sentence, with the numbers: "This repository has 200
	// migration and SQL files. It would have read 40 of the last 480 pull
	// requests."
	Reason string
	// Files are the patterns it would start with (empty: the admin names
	// them, or picks every pull request).
	Files []string
	// ReadFiles and ReadEvery are how many of the last pull requests
	// "Files that match" and "Every pull request" would have read; Of is
	// how many pull requests that is out of.
	ReadFiles, ReadEvery, Of int
}

// Choices are the ready-made kinds not yet on, the ones that fit this
// repository first (in the design's order), then the rest. tree and pulls
// are saved data; with none, a choice says only what it is.
func Choices(on []reviewkinds.Kind, tree []string, pulls Pulls) []Choice {
	taken := map[string]bool{}
	for _, k := range on {
		taken[strings.ToLower(strings.TrimSpace(k.Name))] = true
	}
	var fit, rest []Choice
	every := pulls.ReadEvery()
	seen := map[string]bool{}
	for _, o := range reviewkinds.Offers(tree) {
		key := strings.ToLower(o.Kind.Name)
		seen[key] = true
		if taken[key] {
			continue
		}
		c := Choice{Name: o.Kind.Name, Fits: true, Files: o.Kind.Files, Reason: o.Reason, ReadEvery: every, Of: len(pulls)}
		if len(pulls) > 0 {
			c.ReadFiles = pulls.Read(o.Kind.Files)
			c.Reason += fmt.Sprintf(" It would have read %d of the last %d pull requests.", c.ReadFiles, len(pulls))
		}
		fit = append(fit, c)
	}
	for _, k := range reviewkinds.ReadyMade() {
		key := strings.ToLower(k.Name)
		if taken[key] || seen[key] {
			continue
		}
		rest = append(rest, Choice{Name: k.Name, ReadEvery: every, Of: len(pulls)})
	}
	return append(fit, rest...)
}

// TurnOn is ks with the ready-made kind name added, needed, with files as
// its patterns, or called on every pull request. ok is false when name
// isn't a ready-made kind, the list is full, the kind is on already, or
// files is empty without every (a kind with no files never reads anything).
func TurnOn(ks []reviewkinds.Kind, name string, files []string, every bool) (out []reviewkinds.Kind, ok bool) {
	for _, k := range ks {
		if strings.EqualFold(k.Name, name) {
			return ks, false
		}
	}
	if len(ks) >= reviewkinds.MaxKinds {
		return ks, false
	}
	for _, k := range reviewkinds.ReadyMade() {
		if !strings.EqualFold(k.Name, name) {
			continue
		}
		if every {
			files = []string{Every}
		}
		if len(files) == 0 {
			return ks, false
		}
		k.Files = slices.Clone(files)
		return append(slices.Clone(ks), k), true
	}
	return ks, false
}

// Remove is ks without the kind name.
func Remove(ks []reviewkinds.Kind, name string) []reviewkinds.Kind {
	return slices.DeleteFunc(slices.Clone(ks), func(k reviewkinds.Kind) bool { return strings.EqualFold(k.Name, name) })
}

// SetNeeded is ks with kind name needed (true) or advice only.
func SetNeeded(ks []reviewkinds.Kind, name string, needed bool) []reviewkinds.Kind {
	return edit(ks, name, func(k *reviewkinds.Kind) { k.Advice = !needed })
}

// SetEvery is ks with kind name called on every pull request (every), or
// back on the files it was given: files, which must not be empty.
func SetEvery(ks []reviewkinds.Kind, name string, every bool, files []string) ([]reviewkinds.Kind, bool) {
	if !every && len(files) == 0 {
		return ks, false
	}
	return edit(ks, name, func(k *reviewkinds.Kind) {
		if every {
			k.Files = []string{Every}
		} else {
			k.Files = slices.Clone(files)
		}
	}), true
}

func edit(ks []reviewkinds.Kind, name string, f func(*reviewkinds.Kind)) []reviewkinds.Kind {
	out := slices.Clone(ks)
	for i := range out {
		if strings.EqualFold(out[i].Name, name) {
			out[i].Files = slices.Clone(out[i].Files)
			f(&out[i])
		}
	}
	return out
}

// Looser is what going from was to now loosens, in plain words, one line
// each, empty when nothing does: turning a kind off, advice only, fewer
// files, and going from every pull request back to files.
func Looser(was, now []reviewkinds.Kind) []string {
	// Every pull request reads all the files a list named: none is taken
	// away by it (reviewkinds.Looser compares patterns, not what they read).
	wide := slices.Clone(now)
	for i, k := range wide {
		if !EveryPull(k) {
			continue
		}
		for _, w := range was {
			if strings.EqualFold(w.Name, k.Name) {
				wide[i].Files = append(slices.Clone(k.Files), w.Files...)
			}
		}
	}
	lines := reviewkinds.Looser(was, wide)
	for i, l := range lines {
		lines[i] = strings.ReplaceAll(l, strconv.Quote(Every), "every pull request, only the files that match")
	}
	return lines
}

func filesCalled(patterns, tree []string) []string {
	set := match.CompileSet(patterns)
	var out []string
	for _, f := range tree {
		if f = strings.Trim(f, "/"); f != "" && set.Any(f) {
			out = append(out, f)
		}
	}
	return out
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
