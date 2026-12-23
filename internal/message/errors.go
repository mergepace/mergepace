package message

import "strings"

// The shared error sentences of the design ("Error"): what didn't work,
// what state things are in, what to do. Every error on a page, in the API
// and in the terminal is one of these, so the same error reads the same
// everywhere. They name the thing, never the machinery, and never hold a
// secret or another service's raw answer.

// TryAgain is how long a person waits before trying again.
const TryAgain = "Try again in 1 minute."

// CouldntSave is for a save that failed.
func CouldntSave(what string) Message {
	return Message{What: "Couldn't save " + what + ".", Why: "Nothing changed.", Next: TryAgain}
}

// CouldntRead is for a read that failed.
func CouldntRead(what string) Message {
	return Message{What: "Couldn't read " + what + ".", Next: "Reload the page in 1 minute."}
}

// CouldntReach is for a host that didn't answer; state says what is true
// meanwhile ("Your changes are kept").
func CouldntReach(host, state string) Message {
	return Message{What: "Couldn't reach " + host + ".", Why: state, Next: TryAgain}
}

// NotAllowed is for someone who lacks the right: who can, and what.
func NotAllowed(who, doIt string) Message {
	return Message{What: "Only " + who + " can " + doIt + ".", Next: "Ask one of them."}
}

// NotSetUp is for a feature that is off: what is missing, who turns it on
// and where.
func NotSetUp(feature, missing, who, place string) Message {
	return Message{What: feature + " is off: " + missing + ".", Next: who + " turns it on in " + place + "."}
}

// WrongInput is for a value that can't be used: the rule as an instruction,
// "Pick a number from 1 to 50."
func WrongInput(rule string) Message {
	return Message{Next: rule}
}

// Changed is for a thing that changed since the page was opened.
func Changed(thing string) Message {
	return Message{What: thing + " has changed since you opened this page.", Next: "Reload to see it as it is."}
}

// Bug is for something that broke in Mergepace; report is where to tell us.
func Bug(report string) Message {
	return Message{What: "Something broke in Mergepace.", Why: "Nothing changed.",
		Next: "Report it.", Action: &Action{Label: "Report it", URL: report}}
}

// Text is the error as one line a page, the API or the terminal shows: the
// what, the state and the next step, in that order.
func (m Message) Text() string {
	parts := make([]string, 0, 3)
	for _, p := range []string{m.What, m.Why, m.Next} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, sentence(p))
		}
	}
	return strings.Join(parts, " ")
}
