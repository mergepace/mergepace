// Package workerstate is what a waiting worker says of its agent, and what
// the pages say of that. `mergepace work` sends it with each wait
// (GET /api/v1/work/wait); the server gives a wait whose agent isn't ready
// nothing, and the Agents page says why and what comes next.
package workerstate

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/launcher"
)

// The states of a worker's agent (?agent_state=); "" is ready.
const (
	// NotInstalled and NotSignedIn: its own checks say so (#1071).
	NotInstalled = "not_installed"
	NotSignedIn  = "not_signed_in"
	// Trying: the worker runs it once for real before it takes work.
	Trying = "trying"
	// Failed: that try failed, or its last run ended as soon as it
	// started. Why and Next say more.
	Failed = "failed"
	// TurnedOff is never sent: the server gives it to a wait whose agent is
	// turned off there.
	TurnedOff = "turned_off"
)

// Read is a wait's ?agent_state= value: "" (ready) only when none is given;
// a value Mergepace doesn't know, TurnedOff included, counts as not signed
// in (fail closed: the wait gets nothing).
func Read(v string) string {
	switch v = strings.TrimSpace(v); v {
	case "", NotInstalled, Trying, Failed:
		return v
	}
	return NotSignedIn
}

const (
	// WhyHeader carries the agent's own last words with a wait. A header,
	// not the address: addresses are kept in logs.
	WhyHeader = "Mergepace-Agent-Why"
	// NextParam is in how many seconds a failed agent is tried again, and
	// MachineParam the computer's name.
	NextParam    = "agent_next"
	MachineParam = "machine"
	// nextMax bounds NextParam: the longest a worker waits itself is two hours.
	nextMax = 3 * time.Hour
	// machineMax is the longest computer name kept, in characters.
	machineMax = 40
)

// Why is s, the agent's last words, as the header's value.
func Why(s string) string { return url.QueryEscape(launcher.LastWords(s)) }

// ReadWhy is the words in a header's value, cleaned again: outside text, to
// show and never to follow. "" when it can't be read.
func ReadWhy(v string) string {
	s, err := url.QueryUnescape(v)
	if err != nil || len(v) > 4<<10 {
		return ""
	}
	return launcher.LastWords(s)
}

// ReadNext is when a failed agent is tried again; zero when it isn't said.
func ReadNext(v string, now time.Time) time.Time {
	secs, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || secs <= 0 || time.Duration(secs) > nextMax/time.Second {
		return time.Time{}
	}
	return now.Add(time.Duration(secs) * time.Second)
}

// Machine is a computer's name as shown: letters, digits, spaces and
// - _ . only.
func Machine(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" -_.", r) {
			return r
		}
		return -1
	}, v)
	v = strings.TrimSpace(v)
	if r := []rune(v); len(r) > machineMax {
		v = strings.TrimSpace(string(r[:machineMax]))
	}
	return v
}

// Agent is a worker's agent as the pages name it.
type Agent struct {
	// Title is the agent's name ("" when Mergepace doesn't know it) and
	// Machine its computer's ("" when the worker didn't say).
	Title, Machine string
	// State is one of the above, Why its last words and Next when it is
	// tried again (Failed).
	State, Why string
	Next       time.Time
}

// Name is "<agent> on <computer>", as far as both are known.
func (a Agent) Name() string {
	switch {
	case a.Title != "" && a.Machine != "":
		return a.Title + " on " + a.Machine
	case a.Title != "":
		return a.Title + " on a computer"
	case a.Machine != "":
		return "The worker on " + a.Machine
	}
	return ""
}

func (a Agent) title() string {
	if a.Title == "" {
		return "the agent"
	}
	return a.Title
}

// Line says why a's agent gets no work and what to do; "" when it is ready.
// A failed one is tried again at Next, which the page writes after it.
func (a Agent) Line() string {
	switch a.State {
	case "":
		return ""
	case NotInstalled:
		return "Agent not installed: it gets no work until it is."
	case Trying:
		return "Mergepace is trying " + a.title() + " there once, with one short question, on the account it is signed in with. It gets work once that is answered."
	case Failed:
		line := "It can't work yet: " + a.title() + " stopped without doing anything."
		if a.Why != "" {
			line += fmt.Sprintf(" It said: “%s”", a.Why)
			if !strings.ContainsAny(a.Why[len(a.Why)-1:], ".!?") {
				line += "."
			}
		}
		return line + " Fix that on the computer."
	}
	return "Agent not signed in: it gets no work until it is."
}
