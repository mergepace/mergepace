package approvals

import (
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// Approvals by kind of reviewer (docs/design/kinds/README.md, "Approving"):
// a needed kind that a pull request calls must approve, on top of what the
// merge rules ask. One kind's approval never counts as another's, as the
// general reviewer's, or toward a number of reviewers; a person's approval
// counts for every kind.

// SameKind reports whether a and b name the same kind: case and spaces
// ignored, "" being the general reviewer.
func SameKind(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// OfKind is the approvals of list given as kind ("" for the general
// reviewer), in their order. The others are left out, so an approval of
// one kind is never counted for another or for the general reviewer.
func OfKind(list []Approval, kind string) []Approval {
	var out []Approval
	for _, a := range list {
		if SameKind(a.Kind, kind) {
			out = append(out, a)
		}
	}
	return out
}

// KindState is where one needed kind stands on a pull request's head.
type KindState int

// The states of a needed kind.
const (
	// KindWaiting: no approval of the kind counts on the head yet.
	KindWaiting KindState = iota
	// KindApproved: a reviewer run of that kind approved the head.
	KindApproved
	// KindPerson: a person's approval stands in for the kind.
	KindPerson
)

// KindLine is one needed kind a pull request calls, for the merge check's
// list: its name, where it stands, and how many of the head's changed files
// call it (Files; Whole is false when the file list wasn't whole, so the
// number may be short or the kind was called for that reason).
type KindLine struct {
	Kind  string
	State KindState
	Files int
	Whole bool
}

// Approved reports whether the kind's approval is in.
func (l KindLine) Approved() bool { return l.State != KindWaiting }

// Text is the line as the merge check shows it, after its mark: "Database:
// approved", "Database: approved by a person", or "Database: waiting for
// its review (2 of its files changed)".
func (l KindLine) Text() string {
	switch l.State {
	case KindApproved:
		return l.Kind + ": approved"
	case KindPerson:
		return l.Kind + ": approved by a person"
	}
	switch {
	case !l.Whole:
		return l.Kind + ": waiting for its review (not every changed file could be listed)"
	case l.Files == 1:
		return l.Kind + ": waiting for its review (1 of its files changed)"
	case l.Files > 1:
		return l.Kind + ": waiting for its review (" + strconv.Itoa(l.Files) + " of its files changed)"
	}
	return l.Kind + ": waiting for its review"
}

// Mark is the line's mark on the merge check: ✓ once approved, ! while it
// waits.
func (l KindLine) Mark() rune {
	if l.Approved() {
		return '✓'
	}
	return '!'
}

// NeededKind is one needed kind a pull request calls, as KindLines takes
// it: its name and the file patterns that call it.
type NeededKind struct {
	Name  string
	Files []string
}

// KindLines is where each needed kind in called stands on a head: approved
// when approved(name) says a run of that kind approved it, by a person when
// person is true (a person's approval counts for every kind), waiting
// otherwise. files are the head's changed files, whole when that list is
// complete. The order is called's.
func KindLines(called []NeededKind, files []string, whole bool, person bool, approved func(kind string) bool) []KindLine {
	out := make([]KindLine, 0, len(called))
	for _, k := range called {
		l := KindLine{Kind: strings.TrimSpace(k.Name), Whole: whole, Files: countMatching(k.Files, files)}
		switch {
		case approved != nil && approved(k.Name):
			l.State = KindApproved
		case person:
			l.State = KindPerson
		}
		out = append(out, l)
	}
	return out
}

// Waiting is the names of the kinds in lines whose approval isn't in, in
// their order: none means no kind holds the head.
func Waiting(lines []KindLine) []string {
	var out []string
	for _, l := range lines {
		if !l.Approved() {
			out = append(out, l.Kind)
		}
	}
	return out
}

func countMatching(patterns, files []string) int {
	if len(patterns) == 0 {
		return 0
	}
	set := match.CompileSet(patterns)
	n := 0
	for _, f := range files {
		if set.Any(strings.Trim(f, "/")) {
			n++
		}
	}
	return n
}
