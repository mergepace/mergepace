package docconnect

import (
	"errors"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// "Let it read this document" (#1259; docs/design/docsources, "Adding a
// document gives access to it"): a document outside what a workspace's
// connection may read is added on Rules together with the one entry (a
// space, a project, a page, a document or a site) that lets the connection
// read it, both or neither. The entry comes from the source's own reading
// of the address (sources.Through's Entry), never from what a person typed
// as an ID, and only a person who may widen the connection gets the
// button: it is a "Looser:" step. Nothing here widens a connection by
// itself; the pages ask, and the integrations API saves.

// Words of the step.
const (
	// AskAnAdmin is what anyone else reads after Ask.
	AskAnAdmin = "Ask an admin of the workspace."
	// RemoveLabel is the button of each entry on the connection's page.
	RemoveLabel = "Remove"
)

// Widening is the entry one document needs in a workspace's connection.
type Widening struct {
	// Source and Title are the source's name and title (its Spec).
	Source, Title string
	// Key is the scope option the entry goes in, Label its label.
	Key, Label string
	Entry      string
	// Scope is the connection's scope with Entry added.
	Scope map[string]string
}

// what is the entry in words: "the project KAN", or "this page" for one that
// only has an ID.
func (w Widening) what() string {
	one := strings.TrimSuffix(strings.ToLower(w.Label), "s")
	if len(w.Entry) > maxEntryWords {
		return "this " + one
	}
	return "the " + one + " " + w.Entry
}

// maxEntryWords is the longest entry a sentence names.
const maxEntryWords = 20

// Do is the button: what Mergepace may read from then on.
func (w Widening) Do() string { return "Let Mergepace read " + w.what() }

// Says is the question over it.
func (w Widening) Says() string {
	if len(w.Entry) > maxEntryWords {
		return "Mergepace may read " + w.what() + " in " + w.Title + " then."
	}
	return "Mergepace may read all of " + w.what() + " in " + w.Title + " then, not only this document."
}

// Ask is the line over the question: the source can't read the document
// yet.
func (w Widening) Ask() string { return w.Title + " can't read this document yet." }

// Looser is the step's "Looser:" line: what the connection may read more.
func (w Widening) Looser() string {
	return w.Title + " for this workspace may also read " + strings.ToLower(w.Label) + ": " + w.Entry + "."
}

// Refused is what a person who may not widen the connection reads.
func (w Widening) Refused() string { return w.Ask() + " " + AskAnAdmin }

// PickInstead is what a person reads for a source whose documents are
// picked in the source's own chooser (Google Docs with Connect with
// Google): there the chooser takes the place of the step, as only it gives
// Mergepace access; more is its button ("Choose documents in Google").
func (w Widening) PickInstead(more string) string {
	return w.Ask() + " A workspace admin can pick it with " + more + ", under the workspace's Knowledge › Documents."
}

// errWiderStill is a widening that wouldn't make the document readable: it
// is refused rather than adding an entry that does nothing.
var errWiderStill = errors.New("Mergepace can't tell which part of the connection this document needs, so it adds nothing. Check the address.")

// WideningFor is the entry conn, a workspace's connection to src, needs to
// read address: ok is false when it reads it already. An address the
// source can't place (or a widening that still wouldn't read it) is an
// error in plain words, and nothing is offered (fail closed).
func WideningFor(src sources.Through, conn store.Connection, address string) (w Widening, ok bool, err error) {
	if err := src.Check(address); err != nil {
		return Widening{}, false, err
	}
	now := integration.Connection{Options: conn.Options, Scope: conn.Scope}
	if src.Within(now, address) == nil {
		return Widening{}, false, nil
	}
	key, entry, err := src.Entry(now, address)
	if err != nil {
		return Widening{}, false, err
	}
	spec := src.Spec()
	i := slices.IndexFunc(spec.Scope, func(o integration.Option) bool { return o.Key == key })
	if i < 0 || strings.TrimSpace(entry) == "" {
		return Widening{}, false, errWiderStill
	}
	scope := sources.AddEntry(conn.Scope, key, entry)
	if src.Within(integration.Connection{Options: conn.Options, Scope: scope}, address) != nil {
		return Widening{}, false, errWiderStill
	}
	if _, err := spec.CheckScope(scope); err != nil {
		return Widening{}, false, err
	}
	return Widening{Source: spec.Name, Title: spec.Title, Key: key, Label: spec.Scope[i].Label, Entry: strings.TrimSpace(entry), Scope: scope}, true, nil
}

// Reads is one entry a connection may read, as its page lists it.
type Reads struct {
	Key, Label, Entry string
	// Title is a document on Rules it lets the connection read, by its
	// title; "" when none is known.
	Title string
}

// ReadsOf are what conn, a connection to src, may read: each entry of each
// of the Spec's scope options, in their order, titled by the first of refs
// (documents on Rules) whose address that entry lets it read.
func ReadsOf(src sources.Through, conn store.Connection, refs []agentrules.Reference) []Reads {
	opts := integration.Connection{Options: conn.Options, Scope: conn.Scope}
	titles := map[string]string{}
	for _, ref := range refs {
		if ref.Source != src.Name() {
			continue
		}
		key, entry, err := src.Entry(opts, ref.Address)
		at := key + "\n" + strings.ToLower(entry)
		if err == nil && titles[at] == "" && strings.TrimSpace(ref.Title) != "" {
			titles[at] = strings.TrimSpace(ref.Title)
		}
	}
	var out []Reads
	for _, o := range src.Spec().Scope {
		for _, e := range sources.EntryLines(conn.Scope[o.Key]) {
			out = append(out, Reads{Key: o.Key, Label: o.Label, Entry: e, Title: titles[o.Key+"\n"+strings.ToLower(e)]})
		}
	}
	return out
}

// Line is the entry in words, under its title: "Spaces: ENG".
func (r Reads) Line() string { return r.Label + ": " + r.Entry }

// Without is conn's scope without the entry key and entry of src's Spec:
// ok is false when the Spec has no such option or the entry isn't there.
func Without(src sources.Through, conn store.Connection, key, entry string) (map[string]string, bool) {
	if !slices.ContainsFunc(src.Spec().Scope, func(o integration.Option) bool { return o.Key == key }) {
		return nil, false
	}
	return sources.RemoveEntry(conn.Scope, key, entry)
}

// SameDocument is whether a and b are the same document: its source (case
// ignored) and address, spaces around them ignored. Its title and roles
// don't count, as they don't change what is read.
func SameDocument(a, b agentrules.Reference) bool {
	return strings.EqualFold(strings.TrimSpace(a.Source), strings.TrimSpace(b.Source)) && strings.TrimSpace(a.Address) == strings.TrimSpace(b.Address)
}

// WithoutDocument is refs without doc (SameDocument), for taking a document
// off again when its connection couldn't be widened. refs is not changed.
func WithoutDocument(refs []agentrules.Reference, doc agentrules.Reference) []agentrules.Reference {
	var out []agentrules.Reference
	for _, x := range refs {
		if !SameDocument(x, doc) {
			out = append(out, x)
		}
	}
	return out
}
