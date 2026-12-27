// Package reviewkindsui works out what the Reviewers panel shows for kinds
// of reviewers ("Reviewers for some files": docs/design/kinds/README.md,
// "What a person sees") and what each press changes: the rows of kinds that
// are on, what Add one lists, how many of the last pull requests a choice
// would have read, and the list a form saves (forms.go). Facts in, answer
// out: no server, no database, no call to another service.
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
	set := match.CompileSet(files)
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

// line is what a kind's row says under its name: "12 files · needed · 40 of
// the last 200 pull requests". The number of files is left out while the
// repository's file list isn't known (tree nil).
func line(k reviewkinds.Kind, tree []string, pulls Pulls) string {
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
	if k.Needed() {
		parts = append(parts, "needed")
	} else {
		parts = append(parts, "advice only")
	}
	if of := pulls.ofLast(pulls.Read(k.Files)); of != "" && len(k.Files) > 0 {
		parts = append(parts, of)
	}
	return strings.Join(parts, " · ")
}

// ownFiles are k's file patterns without the one for every pull request. A
// kind keeps them while it reads every one, so going back needs no typing.
func ownFiles(k reviewkinds.Kind) []string {
	return slices.DeleteFunc(slices.Clone(k.Files), func(f string) bool { return f == reviewkinds.EveryPull })
}

// called is how many files of tree patterns match.
func called(patterns, tree []string) int {
	set := match.CompileSet(patterns)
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
	// here, so the admin names them or picks every pull request.
	files []string
}

// choices are the ready-made kinds that review nothing yet, the ones that fit
// this repository first (in the design's order), then the rest.
func choices(on []reviewkinds.Kind, tree []string, pulls Pulls) []choice {
	var fit, rest []choice
	offers := reviewkinds.Offers(tree)
	for _, k := range reviewkinds.ReadyMade() {
		if i := find(on, k.Name); i >= 0 && !on[i].NoReview {
			continue
		}
		i := slices.IndexFunc(offers, func(o reviewkinds.Offer) bool { return same(o.Kind.Name, k.Name) })
		if i < 0 {
			c := choice{name: k.Name}
			if tree != nil {
				c.line = "Mergepace found no files for it here."
			}
			rest = append(rest, c)
			continue
		}
		c := choice{name: k.Name, files: offers[i].Kind.Files, line: offers[i].Reason}
		if of := pulls.ofLast(pulls.Read(c.files)); of != "" {
			c.line += " It would have read " + of + "."
		}
		fit = append(fit, c)
	}
	return append(fit, rest...)
}

// turnOn is ks with the ready-made kind name reviewing, its approval needed. A
// kind that only told builders keeps its files and what builders are told.
func turnOn(ks []reviewkinds.Kind, name string, files []string, every bool) ([]reviewkinds.Kind, bool) {
	ready := reviewkinds.ReadyMade()
	i := find(ready, name)
	if i < 0 {
		return ks, false
	}
	k, at := ready[i], find(ks, name)
	if at >= 0 {
		if !ks[at].NoReview {
			return ks, false
		}
		old := ks[at]
		old.NoReview, old.Advice, old.Text, old.Size = false, false, k.Text, k.Size
		if k = old; len(ownFiles(k)) > 0 {
			files = ownFiles(k)
		}
	}
	k.Files = patterns(files, every)
	if len(k.Files) == 0 && len(k.Labels) == 0 {
		return ks, false
	}
	out := slices.Clone(ks)
	if at >= 0 {
		out[at] = k
		return out, true
	}
	return append(out, k), true
}

// turnOff is ks with kind name reviewing nothing. What it tells builders
// stays: that has its own switch.
func turnOff(ks []reviewkinds.Kind, name string) []reviewkinds.Kind {
	out := slices.Clone(ks)
	i := find(out, name)
	switch {
	case i < 0:
	case out[i].Builders != nil && out[i].Builders.On:
		out[i].NoReview, out[i].Advice = true, false
	default:
		out = slices.Delete(out, i, i+1)
	}
	return out
}

// patterns are the file patterns saved for files, called on every pull
// request or not.
func patterns(files []string, every bool) []string {
	out := slices.Clone(files)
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
