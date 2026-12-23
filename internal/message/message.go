// Package message is where every text Mergepace writes for a person is
// made (docs/design/messages, "How it stays this way"). A message is a
// value (state, what, why, next, action, detail), not a string built where
// it is used; one renderer per place turns it into a check, a comment, an
// issue, a pull request, a Needs-you item, a notification or an email.
//
// Words from outside (titles, comments, logs, branch names) go in only
// through Quote, which writes them as code and neutralises "@" and "#".
// The package builds on internal/wording and imports nothing from
// internal/web: pages draw a Message with their own parts.
package message

import (
	"strings"

	"github.com/mergepace/mergepace/internal/wording"
)

// State is the word a message about a pull request, a task or an agent
// starts with. The same state has the same word everywhere.
type State string

// The state words of the design ("State words").
const (
	None         State = ""
	Ready        State = "ready"
	Waiting      State = "waiting"
	NeedsPerson  State = "needs_person"
	Blocked      State = "blocked"
	CantTell     State = "cant_tell"
	WatchingOnly State = "watching_only"
	Merged       State = "merged"
	Closed       State = "closed"
	Fixed        State = "fixed"
)

// Finished reports whether the state ends the story: nothing is left to do,
// so a message in it needs no next step.
func (s State) Finished() bool { return s == Merged || s == Closed || s == Fixed }

// Word is the state as it opens a title: "Waiting:", "Ready to merge".
func (s State) Word() string {
	switch s {
	case Ready:
		return "Ready to merge"
	case Waiting:
		return "Waiting:"
	case NeedsPerson:
		return "Needs a person:"
	case Blocked:
		return "Blocked:"
	case CantTell:
		return "Can't tell:"
	case WatchingOnly:
		return "Watching only:"
	case Merged:
		return "Merged"
	case Closed:
		return "Closed"
	case Fixed:
		return "Fixed"
	}
	return ""
}

// Action is the one thing a person can press: a verb and its object, at
// most 3 words, and where it goes.
type Action struct {
	Label string
	URL   string
}

// Fact is one line of a check's list: ✓ done, ! still to do, ✗ failed.
type Fact struct {
	Mark rune // '✓', '!' or '✗'
	Text string
}

// Message is what Mergepace has to say, before it is put in a place.
type Message struct {
	State State
	// What happened, or what it waits for. The first line of every place:
	// it must make sense alone. No full stop is needed; renderers add one
	// where a sentence needs it.
	What string
	// Why, in one or two short sentences. Empty when What says it.
	Why string
	// Next is what happens next and who does it, or "Nothing to do: …".
	// Every state but Merged, Closed and Fixed has one.
	Next string
	// Action is the one button or link that does Next.
	Action *Action
	// Facts is the list a check shows.
	Facts []Fact
	// Detail is for engineers: files, commits, rule lines, setting keys.
	// It goes under "For engineers" and never holds the first line's news.
	Detail []string
	// Links are the quiet links under the text: "Why it waits".
	Links []Action
}

// Quote writes text that came from outside (a title, a comment, a log, a
// branch name) as a code span that can't notify anyone or link an issue: it
// is cut to n characters, its line breaks and backticks become spaces and
// quotes, and a zero-width mark follows each "@" and "#".
func Quote(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = wording.Shorten(s, n)
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "@", "@\u200b")
	s = strings.ReplaceAll(s, "#", "#\u200b")
	if s == "" {
		return "(nothing)"
	}
	return "`" + s + "`"
}

// Title is the check's, Needs-you item's or issue's first line: the state
// word and the reason, "Blocked: tests failed". A state with no reason is
// just its word.
func (m Message) Title() string {
	w := m.State.Word()
	switch {
	case w == "":
		return m.What
	case m.What == "":
		return w
	case strings.HasSuffix(w, ":"):
		return w + " " + m.What
	}
	return w + ": " + m.What
}

// sentence ends s with a full stop unless it already ends a sentence.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "?") || strings.HasSuffix(s, ":") || strings.HasSuffix(s, "`") {
		return s
	}
	return s + "."
}

// next is the "**Next:**" paragraph, or "" when the message has none.
func (m Message) next() string {
	if m.Next == "" {
		return ""
	}
	return "**Next:** " + sentence(m.Next)
}
