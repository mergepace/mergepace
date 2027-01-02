package reviewkinds

import (
	"slices"
	"strings"
)

// Try the app (docs/design/kinds/tryit.md): the ready-made kind whose
// reviewer uses the change instead of reading it. Its approval, hold, files,
// row and numbers are the ones every kind has; what is its own is here: its
// name, its texts, and where its run finds how to start the app.

// TryItName is the name of the ready-made kind that tries the app.
const TryItName = "Try the app"

// GuideFile is the repository's guide for trying the app, read from the
// default branch only, never from the pull request (docs/qa.md).
const GuideFile = "docs/qa.md"

// StartHeading is the heading of the guide's part that says how to start the
// app and how to tell it is ready.
const StartHeading = "Start it"

// tryIt is the ready-made kind. Advice only at first (the design's build
// order): it writes what it found and holds nothing. It names no language,
// framework or start command: the repository's guide says how to start the
// app, and Mergepace guesses none. As for every ready-made kind, builders are
// told something too: how to try their change.
func tryIt() Kind {
	return Kind{
		Name:   TryItName,
		Size:   SizeStandard,
		Advice: true,
		Text:   "Use the flows this change touches the way a person or a caller would: open the page, call the address or run the command the change is about, and check that each does what the change and its task say. Look for what a person would hit: an action that does nothing, a wrong or missing result, an error with no next step. Something that was broken before this change is a note, not a finding.",
		Builders: &Builders{
			On:   true,
			Text: "Say in the pull request how to try the change: which page, address or command, and what it should show.",
		},
	}
}

// IsTryIt reports whether name is the kind that tries the app.
func IsTryIt(name string) bool { return strings.EqualFold(strings.TrimSpace(name), TryItName) }

// GuideState is what is known about the guide's "Start it" steps.
type GuideState int

const (
	// GuideUnknown: the repository's files aren't known, or the guide is
	// there and its steps can only be read by the run.
	GuideUnknown GuideState = iota
	// GuideMissing: the whole file list of the default branch is known and
	// has no guide, so there are no steps to start the app with.
	GuideMissing
)

// GuideIn is what the default branch's file list says about the guide: tree
// is its paths (nil while unknown) and whole tells whether the list is
// complete. Only a complete list without the file says it is missing; the
// rest is unknown (fail closed: no task is offered from a guess).
func GuideIn(tree []string, whole bool) GuideState {
	if tree == nil || !whole {
		return GuideUnknown
	}
	if slices.ContainsFunc(tree, func(p string) bool { return strings.EqualFold(strings.Trim(p, "/"), GuideFile) }) {
		return GuideUnknown
	}
	return GuideMissing
}

// CouldntRow is how many pull requests in a row Try the app couldn't try
// before one Needs you row says so for the repository
// (docs/design/kinds/tryit.md, "When it can't try"). The kind never turns
// itself off: the row only tells a person.
const CouldntRow = 3

// Tried is one start of the Try the app reviewer: the pull request and the
// commit it was started for.
type Tried struct {
	PR   int
	Head string
}

// CouldntInARow are the pull requests, newest first, that Try the app
// couldn't try one after another: tries are its starts, newest first, and
// only each pull request's newest counts; couldnt says whether it couldn't
// try that pull request at that commit (a "couldn't try it" saved for it).
// It stops at the first pull request it tried (or whose try isn't known)
// and at CouldntRow, so it asks couldnt at most CouldntRow+1 times.
func CouldntInARow(tries []Tried, couldnt func(pr int, head string) bool) []int {
	var out []int
	seen := map[int]bool{}
	for _, t := range tries {
		if t.PR <= 0 || seen[t.PR] {
			continue
		}
		seen[t.PR] = true
		if len(out) == CouldntRow || !couldnt(t.PR, t.Head) {
			break
		}
		out = append(out, t.PR)
	}
	return out
}
