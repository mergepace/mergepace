package interrupted

import (
	"fmt"
	"strings"
	"time"
)

// Today's one line for every interrupted task (docs/design/resume/README.md,
// section 3; #1469): why agents stopped, how many tasks have their work
// saved, and when agents start again. It is made from saved facts only (the
// stops and the account holds): no call to another service.

// lineKeep is how long a stop is shown at most: as long as it is kept.
const lineKeep = 7 * 24 * time.Hour

// LineFacts is what Today's line says.
type LineFacts struct {
	// Tasks is how many tasks wait for their continuation.
	Tasks int
	// OutOfCredits: an account the stopped runs signed in as is held for
	// credits (AccountHold), not freed.
	OutOfCredits bool
	// ResetsAt is when the credits come back, as the stop said; zero when
	// no hold names a time still ahead.
	ResetsAt time.Time
}

// FactsOf is the line's facts from repo's saved stops and the holds of the
// accounts they ran as. A stop set aside for a person, or older than a week,
// isn't counted: it isn't waiting for an agent. A hold that was freed is
// ignored, and so is one whose reset time has passed (then only the hourly
// tries are left to say). With several holds the earliest reset ahead counts.
func FactsOf(stops []Stop, holds []AccountHold, now time.Time) LineFacts {
	waiting := Waiting(stops, now)
	f := LineFacts{Tasks: len(waiting)}
	accounts := map[string]bool{}
	for _, s := range waiting {
		if s.Account != "" {
			accounts[strings.ToLower(s.Account)] = true
		}
	}
	for _, h := range holds {
		if h.Freed() || !accounts[strings.ToLower(h.Account)] {
			continue
		}
		f.OutOfCredits = true
		if h.ResetsAt.After(now) && (f.ResetsAt.IsZero() || h.ResetsAt.Before(f.ResetsAt)) {
			f.ResetsAt = h.ResetsAt
		}
	}
	return f
}

// Waiting is the stops whose task waits for an agent, one for each task: not
// one set aside for a person, nor one older than a week.
func Waiting(stops []Stop, now time.Time) []Stop {
	var out []Stop
	seen := map[string]bool{}
	for _, s := range stops {
		key := strings.ToLower(s.Task)
		if seen[key] || s.SetAside() || now.Sub(s.At) >= lineKeep {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

// Accounts is the accounts the stops ran as, lower case, each once: the
// holds to read.
func Accounts(stops []Stop) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range stops {
		a := strings.ToLower(s.Account)
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// Line is the sentence for f, "" when no task is waiting. The reset time is
// written in UTC, as Mergepace's other messages are, and the page shows it
// in the viewer's time zone.
func (f LineFacts) Line(now time.Time) string {
	if f.Tasks <= 0 {
		return ""
	}
	saved := fmt.Sprintf("The work on %d tasks is saved.", f.Tasks)
	if f.Tasks == 1 {
		saved = "The work on 1 task is saved."
	}
	if !f.OutOfCredits {
		return "Agents stopped before they finished. " + saved + " The next agent continues it."
	}
	if f.ResetsAt.IsZero() {
		return "Out of credits. " + saved + " Mergepace tries every hour."
	}
	layout := "Mon Jan 2, 15:04"
	if f.ResetsAt.Sub(now) < 12*time.Hour {
		layout = "15:04"
	}
	return "Out of credits. " + saved + " Agents start again about " + f.ResetsAt.UTC().Format(layout) + " UTC."
}
