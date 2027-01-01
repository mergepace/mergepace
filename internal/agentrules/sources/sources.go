// Package sources is where the documents agents may read come from (a web
// page, and later Google Docs, Confluence, Notion, SharePoint). Each
// source is an adapter on the shared base (internal/integration): a Spec in
// the area integration.AreaDocSource, registered in Default. Nothing outside
// an adapter's own file names its service.
//
// The limits every source shares are enforced here, in Fetch, not left to
// each adapter. An adapter's test runs the suite in sourcetest.
package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/integration"
)

// The limits every source shares.
const (
	// MaxDocBytes is the most text of one document; the rest is cut.
	MaxDocBytes = 200 * 1024
	// MaxFolderDocs is the most documents read from one folder.
	MaxFolderDocs = 50
	// CutNote ends a document that was cut.
	CutNote = "[cut at 200 KB]"
)

// Doc is one document, as text: Markdown or plain text.
type Doc struct {
	Title string
	Text  string
	// Version changes when the text changes and not otherwise: a hash of the
	// text, or the service's own revision.
	Version string
}

// Changes is how a source learns a document changed.
type Changes string

// The ways a source learns of changes.
const (
	ChangesEvent Changes = "event" // the service tells Mergepace
	ChangesDaily Changes = "daily" // Mergepace reads it once a day
)

// DocSource reads documents from one kind of service.
type DocSource interface {
	// Name is the registered name, the same as Spec().Name.
	Name() string
	// Spec describes the source; its Area is integration.AreaDocSource.
	Spec() integration.Spec
	// Check says what is wrong with an address, in plain words that also say
	// what a good one looks like; nil when it is fine. It makes no call.
	Check(address string) error
	// Read reads one document. Its errors never hold a secret or the
	// service's answer. Callers use Fetch, which adds the shared limits.
	Read(ctx context.Context, address string) (Doc, error)
	// Changes says how the source learns of changes.
	Changes() Changes
}

// Default holds the registered doc sources.
var Default integration.Registry[DocSource]

// Connectable is implemented by a source that reads only through a
// connection. Connected says whether it has one now.
type Connectable interface{ Connected() bool }

// Opener gives the connection one read goes through: its options, scope and
// secrets, opened for that read only.
type Opener func(ctx context.Context) (integration.Connection, error)

// Through is implemented by a source that reads only through a connection
// a workspace keeps (internal/docconnect finds it). Through is a copy of
// the source that reads with open's connection, through client (nil keeps
// the source's own). Within says, with no call, whether address lies inside
// conn's scope (options and scope; no secret needed), in plain words that
// say who can widen it when it doesn't: what was read from outside the
// scope is never served.
type Through interface {
	DocSource
	Connectable
	Through(client *integration.Client, open Opener) DocSource
	Within(conn integration.Connection, address string) error
	// Entry is the one entry that lets conn read address ("Let it read
	// this document"; docs/design/docsources): the key of the scope option
	// it goes in and the line to add there (a space, a project, a page, a
	// document or a site), read from the address alone, with no call and
	// no secret. An address it can't place is an error in plain words.
	Entry(conn integration.Connection, address string) (key, entry string, err error)
}

// Hosted is implemented by a source whose documents have web addresses that
// nothing else can read: a page of an app, behind the app's own sign-in.
type Hosted interface {
	DocSource
	// Hosts is whether u is the address of such a document, with no call.
	Hosts(u *url.URL) bool
}

// AppOf is the source that reads the web address address, when only an app's
// own source can: read as a web page, it would be the app's sign-in page.
func AppOf(address string) (DocSource, bool) {
	u, err := url.Parse(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(address), "+")))
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	for _, src := range Default.All() {
		if h, ok := src.(Hosted); ok && h.Hosts(u) {
			return src, true
		}
	}
	return nil, false
}

// AddEntry is scope with entry added as a line of key (once: an entry
// already there, in any case, adds nothing). scope isn't changed.
func AddEntry(scope map[string]string, key, entry string) map[string]string {
	out := make(map[string]string, len(scope)+1)
	for k, v := range scope {
		out[k] = v
	}
	lines := EntryLines(out[key])
	for _, l := range lines {
		if strings.EqualFold(l, entry) {
			return out
		}
	}
	out[key] = strings.Join(append(lines, strings.TrimSpace(entry)), "\n")
	return out
}

// RemoveEntry is scope without the line entry of key (in any case). removed
// is false when it isn't there. scope isn't changed.
func RemoveEntry(scope map[string]string, key, entry string) (out map[string]string, removed bool) {
	out = make(map[string]string, len(scope))
	for k, v := range scope {
		out[k] = v
	}
	var kept []string
	for _, l := range EntryLines(out[key]) {
		if strings.EqualFold(l, strings.TrimSpace(entry)) {
			removed = true
			continue
		}
		kept = append(kept, l)
	}
	out[key] = strings.Join(kept, "\n")
	return out, removed
}

// EntryLines are the entries of one scope option's value: its lines, with
// blank ones left out.
func EntryLines(v string) []string {
	var out []string
	for _, l := range strings.Split(v, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// ThroughOf is src as a Through source; ok is false for one that reads
// with no connection.
func ThroughOf(src DocSource) (Through, bool) {
	t, ok := src.(Through)
	return t, ok
}

// Readable is true when src can read a document now: it needs no connection,
// or it has one. A source that can only answer "isn't connected" is not
// readable, so no list offers it; it comes back once it has a connection.
func Readable(src DocSource) bool {
	c, ok := src.(Connectable)
	return !ok || c.Connected()
}

// Fetch reads the document at address from src: it checks the address, reads
// it, and applies the shared limits (the text is cut at MaxDocBytes, on a
// character boundary, with a plain note).
func Fetch(ctx context.Context, src DocSource, address string) (Doc, error) {
	if err := src.Check(address); err != nil {
		return Doc{}, err
	}
	doc, err := src.Read(ctx, address)
	if err != nil {
		return Doc{}, err
	}
	doc.Text = CutText(doc.Text)
	if doc.Version == "" {
		doc.Version = VersionOf(doc.Text)
	}
	return doc, nil
}

// CutText cuts text to MaxDocBytes (never inside a character) and adds
// CutNote when it did.
func CutText(text string) string {
	if len(text) <= MaxDocBytes {
		return text
	}
	cut := text[:MaxDocBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return strings.TrimRight(cut, " \n") + "\n\n" + CutNote + "\n"
}

// CapFolder keeps the first MaxFolderDocs items of a folder and says in plain
// words when it dropped some ("" when it didn't).
func CapFolder[T any](items []T) ([]T, string) {
	if len(items) <= MaxFolderDocs {
		return items, ""
	}
	return items[:MaxFolderDocs], fmt.Sprintf("Read the first %d of %d documents in this folder.", MaxFolderDocs, len(items))
}

// VersionOf is the version of a text: a hash of it.
func VersionOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ErrNotText is returned when an address answers with something that isn't
// text (an image, a file to download).
var ErrNotText = errors.New("That address isn't a text page. Give the address of a page or document, not of a file to download.")
