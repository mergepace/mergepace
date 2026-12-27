// Package yoursettings says what the Settings page's rows say
// (docs/design/lean, "Pages"): the choice in force in a word or two, and the
// line under the row's name. What is read, and who may see it, is the page's.
package yoursettings

import (
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Say is what a row says: its value, the line under its name ("" keeps the
// feature's own), and its tone (ui.Row).
type Say struct{ Value, Line, Tone string }

// Put writes s in row.
func (s Say) Put(row *ui.Row) {
	row.Value, row.Tone = s.Value, s.Tone
	if s.Line != "" {
		row.Line = s.Line
	}
}

// Email is what reaches a person by email. off: this server sends none.
func Email(c emailchoice.Saved, off bool) Say {
	switch {
	case off:
		return Say{Value: "No email", Line: "This server sends no email. What needs you waits on Needs you."}
	case c.Pending != "" && c.Address == "" && c.Choice != emailchoice.Nothing:
		return Say{Value: "Confirm it", Line: "Open the link sent to your address, or no email comes.", Tone: ui.ToneWarn}
	case c.Choice == emailchoice.Digest:
		return Say{Value: "Once a day", Line: "One email a day.", Tone: ui.ToneOK}
	case c.Choice == emailchoice.Nothing:
		return Say{Value: "Never", Line: "No email. It waits on Needs you."}
	}
	return Say{Value: "Right away", Line: "An email when something needs you.", Tone: ui.ToneOK}
}

// SignedIn is where a person is signed in: places browsers and apps, -1 when
// that isn't known.
func SignedIn(who string, places int) Say {
	out := Say{}
	if who != "" {
		out.Line = "Signed in as " + who + "."
	}
	if places >= 0 {
		out.Value, out.Tone = wording.Count(places, "place", "places"), ui.ToneOK
	}
	return out
}

// Setup is how far a repository's setup is: done says no needed step is
// left, todo how many steps are left in all and need how many of them are
// needed. known is false until it was read once.
func Setup(known, done bool, todo, need int, putOff bool) Say {
	out := Say{}
	switch {
	case !known:
		return Say{Value: "Checking", Line: "Mergepace is checking what is left."}
	case done && need <= 0:
		out = Say{Value: "Done", Line: "Every needed step is done.", Tone: ui.ToneOK}
	default:
		n := max(need, 1)
		out = Say{Value: strconv.Itoa(n) + " left", Line: wording.Count(n, "step is left.", "steps are left."), Tone: ui.ToneWarn}
	}
	if more := todo - max(need, 0); more > 0 {
		out.Line += " " + wording.Count(more, "optional step is left.", "optional steps are left.")
	}
	if putOff {
		out.Line += " One is put off."
	}
	return out
}

// Changed is how many of the newest changes were made in the week before
// now. all says there may be more than those.
func Changed(at []time.Time, now time.Time, all bool) Say {
	n := 0
	for _, t := range at {
		if now.Sub(t) < 7*24*time.Hour {
			n++
		}
	}
	switch {
	case len(at) == 0:
		return Say{Value: "None yet"}
	case n == 0:
		return Say{Value: "None this week"}
	case n == len(at) && !all:
		return Say{Value: strconv.Itoa(n) + " or more this week"}
	}
	return Say{Value: strconv.Itoa(n) + " this week"}
}
