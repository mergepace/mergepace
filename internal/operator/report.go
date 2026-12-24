package operator

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Reports (docs/design/operator/README.md, "Report a problem", "What is
// kept"; #860). A report is a case with source Report: who sent it, what
// they agreed to send, and the messages in order. Its text is outside
// text: it is data, never instructions, and never goes in the server's
// log, so nothing here puts it in an error.

// Limits of a report.
const (
	// TextMax is the most characters of what happened, what was
	// expected, or one message.
	TextMax = 4000
	// ReportsADay is the most reports one person sends in a day.
	ReportsADay = 5
	// MessagesADay is the most messages one person sends on one report
	// in a day.
	MessagesADay = 20
	// SendDay is the day those limits count over: the last 24 hours.
	SendDay = 24 * time.Hour
	// NamesMax is the most names (repository, pull requests, checks) a
	// report sends from its page.
	NamesMax = 100
	// SolvedWhy is why a report closes when its sender says it's solved.
	SolvedWhy = "It's solved"
)

// ReportFacts is who sent a report and what Mergepace added to it. (The
// name Report is the case Source.)
type ReportFacts struct {
	// PersonID and Login are the sender's code host user ID and login.
	PersonID int64
	Login    string
	// Owner is the workspace the page was about, in lower case, or ""
	// for a page of no workspace.
	Owner string
	// Route is the page's route pattern (never its address, which can
	// hold names); Version the server's version.
	Route   string
	Version string
	// Names are the names on the page the sender agreed to send (the box
	// they ticked); none when they didn't.
	Names []string
}

// Turn is whose turn it is on a report.
type Turn string

const (
	// OursTurn: the sender wrote last; the team answers next.
	OursTurn Turn = "ours"
	// TheirsTurn: the team wrote last; the sender answers next.
	TheirsTurn Turn = "theirs"
)

// TurnAfter is whose turn it is after the last message: the team's
// (OursTurn) after one from the sender, or when there is none yet (the
// report itself is theirs), the sender's after one from the team.
func TurnAfter(lastFromTeam bool) Turn {
	if lastFromTeam {
		return TheirsTurn
	}
	return OursTurn
}

// Refusals of a report's text. They never quote it.
var (
	ErrNoHappened  = errors.New("say what happened, then send it again")
	ErrNoExpected  = errors.New("say what you expected to happen, then send it again")
	ErrNoMessage   = errors.New("write your message, then send it again")
	ErrTooLong     = fmt.Errorf("that is longer than %d characters: shorten it, then send it again", TextMax)
	ErrNotUTF8Text = errors.New("that text has characters Mergepace can't read: type it again, then send it")
)

// CheckReport checks what happened and what was expected: each 1 to
// TextMax characters, not counting spaces around it.
func CheckReport(happened, expected string) error {
	if err := checkText(happened, ErrNoHappened); err != nil {
		return err
	}
	return checkText(expected, ErrNoExpected)
}

// CheckMessage checks one message on a report: 1 to TextMax characters,
// not counting spaces around it.
func CheckMessage(text string) error { return checkText(text, ErrNoMessage) }

func checkText(s string, empty error) error {
	if !utf8.ValidString(s) {
		return ErrNotUTF8Text
	}
	s = strings.TrimSpace(s)
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return empty
	case n > TextMax:
		return ErrTooLong
	}
	return nil
}

// TooMany refuses a report or a message past its day's limit, saying when
// the person can send again.
type TooMany struct {
	// Message: a message on a report; else a report.
	Message bool
	// Again is when they can send again.
	Again time.Time
}

func (e *TooMany) Error() string {
	what := fmt.Sprintf("You sent %d reports in the last day", ReportsADay)
	if e.Message {
		what = fmt.Sprintf("You sent %d messages on this report in the last day", MessagesADay)
	}
	return fmt.Sprintf("%s, the most for a day. You can send again at %s.", what, e.Again.UTC().Format("15:04 UTC on 2 January"))
}

// SendAgain reports when one more can be sent, given the times of the
// ones sent before (in any order) and max a day: now when fewer than max
// were sent in the SendDay before now, else when the oldest of the last
// max leaves that day. ok is true when now is that time.
func SendAgain(sent []time.Time, max int, now time.Time) (again time.Time, ok bool) {
	var recent []time.Time
	from := now.Add(-SendDay)
	for _, t := range sent {
		if t.After(from) {
			recent = append(recent, t)
		}
	}
	if len(recent) < max {
		return now, true
	}
	// The (len-max+1)th oldest must leave the day for one more to fit.
	slices.SortFunc(recent, time.Time.Compare)
	return recent[len(recent)-max].Add(SendDay), false
}
