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
	// KindStays: a reviewer run of that kind approved an earlier commit
	// (KindLine.At), and none of the kind's files changed since (#1235).
	KindStays
	// KindAsked: a reviewer run of that kind asked for changes
	// (request_changes, #1514) on KindLine.At, and neither a later
	// approval of the kind nor a person's lifted it. It holds the pull
	// request, as KindWaiting does.
	KindAsked
)

// KindLine is one needed kind a pull request calls, for the merge check's
// list: its name, where it stands, and how many of the head's changed files
// call it (Files; Whole is false when the file list wasn't whole, so the
// number may be short or the kind was called for that reason). At is, for
// KindStays, the earlier commit its approval was given for.
type KindLine struct {
	Kind  string
	State KindState
	At    string
	Files int
	Whole bool
}

// Approved reports whether the kind's approval is in.
func (l KindLine) Approved() bool { return l.State != KindWaiting && l.State != KindAsked }

// Text is the line as the merge check shows it, after its mark: "Database:
// approved", "Database: approved 4f2a91c, none of its files changed since",
// "Database: approved by a person", or "Database: waiting for its review (2
// of its files changed)".
func (l KindLine) Text() string {
	switch l.State {
	case KindApproved:
		return l.Kind + ": approved"
	case KindPerson:
		return l.Kind + ": approved by a person"
	case KindStays:
		return l.Kind + ": approved " + l.At[:min(len(l.At), 7)] + ", none of its files changed since"
	case KindAsked:
		return l.Kind + ": asked for changes on " + l.At[:min(len(l.At), 7)]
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

// Mark is the line's mark on the merge check: ✓ once approved, ✗ while
// its request for changes stands, ! while it waits.
func (l KindLine) Mark() rune {
	switch {
	case l.Approved():
		return '✓'
	case l.State == KindAsked:
		return '✗'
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
// when approved(name) says a run of that kind approved it (at is "" for the
// head itself, else the earlier commit whose approval stays, #1235), by a
// person when person is true (a person's approval counts for every kind),
// waiting otherwise. files are the head's changed files, whole when that list is
// complete. The order is called's.
func KindLines(called []NeededKind, files []string, whole bool, person bool, approved func(kind string) (ok bool, at string)) []KindLine {
	return KindLinesAsked(called, files, whole, person, approved, nil)
}

// KindLinesAsked is KindLines with each kind's change request that still
// stands (#1514): asked(name) gives it, when one does (ChangeRequest.
// Stands, against the kind's newest approval that counts). The line is
// then KindAsked, on the request's commit, unless a person approved (a
// person's approval counts for every kind).
func KindLinesAsked(called []NeededKind, files []string, whole bool, person bool, approved func(kind string) (ok bool, at string), asked func(kind string) (ChangeRequest, bool)) []KindLine {
	out := make([]KindLine, 0, len(called))
	for _, k := range called {
		l := KindLine{Kind: strings.TrimSpace(k.Name), Whole: whole, Files: countMatching(k.Files, files)}
		if asked != nil && !person {
			if r, ok := asked(k.Name); ok {
				l.State, l.At = KindAsked, r.SHA
				out = append(out, l)
				continue
			}
		}
		ok, at := false, ""
		if approved != nil {
			ok, at = approved(k.Name)
		}
		switch {
		case ok && at != "":
			l.State, l.At = KindStays, at
		case ok:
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

// Asked is the names of the kinds in lines whose request for changes
// stands (KindAsked), in their order.
func Asked(lines []KindLine) []string {
	var out []string
	for _, l := range lines {
		if l.State == KindAsked {
			out = append(out, l.Kind)
		}
	}
	return out
}

// Staying is the names of the kinds in lines whose approval of an earlier
// commit stays (KindStays), in their order: they aren't asked again.
func Staying(lines []KindLine) []string {
	var out []string
	for _, l := range lines {
		if l.State == KindStays {
			out = append(out, l.Kind)
		}
	}
	return out
}

func countMatching(patterns, files []string) int {
	if len(patterns) == 0 {
		return 0
	}
	set := match.CompileFolders(patterns)
	n := 0
	for _, f := range files {
		if set.Any(strings.Trim(f, "/")) {
			n++
		}
	}
	return n
}
