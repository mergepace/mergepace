// Package mustread answers, from facts, which skills and documents a role
// must read for a set of files, which of them don't fit the size limits, and
// which a run hasn't received (must-read design, build order 1). It does no
// I/O and holds no state: callers pass in the references in force and what
// was received.
package mustread

import (
	"sort"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/match"
)

const (
	// MaxCount is the most must-read references for one role in one
	// repository, over all levels.
	MaxCount = 5
	// MaxChars is the most characters of text over all of them.
	MaxChars = 40000
)

// Ref is one skill or document as the levels above set it.
type Ref struct {
	ID       string // stable id of the reference
	Name     string // what a person calls it
	Version  string // the version the run gets
	Size     int    // characters of its text at that version
	Level    int    // 0 is the highest level (server); a larger number is lower
	MustRead bool
	Roles    []string // roles it is for; empty is every role
	Files    []string // paths it is for, as in principles; empty is every task
	// MarkedAt is when it became must-read at this version. Work that
	// started before it isn't held to it.
	MarkedAt time.Time
	// Readable is false when its text can't be read from its source and
	// no saved text exists. Such a text is never missing.
	Readable bool
}

// Read is one saved receipt: a reference at a version that a run got.
type Read struct {
	ID      string
	Version string
}

// Chosen is the answer of Select.
type Chosen struct {
	// List is what the role must read, higher levels first.
	List []Ref
	// DontFit are the must-read ones left out by the limits, in the same
	// order, with their sizes, so a person sees what to trim.
	DontFit []Ref
}

// Select lists the must-read references for role and files. A lower level
// only adds: nothing here removes a reference a higher level marked. At most
// MaxCount fit and MaxChars of text over all; the rest go to DontFit.
func Select(refs []Ref, role string, files []string) Chosen {
	return SelectFor(refs, []string{role}, files)
}

// SelectFor is Select for a start that reads as any of roles: a builder on a
// task of one kind reads as builder and builder/<kind>
// (agentrules.BuilderRoles), so a reference naming only that kind is asked
// for on its tasks and on no other.
func SelectFor(refs []Ref, roles []string, files []string) Chosen {
	var in []Ref
	for _, r := range refs {
		if r.MustRead && agentrules.RolesMatch(r.Roles, roles...) && forFiles(r, files) {
			in = append(in, r)
		}
	}
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Level != in[j].Level {
			return in[i].Level < in[j].Level
		}
		if in[i].Name != in[j].Name {
			return in[i].Name < in[j].Name
		}
		return in[i].ID < in[j].ID
	})
	var c Chosen
	chars := 0
	for _, r := range in {
		if len(c.List) >= MaxCount || chars+r.Size > MaxChars {
			c.DontFit = append(c.DontFit, r)
			continue
		}
		chars += r.Size
		c.List = append(c.List, r)
	}
	return c
}

func forFiles(r Ref, files []string) bool {
	if len(r.Files) == 0 {
		return true
	}
	set := match.CompileSet(r.Files)
	for _, f := range files {
		if set.Any(f) {
			return true
		}
	}
	return false
}

// Missing lists the references in list that the run hasn't received. A read
// of another version counts as missing. It is never missing when the work
// started before the mark (zero started means unknown: nothing is spared),
// or when no one can read the text.
func Missing(list []Ref, got []Read, started time.Time) []Ref {
	have := make(map[Read]bool, len(got))
	for _, g := range got {
		have[g] = true
	}
	var out []Ref
	for _, r := range list {
		switch {
		case !r.Readable:
		case !started.IsZero() && started.Before(r.MarkedAt):
		case have[Read{ID: r.ID, Version: r.Version}]:
		default:
			out = append(out, r)
		}
	}
	return out
}

// Line is one must-read reference as a pull request's check shows it
// (build order 4): received or not, or marked after the work started.
type Line struct {
	Ref Ref
	// Received: a run of the task got its text at Ref.Version. It never
	// says the text was followed.
	Received bool
	// After: the task keeps no version of it, so it was marked after the
	// work started: it holds nothing.
	After bool
}

// Lines are the lines of list (Select's answer for the builder and the
// pull request's files): kept says, by ID, which ones the task keeps a
// version of, and got is what the task's runs received. Only a kept one
// can be missing; any other was marked after the work started.
func Lines(list []Ref, kept map[string]bool, got []Read) []Line {
	var held []Ref
	for _, r := range list {
		if kept[r.ID] {
			held = append(held, r)
		}
	}
	missing := map[string]bool{}
	for _, r := range Missing(held, got, time.Time{}) {
		missing[r.ID] = true
	}
	out := make([]Line, 0, len(list))
	for _, r := range list {
		out = append(out, Line{Ref: r, After: !kept[r.ID], Received: kept[r.ID] && !missing[r.ID]})
	}
	return out
}
