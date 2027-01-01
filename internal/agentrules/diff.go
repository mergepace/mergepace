package agentrules

// What changed between two saved lists of house rules, or of documents and
// skills, one rule at a time, and how to put one of them back without
// touching the others (What changed here's Undo). The comparison lives here,
// not in the pages: it takes two lists and says what moved.

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// ChangeKind is what happened to one rule.
type ChangeKind string

// The kinds of change. Renamed is a change of the title alone; a rule whose
// title and text both moved is Changed.
const (
	Added   ChangeKind = "added"
	Removed ChangeKind = "removed"
	Changed ChangeKind = "changed"
	Renamed ChangeKind = "renamed"
)

// ErrChangedSince says a rule can't be put back because it is no longer as
// that change left it: it changed again, or something took its place.
var ErrChangedSince = errors.New("that rule changed again since")

// Shape says how to read a rule of type T: the key that names it across two
// lists, its title, and its text without the title (what a rename leaves
// alone).
type Shape[T any] struct {
	// Key is the rule's own ID, or its title when it has none. Two rules
	// that share one get a counter after it (keys), so each is its own.
	Key   func(T) string
	Title func(T) string
	// Body is the rule as saved, with the title left out.
	Body func(T) string
}

// Change is one rule that moved between two lists.
type Change[T any] struct {
	Kind ChangeKind
	// Key names the rule in the list after the change, or before it when
	// Kind is Removed: what Undo looks for in the list now.
	Key string
	// Title is the rule's title after the change (before it for Removed);
	// OldTitle is its title before a rename or a change.
	Title, OldTitle string
	// Was is the rule before (nil for Added), Now after (nil for Removed).
	Was, Now *T
	// At is where a removed rule stood in the list before, to put it back
	// there.
	At int
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func words(s string) string { return strings.Join(strings.Fields(s), " ") }

// BlockShape reads the house rules.
var BlockShape = Shape[Block]{
	Key: func(b Block) string {
		if b.ID != "" {
			return "id:" + b.ID
		}
		return "title:" + words(b.Title)
	},
	Title: func(b Block) string { return words(b.Title) },
	Body:  func(b Block) string { b.Title = ""; return jsonOf(b) },
}

// ReferenceShape reads the documents and skills.
var ReferenceShape = Shape[Reference]{
	Key:   func(r Reference) string { return "ref:" + r.Ref() },
	Title: func(r Reference) string { return words(cmp.Or(r.Title, r.Name)) },
	Body:  func(r Reference) string { r.Title = ""; return jsonOf(r) },
}

// keys are the keys of list: a second rule with a key an earlier one has
// gets "#2" after it, and so on, so that two identical rules are two.
func keys[T any](sh Shape[T], list []T) []string {
	out := make([]string, len(list))
	seen := map[string]int{}
	for i, x := range list {
		k := sh.Key(x)
		seen[k]++
		if n := seen[k]; n > 1 {
			k += "#" + strconv.Itoa(n)
		}
		out[i] = k
	}
	return out
}

// Diff is what moved from was to now, one Change per rule, in the order of
// now and then of was (the removed ones last). Rules that are the same in
// both say nothing. A rule that lost its title-key and came back under
// another with the same text is one Renamed, not a removal and an addition.
func Diff[T any](sh Shape[T], was, now []T) []Change[T] {
	wk, nk := keys(sh, was), keys(sh, now)
	var out []Change[T]
	var added []int // indexes in now with no key in was
	for i, k := range nk {
		j := slices.Index(wk, k)
		if j < 0 {
			added = append(added, i)
			continue
		}
		before, after := was[j], now[i]
		switch {
		case jsonOf(before) == jsonOf(after):
		case sh.Body(before) == sh.Body(after):
			out = append(out, Change[T]{Kind: Renamed, Key: k, Title: sh.Title(after), OldTitle: sh.Title(before), Was: &before, Now: &after})
		default:
			out = append(out, Change[T]{Kind: Changed, Key: k, Title: sh.Title(after), OldTitle: sh.Title(before), Was: &before, Now: &after, At: j})
		}
	}
	var removed []int // indexes in was with no key in now
	for j, k := range wk {
		if !slices.Contains(nk, k) {
			removed = append(removed, j)
		}
	}
	for _, i := range added {
		after := now[i]
		// One removed rule with the same text under another title: renamed.
		at := slices.IndexFunc(removed, func(j int) bool { return sh.Body(was[j]) == sh.Body(after) })
		if at >= 0 {
			before := was[removed[at]]
			removed = slices.Delete(removed, at, at+1)
			out = append(out, Change[T]{Kind: Renamed, Key: nk[i], Title: sh.Title(after), OldTitle: sh.Title(before), Was: &before, Now: &after})
			continue
		}
		// Title and text moved together, in the same place: changed.
		if at := slices.Index(removed, i); at >= 0 && i < len(was) {
			before := was[i]
			removed = slices.Delete(removed, at, at+1)
			out = append(out, Change[T]{Kind: Changed, Key: nk[i], Title: sh.Title(after), OldTitle: sh.Title(before), Was: &before, Now: &after, At: i})
			continue
		}
		out = append(out, Change[T]{Kind: Added, Key: nk[i], Title: sh.Title(after), Now: &after})
	}
	for _, j := range removed {
		before := was[j]
		out = append(out, Change[T]{Kind: Removed, Key: wk[j], Title: sh.Title(before), Was: &before, At: j})
	}
	return out
}

// Undo puts back the one rule of change in current, and leaves every other
// rule as it is: an added rule is taken out, a removed one returns where it
// stood, a changed or renamed one is the rule it was. It answers
// ErrChangedSince, and nothing else, when that rule isn't as the change left
// it (changed again, or its place is taken), and current itself is not
// touched.
func Undo[T any](sh Shape[T], current []T, ch Change[T]) ([]T, error) {
	ck := keys(sh, current)
	at := slices.Index(ck, ch.Key)
	switch ch.Kind {
	case Removed:
		if at >= 0 || ch.Was == nil {
			return nil, ErrChangedSince
		}
		out := slices.Clone(current)
		return slices.Insert(out, min(ch.At, len(out)), *ch.Was), nil
	case Added, Changed, Renamed:
		if at < 0 || ch.Now == nil || jsonOf(current[at]) != jsonOf(*ch.Now) {
			return nil, ErrChangedSince
		}
		out := slices.Clone(current)
		if ch.Kind == Added {
			return slices.Delete(out, at, at+1), nil
		}
		if ch.Was == nil {
			return nil, ErrChangedSince
		}
		out[at] = *ch.Was
		return out, nil
	}
	return nil, ErrChangedSince
}

// Says is the change in words: added “A”, removed “B”, changed “C”, or
// renamed “Old” to “New”. quote shapes a title (cut short, "none" when
// empty).
func (c Change[T]) Says(quote func(string) string) string {
	if c.Kind == Renamed {
		return "renamed “" + quote(c.OldTitle) + "” to “" + quote(c.Title) + "”"
	}
	return string(c.Kind) + " “" + quote(c.Title) + "”"
}
