package sources

import (
	"cmp"
	"context"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/wording"
)

// Picking pages (docs/design/knowledge/README.md, "The picker"): a person
// who may add a document looks through the titles a connection may read,
// so nobody pastes a link. Only a person starts a search, never an agent
// or a task; the titles are shown to that person and never saved or
// logged.

// The limits of one search.
const (
	// MaxListed is the most pages one search answers.
	MaxListed = 50
	// MaxFind is the most characters of the words searched for.
	MaxFind = 100
	// maxListTitle is the most characters of one title shown.
	maxListTitle = 200
)

// Listed is one page a connection may read, as a picker shows it: its
// title and the address a reference names it by.
type Listed struct {
	Title, Address string
}

// Lister is a source that reads through a connection and can list the
// pages that connection may read.
type Lister interface {
	Through
	// List gives at most most of the pages conn (its options, scope and
	// secrets) may read whose title holds find (any page when find is
	// ""): in one space, page tree or site at a time, one search per
	// entry of the scope at most. Its calls go through the source's
	// client with the context's Guard. Callers use ListWithin, which
	// keeps only what Within allows.
	List(ctx context.Context, conn integration.Connection, find string, most int) ([]Listed, error)
}

// ListerOf is src as a Lister; ok is false for a source that can't list.
func ListerOf(src DocSource) (Lister, bool) {
	l, ok := src.(Lister)
	return l, ok
}

// CleanFind is the words a person searches for, as a search sends them:
// trimmed, on one line, with no control characters, at most MaxFind
// characters.
func CleanFind(find string) string {
	find = strings.Join(strings.FieldsFunc(find, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(find); len(r) > MaxFind {
		find = string(r[:MaxFind])
	}
	return find
}

// ListWithin lists the pages of l that conn may read: at most most (at
// most MaxListed), each once, with a title on one line. A page whose
// address Within refuses is never in the answer, whatever the service
// said: the scope decides, not the service.
func ListWithin(ctx context.Context, l Lister, conn integration.Connection, find string, most int) ([]Listed, error) {
	if most <= 0 || most > MaxListed {
		most = MaxListed
	}
	got, err := l.List(ctx, conn, CleanFind(find), most)
	if err != nil {
		return nil, err
	}
	out := make([]Listed, 0, min(len(got), most))
	seen := map[string]bool{}
	for _, p := range got {
		p.Address = strings.TrimSpace(p.Address)
		if p.Address == "" || seen[strings.ToLower(p.Address)] || l.Check(p.Address) != nil || l.Within(conn, p.Address) != nil {
			continue
		}
		seen[strings.ToLower(p.Address)] = true
		p.Title = listTitle(p.Title)
		out = append(out, p)
		if len(out) == most {
			break
		}
	}
	return out, nil
}

// listTitle is a title as a list shows it: one line, never empty.
func listTitle(t string) string { return cmp.Or(wording.AtWord(t, maxListTitle), "Untitled") }

// titleHas is whether title holds find, in any case ("" holds anything):
// for a source whose service can't search, so it filters what it read.
func titleHas(title, find string) bool {
	return find == "" || strings.Contains(strings.ToLower(title), strings.ToLower(find))
}
