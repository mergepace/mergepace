package message

import (
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/wording"
)

// Rendered is a message put in one place: a title (when the place has one)
// and a body.
type Rendered struct {
	Title string
	Body  string
}

// Place is where a message appears.
type Place string

// The places of the design ("Formats").
const (
	PlaceCheck        Place = "check"
	PlaceComment      Place = "comment"
	PlaceIssue        Place = "issue"
	PlacePullRequest  Place = "pull request"
	PlaceNeedsYou     Place = "needs you"
	PlaceNotification Place = "notification"
	PlaceEmail        Place = "email"
	PlaceError        Place = "error"
)

// Places lists every place, in the order the gallery shows them.
var Places = []Place{PlaceCheck, PlaceComment, PlaceIssue, PlacePullRequest, PlaceNeedsYou, PlaceNotification, PlaceEmail, PlaceError}

// Render puts m in place p. Email needs why they get it: see Email.
func Render(p Place, m Message) Rendered {
	switch p {
	case PlaceCheck:
		return Check(m)
	case PlaceComment:
		return Comment(m)
	case PlaceIssue:
		return Issue(m)
	case PlacePullRequest:
		return PullRequest(m)
	case PlaceNeedsYou:
		return NeedsYou(m)
	case PlaceNotification:
		return Notification(m)
	case PlaceError:
		return Rendered{Body: m.Text()}
	case PlaceEmail:
		return Email(m, "You get this because alerts for this repository are sent to this address.")
	}
	return Rendered{}
}

func fold(detail []string) string {
	if len(detail) == 0 {
		return ""
	}
	return "<details><summary>For engineers</summary>\n\n" + strings.Join(detail, "\n") + "\n\n</details>"
}

func links(ls []Action) string {
	parts := make([]string, 0, len(ls))
	for _, l := range ls {
		parts = append(parts, "["+l.Label+"]("+l.URL+")")
	}
	return strings.Join(parts, " · ")
}

func join(blocks ...string) string {
	out := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b != "" {
			out = append(out, b)
		}
	}
	return strings.Join(out, "\n\n")
}

// Check is the text of a check on a pull request: the title is the state
// word and the reason; the text is why, Next, the facts, the fold and the
// links (design, "Check on a pull request").
func Check(m Message) Rendered {
	var facts []string
	for _, f := range m.Facts {
		facts = append(facts, "- "+string(f.Mark)+" "+f.Text)
	}
	return Rendered{Title: m.Title(), Body: join(sentence(m.Why), m.next(), strings.Join(facts, "\n"), fold(m.Detail), links(m.Links))}
}

// sub is the small last line of a comment, an issue or a pull request: why
// it was posted and how to stop it.
func sub(who string, ls []Action) string {
	line := who
	if l := links(ls); l != "" {
		line += " · " + l
	}
	return "<sub>" + line + "</sub>"
}

// Comment is a comment by Mergepace: bold what happened, why, Next, then
// the small line (design, "Comment by Mergepace").
func Comment(m Message) Rendered {
	return Rendered{Body: join(strings.TrimSpace("**"+sentence(m.What)+"** "+sentence(m.Why)), m.next(), fold(m.Detail), sub("Posted by Mergepace", m.Links))}
}

// Issue is an issue Mergepace opens: kind and name as the title; what was
// seen, the proof, what to do, then the small line.
func Issue(m Message) Rendered {
	return Rendered{Title: m.Title(), Body: join(sentence(m.Why), m.next(), fold(m.Detail), sub("Opened by Mergepace", m.Links))}
}

// PullRequest is a pull request Mergepace opens: the title says what
// merging it does; the body says what changes, why, and Next.
func PullRequest(m Message) Rendered {
	return Rendered{Title: m.What, Body: join(sentence(m.Why), m.next(), fold(m.Detail))}
}

// NeedsYou is an item in the Needs-you list: the problem as the title, no
// state word (the list already says it needs you), and one line of why.
func NeedsYou(m Message) Rendered {
	return Rendered{Title: m.What, Body: m.Why}
}

// maxNotification is the longest a notification may be, repository name
// included.
const maxNotification = 90

// Notification is one sentence with the repository's name, no title. It is
// What and Why when they fit, What alone when they don't.
func Notification(m Message) Rendered {
	s := sentence(m.What)
	if both := s + " " + sentence(m.Why); m.Why != "" && len([]rune(both)) <= maxNotification {
		s = both
	}
	return Rendered{Body: s}
}

// Email is a plain-text email: a subject that is the problem itself, the
// same What, Why and Next, one link on its own line, and a last line that
// says why the reader gets it (reason) and how to stop it.
func Email(m Message, reason string) Rendered {
	what := strings.TrimSuffix(strings.TrimSpace(m.What), ".")
	subject := "Mergepace: " + lowerFirst(what)
	lines := []string{strings.TrimSpace(sentence(m.What) + " " + sentence(m.Why))}
	if n := m.next(); n != "" {
		lines = append(lines, strings.ReplaceAll(n, "**", ""))
	}
	body := strings.TrimSpace(strings.Join(lines, "\n"))
	if m.Action != nil {
		body += "\n\n" + m.Action.Label + ": " + m.Action.URL
	}
	body += "\n\n" + reason
	return Rendered{Title: wording.Clip(subject, 200), Body: body}
}

// lowerFirst makes a sentence's first letter lower case so it reads after
// "Mergepace: ", unless the word is a name ("a product name", "CI").
func lowerFirst(s string) string {
	r := []rune(s)
	if len(r) > 1 && unicode.IsUpper(r[0]) && unicode.IsLower(r[1]) {
		r[0] = unicode.ToLower(r[0])
	}
	return string(r)
}
