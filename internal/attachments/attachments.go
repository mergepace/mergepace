// Package attachments is the files people attach to a task (design
// docs/design/attachments/README.md, build step 1): their names, their
// types by their endings and who wrote the text that holds them, found in
// the task's text Mergepace already has. No file is opened or read: step 1
// only lists them, tells agents their names and counts them, so the owner
// can decide on the rest from the numbers.
//
// Each task source finds its own platform's file links (in its adapter,
// under internal/codehost); this package holds what every source
// shares: the types, how a name is cleaned and the words agents and pages
// get. A name is outside text: it is cut and cleaned here and never
// changes a rule.
package attachments

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/plaintext"
)

// Limits of the files kept and told.
const (
	// MaxName is the longest name kept, in characters.
	MaxName = 100
	// MaxShown is the most names an agent or a page is told.
	MaxShown = 10
	// MaxKept is the most files kept for one task: the rest are counted
	// in Saved.More, so the stats still see them.
	MaxKept = 50
)

// Kind is a file's type, from its name's ending.
type Kind string

// The kinds, as the design's table lists them.
const (
	Picture Kind = "picture"
	Text    Kind = "text"
	Word    Kind = "word"
	PDF     Kind = "pdf"
	Other   Kind = "other"
)

// Kinds are every kind, in the order pages list them.
var Kinds = []Kind{Picture, Text, Word, PDF, Other}

// endings are the endings of each kind but Other.
var endings = map[string]Kind{
	".png": Picture, ".jpg": Picture, ".jpeg": Picture, ".gif": Picture, ".webp": Picture,
	".txt": Text, ".md": Text, ".markdown": Text, ".csv": Text, ".json": Text, ".log": Text,
	".doc": Word, ".docx": Word,
	".pdf": PDF,
}

// KindOf is the kind of a file named name, by its ending, ignoring case:
// Other for any ending not listed, or none.
func KindOf(name string) Kind {
	if k, ok := endings[strings.ToLower(path.Ext(strings.TrimSpace(name)))]; ok {
		return k
	}
	return Other
}

// Label is k in the words a person or an agent reads.
func (k Kind) Label() string {
	switch k {
	case Picture:
		return "picture"
	case Text:
		return "text"
	case Word:
		return "Word file"
	case PDF:
		return "PDF"
	}
	return "other file"
}

// Known says whether k is one of Kinds: a kind read back from the
// database that isn't counts as Other.
func (k Kind) Known() bool {
	for _, x := range Kinds {
		if k == x {
			return true
		}
	}
	return false
}

// Author is whether the person who wrote the text that holds the files
// can write to the repository.
type Author string

// The authors. Unknown counts as one who can't write (fail closed), as
// the design says: "when Mergepace can't tell, it waits".
const (
	Writer    Author = "writer"
	NotWriter Author = "not_writer"
	Unknown   Author = "unknown"
)

// CanWrite says whether a is known to write: Unknown and anything not
// listed never do.
func (a Author) CanWrite() bool { return a == Writer }

// AuthorOf reads a saved author: anything not listed is Unknown.
func AuthorOf(s string) Author {
	switch Author(s) {
	case Writer, NotWriter:
		return Author(s)
	}
	return Unknown
}

// File is one attached file: its name, cleaned (CleanName), and its kind.
type File struct {
	Name string
	Kind Kind
}

// NewFile is the file named name, cleaned, with its kind from its ending.
// fallback is the kind when the ending says nothing (Other), such as a
// picture address with no name: "" keeps Other.
func NewFile(name string, fallback Kind) File {
	n := CleanName(name)
	k := KindOf(n)
	if k == Other && fallback != "" {
		k = fallback
	}
	if n == "" {
		n = "unnamed " + k.Label()
	}
	return File{Name: n, Kind: k}
}

// CleanName is name as it is kept and shown: every line break, control,
// format or other hidden character (plaintext.Hidden) taken out, runs of
// spaces made one, and cut to MaxName characters.
func CleanName(name string) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range name {
		if r == utf8.RuneError {
			continue
		}
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' || r == '\u00a0' {
			space = b.Len() > 0
			continue
		}
		if plaintext.Hidden(r) {
			continue
		}
		if space {
			if n+1 >= MaxName {
				break
			}
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		if n++; n >= MaxName {
			break
		}
	}
	return b.String()
}

// Saved is what Mergepace keeps about one handed-out task: when it was
// last handed out, who wrote its text and its files (at most MaxKept,
// with More the ones past that). A task with no file is kept too, so the
// stats can say how many of the tasks handed out had one.
type Saved struct {
	Task   string
	At     time.Time
	Author Author
	Files  []File
	More   int
}

// Count is how many files the task has in all.
func (s Saved) Count() int { return len(s.Files) + s.More }

// Store keeps the facts (internal/store); a server without a database has
// none.
type Store interface {
	// SaveAttached keeps s for repo, in place of what was kept for its
	// task.
	SaveAttached(ctx context.Context, repo string, s Saved) error
	// Attached is what is kept for task of repo: ok false when nothing.
	Attached(ctx context.Context, repo, task string) (s Saved, ok bool, err error)
	// AttachedSince is repo's tasks handed out at or after since.
	AttachedSince(ctx context.Context, repo string, since time.Time) ([]Saved, error)
}

// Limit is files cut to MaxKept, with how many were left out.
func Limit(files []File) (kept []File, more int) {
	if len(files) <= MaxKept {
		return files, 0
	}
	return files[:MaxKept], len(files) - MaxKept
}

// AgentLine is the line agents are told among the task's text, which is
// outside text: the names and types, at most MaxShown, and that Mergepace
// can't show them yet. "" when there are none.
func AgentLine(files []File, more int) string {
	if len(files) == 0 {
		return ""
	}
	return "Attached files: " + names(files, more, true) + ". Mergepace can't show these yet: ask a person if you need one."
}

// PageNote says, under PageLine, what agents get in step 1.
const PageNote = "Agents are told the names only: Mergepace can't show them the files yet."

// PageLine is the task page's one line: "2 files: login.png, spec.docx".
// "" when there are none.
func PageLine(files []File, more int) string {
	total := len(files) + more
	if total == 0 {
		return ""
	}
	word := "files"
	if total == 1 {
		word = "file"
	}
	return fmt.Sprintf("%d %s: %s", total, word, names(files, more, false))
}

// names lists at most MaxShown files, with their kinds when kinds is set,
// and "and N more" for the rest.
func names(files []File, more int, kinds bool) string {
	shown := files
	if len(shown) > MaxShown {
		more += len(shown) - MaxShown
		shown = shown[:MaxShown]
	}
	parts := make([]string, len(shown))
	for i, f := range shown {
		parts[i] = f.Name
		if kinds {
			parts[i] += " (" + f.Kind.Label() + ")"
		}
	}
	out := strings.Join(parts, ", ")
	if more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}
