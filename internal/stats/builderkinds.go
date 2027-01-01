package stats

import (
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/wording"
)

// Does a kind of work help builders (#1737; docs/design/kinds/builders.md,
// "Does it help"): of an agent's merged pull requests, how many a kind's
// files call and how many of those a review sent back, before and since the
// kind was on for builders. Counted from saved facts only (BuilderMerge);
// the words on screen are #1252's.

// BuilderKindWindowDays is how far back the merges are counted.
const BuilderKindWindowDays = 90

// BuilderKindEnough is the fewest tasks on a side that tell anything: under
// it the panel says "Too few to tell yet".
const BuilderKindEnough = 30

// BuilderKind is one kind as counted: its name, its file patterns, and when
// it was turned on for builders (zero when unknown or off).
type BuilderKind struct {
	Name    string
	Files   []string
	OnSince time.Time
}

// BuilderKindsOf is ks, the kinds in force for a repository (a level's or
// the workspace's included), as counted: a kind off for builders has no
// time it was on.
func BuilderKindsOf(ks []reviewkinds.Kind) []BuilderKind {
	out := make([]BuilderKind, 0, len(ks))
	for _, k := range ks {
		b := BuilderKind{Name: k.Name, Files: k.Files}
		if k.Builders != nil && k.Builders.On {
			b.OnSince = k.Builders.OnSince
		}
		out = append(out, b)
	}
	return out
}

// BuilderMerge is one saved merge of an agent's pull request: the files it
// changed, when its work started (an agent first took its task, else it
// opened), and whether changes were asked on it at least once.
type BuilderMerge struct {
	PR       int
	Files    []string
	Started  time.Time
	SentBack bool
}

// BuilderSide is one side's numbers: tasks, and how many were sent back.
type BuilderSide struct{ Tasks, SentBack int }

// Enough reports whether the side has enough tasks to tell anything.
func (s BuilderSide) Enough() bool { return s.Tasks >= BuilderKindEnough }

// BuilderKindResult is a kind's numbers. Before is empty for a kind with no
// file patterns (labels only: nothing saved tells its tasks apart). Known is
// false while the time it was turned on is unknown: then nothing is "since",
// and every task it called counts as Before, with Since empty.
type BuilderKindResult struct {
	Before, Since BuilderSide
	Known         bool
}

// CountBuilderKinds counts merges for each kind, by the kind's lower-case
// name. A merge counts for a kind when one of its file patterns matches a
// file the merge changed; it is "since" when its work started at or after
// the kind was on.
func CountBuilderKinds(kinds []BuilderKind, merges []BuilderMerge) map[string]BuilderKindResult {
	out := make(map[string]BuilderKindResult, len(kinds))
	for _, k := range kinds {
		r := BuilderKindResult{Known: !k.OnSince.IsZero()}
		set := match.CompileFolders(k.Files)
		if len(set) > 0 {
			for _, m := range merges {
				if !callsAny(set, m.Files) {
					continue
				}
				side := &r.Before
				if r.Known && !m.Started.Before(k.OnSince) {
					side = &r.Since
				}
				side.Tasks++
				if m.SentBack {
					side.SentBack++
				}
			}
		}
		out[strings.ToLower(strings.TrimSpace(k.Name))] = r
	}
	return out
}

func callsAny(set match.Set, files []string) bool {
	for _, f := range files {
		if set.Any(strings.Trim(f, "/")) {
			return true
		}
	}
	return false
}

// TooFew is what a side with under BuilderKindEnough tasks says, with no
// percentage (docs/design/kinds/builders.md, "Does it help").
const TooFew = "Too few to tell yet"

// Words says a side: "3 of 35 tasks sent back", or TooFew.
func (s BuilderSide) Words() string {
	if !s.Enough() {
		return TooFew
	}
	return strconv.Itoa(s.SentBack) + " of " + wording.Count(s.Tasks, "task", "tasks") + " sent back"
}

// Line says it for a kind's row on the Builders panel. A kind with no tasks
// before it was on says only what happened since; one that isn't on for
// builders (Known false) says nothing, so "" (#1252).
func (r BuilderKindResult) Line() string {
	if !r.Known {
		return ""
	}
	if r.Before.Tasks == 0 || (!r.Before.Enough() && !r.Since.Enough()) {
		if !r.Since.Enough() {
			return TooFew
		}
		return r.Since.Words() + " since it was on"
	}
	return "before it was on: " + r.Before.Words() + "; since: " + r.Since.Words()
}
