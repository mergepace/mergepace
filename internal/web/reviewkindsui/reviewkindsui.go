// Package reviewkindsui works out what the Builders and Reviewers panels show
// for "Kinds of work" (docs/design/kinds/README.md and builders.md, "What a
// person sees") and what each press changes: the rows of kinds that are on,
// with both halves, what Add one lists, how many of the last pull requests a
// choice would have read, and the list a form saves (forms.go). Facts in,
// answer out: no server, no database, no call to another service.
package reviewkindsui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/wording"
)

// Pulls are the files each of the last merged pull requests changed, from
// saved data. A pull request whose list was cut short is left out by the
// caller, so every entry here is whole.
type Pulls [][]string

// Read is how many of the pulls a kind with these files would have read.
func (p Pulls) Read(files []string) int {
	set := match.CompileFolders(files)
	n := 0
	for _, changed := range p {
		if slices.ContainsFunc(changed, func(f string) bool { return set.Any(strings.Trim(f, "/")) }) {
			n++
		}
	}
	return n
}

// readEvery is how many "Every pull request" reads: all that changed a file.
func (p Pulls) readEvery() int { return p.Read([]string{reviewkinds.EveryPull}) }

// ofLast is "40 of the last 200 pull requests", "" with none saved.
func (p Pulls) ofLast(n int) string {
	if len(p) == 0 {
		return ""
	}
	return fmt.Sprintf("%d of the last %s", n, wording.Count(len(p), "pull request", "pull requests"))
}

// line is what a kind's row says under its name: "12 files · builders told ·
// review needed". The number of files is left out while the repository's file
// list isn't known (tree nil), and the review for a kind only builders use.
func line(k reviewkinds.Kind, tree []string) string {
	var parts []string
	files := ownFiles(k)
	switch {
	case k.Every():
		parts = append(parts, "every pull request")
	case tree != nil && len(files) > 0:
		parts = append(parts, wording.Count(called(files, tree), "file", "files"))
	}
	if len(k.Labels) > 0 && !k.Every() {
		parts = append(parts, wording.Count(len(k.Labels), "label", "labels"))
	}
	if told(k) {
		parts = append(parts, "builders told")
	} else {
		parts = append(parts, "builders not told")
	}
	switch {
	case k.Needed():
		parts = append(parts, "review needed")
	case !k.NoReview:
		parts = append(parts, "review is advice only")
	case !forBuildersOnly(k):
		parts = append(parts, "no review")
	}
	return strings.Join(parts, " · ")
}

// told is whether k tells builders something.
func told(k reviewkinds.Kind) bool { return k.Builders != nil && k.Builders.On }

// forBuildersOnly is whether k is Bug fix or Clean-up as they are made: called
// by a label, with no reviewer half to turn on.
func forBuildersOnly(k reviewkinds.Kind) bool {
	return k.NoReview && len(k.Files) == 0 && find(buildersOnly(), k.Name) >= 0
}

// bugLabel is the label a code host's own bug reports have.
const bugLabel = "bug"

// buildersOnly are the ready-made kinds only builders use. The label for
// clean-ups is the team's own: nothing says which it is, so it is asked for.
func buildersOnly() []reviewkinds.Kind { return reviewkinds.BuilderOnly(bugLabel, "clean-up") }

// ownFiles are k's file patterns without the one for every pull request. A
// kind keeps them while it reads every one, so going back needs no typing.
func ownFiles(k reviewkinds.Kind) []string {
	return slices.DeleteFunc(slices.Clone(k.Files), func(f string) bool { return f == reviewkinds.EveryPull })
}

// called is how many files of tree patterns match.
func called(patterns, tree []string) int {
	set := match.CompileFolders(patterns)
	n := 0
	for _, f := range tree {
		if f = strings.Trim(f, "/"); f != "" && set.Any(f) {
			n++
		}
	}
	return n
}

// choice is one ready-made kind Add one lists.
type choice struct {
	name string
	// line is one sentence or two: why it fits, with the numbers.
	line string
	// files are the patterns it would start with. Empty: Mergepace found none
	// here, so an agent is asked which, or the admin picks every pull request
	// or a label.
	files []string
	// builders: only builders use it, for tasks with label ("" when the admin
	// names it).
	builders bool
	label    string
}

// choices are the ready-made kinds that aren't on, the ones Mergepace found
// files for first (Security, from the risky files), then the rest in the
// design's order, then those only builders use. Mergepace names no file
// ending or folder for the rest (owner, 2026-12-27): one of the team's agents
// is asked.
func choices(on []reviewkinds.Kind, tree []string, pulls Pulls) []choice {
	var fit, rest []choice
	offers := reviewkinds.Offers(tree)
	for _, k := range reviewkinds.ReadyMade() {
		if find(on, k.Name) >= 0 {
			continue
		}
		i := slices.IndexFunc(offers, func(o reviewkinds.Offer) bool { return same(o.Kind.Name, k.Name) })
		if i < 0 {
			rest = append(rest, choice{name: k.Name})
			continue
		}
		c := choice{name: k.Name, files: offers[i].Kind.Files, line: offers[i].Reason}
		if of := pulls.ofLast(pulls.Read(c.files)); of != "" {
			c.line += " It would have read " + of + "."
		}
		fit = append(fit, c)
	}
	for _, k := range buildersOnly() {
		if find(on, k.Name) >= 0 {
			continue
		}
		c := choice{name: k.Name, builders: true, line: "For builders only, on tasks with your label for it."}
		if k.Labels[0] == bugLabel {
			c.label, c.line = bugLabel, "For builders only, on tasks with the label "+bugLabel+"."
		}
		rest = append(rest, c)
	}
	return append(fit, rest...)
}

// ready is the ready-made kind called name, with what it tells builders and
// what its reviewer looks for.
func ready(name string) (reviewkinds.Kind, bool) {
	all := append(reviewkinds.ReadyMade(), buildersOnly()...)
	if i := find(all, name); i >= 0 {
		return all[i], true
	}
	return reviewkinds.Kind{}, false
}

// turnOff is ks without kind name: both halves are off.
func turnOff(ks []reviewkinds.Kind, name string) []reviewkinds.Kind {
	return slices.DeleteFunc(slices.Clone(ks), func(k reviewkinds.Kind) bool { return same(k.Name, name) })
}

// patterns are the file patterns saved for files as typed, called on every
// pull request or not.
func patterns(files []string, every bool) []string {
	out := match.FolderPatterns(files)
	if every {
		out = append(out, reviewkinds.EveryPull)
	}
	return out
}

func find(ks []reviewkinds.Kind, name string) int {
	return slices.IndexFunc(ks, func(k reviewkinds.Kind) bool { return same(k.Name, name) })
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

// most is "8 kinds is the most. …", said when no more fit.
var most = strconv.Itoa(reviewkinds.MaxKinds) + " kinds is the most a repository can have. Turn one off to add another."
