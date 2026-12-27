// Package find puts together what the box in the app bar answers with: the
// features somebody means (internal/featurelist), and the repositories, tasks,
// pull requests and people with the words typed in their names.
//
// It looks through what it is given and nothing else. What a person may see
// is decided where the lists are made (internal/web).
package find

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/web/ui"
)

// The most the box answers with, of each kind.
const (
	ReposMax  = 8
	ThingsMax = 8
	PeopleMax = 5
	// queryMax is how many characters of what was typed count.
	queryMax = 100
)

// Thing is something with a name of its own: a repository, a task, a pull
// request, a person.
type Thing struct {
	Title, Line, Href string
	// Ref is what else it is known by, whole: "#41", "PROJ-12".
	Ref string
}

// Group is one kind of answer.
type Group struct {
	ID, Name string
	Things   []Thing
}

// View is the answer to what was typed.
type View struct {
	// Query is what was typed; empty, Groups are the places to go.
	Query  string
	Groups []Group
	// Note says what couldn't be looked through just now.
	Note string
	// Repo is the page's repository, sent back with the next search.
	Repo string
}

// Clean is what counts of the text typed: one line, not too long.
func Clean(q string) string {
	q = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(q, ""))), " ")
	if r := []rune(q); len(r) > queryMax {
		q = strings.TrimSpace(string(r[:queryMax]))
	}
	return q
}

// Add puts a group in v, when it has anything.
func (v *View) Add(id, name string, things []Thing) {
	if len(things) > 0 {
		v.Groups = append(v.Groups, Group{ID: id, Name: name, Things: things})
	}
}

// Count is how many answers there are.
func (v View) Count() int {
	n := 0
	for _, g := range v.Groups {
		n += len(g.Things)
	}
	return n
}

// Rows are g's things for the shared rows.
func (g Group) Rows() []ui.Row {
	rows := make([]ui.Row, 0, len(g.Things))
	for _, t := range g.Things {
		rows = append(rows, ui.Row{Title: t.Title, Line: t.Line, Href: t.Href})
	}
	return rows
}

// Repos are the names (owner/name) that have q in them, those that start
// with it first, at most ReposMax: the page's own filter of its list.
func Repos(q string, names []string) []string {
	q = strings.ToLower(q)
	rank := func(name string) int {
		name = strings.ToLower(name)
		_, short, _ := strings.Cut(name, "/")
		switch {
		case q == "" || !strings.Contains(name, q):
			return 0
		case strings.HasPrefix(short, q):
			return 3
		case strings.HasPrefix(name, q):
			return 2
		}
		return 1
	}
	return best(names, rank, ReposMax)
}

// joining are words a title may lack though they were typed.
var joining = []string{"a", "an", "and", "for", "in", "of", "on", "the", "to"}

// Things are those of list that have every word of q in their title, as the
// start of a word, or that are known by it ("41", "#41"), at most limit. One
// known by it comes first; then the more whole words, the better.
func Things(q string, list []Thing, limit int) []Thing {
	typed := words(q)
	if kept := slices.DeleteFunc(slices.Clone(typed), func(w string) bool { return slices.Contains(joining, w) }); len(kept) > 0 {
		typed = kept
	}
	ref := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(q), "#"))
	if len(typed) == 0 || ref == "" {
		return nil
	}
	return best(list, func(t Thing) int {
		if t.Ref != "" && strings.ToLower(strings.TrimPrefix(t.Ref, "#")) == ref {
			return 1 + 2*len(typed) + 1
		}
		title, score := words(t.Title), 1
		for _, w := range typed {
			switch {
			case slices.Contains(title, w):
				score += 2
			case slices.ContainsFunc(title, func(x string) bool { return strings.HasPrefix(x, w) }):
				score++
			default:
				return 0
			}
		}
		return score
	}, limit)
}

// best are the items rank gives more than 0, the highest first and otherwise
// in their order, at most limit.
func best[T any](list []T, rank func(T) int, limit int) []T {
	type hit struct {
		item T
		rank int
	}
	var hits []hit
	for _, item := range list {
		if n := rank(item); n > 0 {
			hits = append(hits, hit{item, n})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.rank, a.rank) })
	var out []T
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.item)
	}
	return out
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
