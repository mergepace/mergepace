// Package yoursettings says what the Settings page's rows say
// (docs/design/lean, "Pages"): the choice in force in a word or two, and the
// line under the row's name. What is read, and who may see it, is the page's.
package yoursettings

import (
	"fmt"
	"strconv"
	"strings"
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

// SetupLeft is the one count of a repository's Setup: Settings' row, the
// panel's title and line, Today and Agents all say these numbers.
type SetupLeft struct {
	// Need is how many needed steps there are, NeedDone how many are done and
	// Reading how many Mergepace is still reading: neither done nor left.
	Need, NeedDone, Reading int
	// Optional is how many optional steps are left, and Checks how many of the
	// other checks have a problem.
	Optional, Checks int
	// Blocked is how many steps the code host's plan doesn't allow: nobody can
	// do them here, so no other number has them.
	Blocked int
}

// Steps is how many needed steps a person can do now.
func (c SetupLeft) Steps() int { return max(c.Need-c.NeedDone-c.Reading, 0) }

// Req is what needs a person: the needed steps and the checks with a problem.
func (c SetupLeft) Req() int { return c.Steps() + c.Checks }

// Left is Req with the optional steps.
func (c SetupLeft) Left() int { return c.Req() + c.Optional }

// Done says every needed step is done; false before the first check.
func (c SetupLeft) Done() bool { return c.Need > 0 && c.NeedDone >= c.Need }

// Line is the count in one line: "5 of 6 needed steps done · 1 optional left".
func (c SetupLeft) Line() string {
	line := fmt.Sprintf("%d of %s done", c.NeedDone, wording.Count(c.Need, "needed step", "needed steps"))
	if c.Reading > 0 {
		line += fmt.Sprintf(" · %d still being read", c.Reading)
	}
	if c.Optional > 0 {
		line += fmt.Sprintf(" · %d optional left", c.Optional)
	}
	if c.Blocked > 0 {
		line += fmt.Sprintf(" · %d blocked by your plan", c.Blocked)
	}
	return line
}

// Setup is how far a repository's setup is, from its one count; known is
// false until that was read once.
func Setup(known bool, c SetupLeft) Say {
	if !known || c.Need == 0 {
		return Say{Value: "Checking", Line: "Mergepace is checking what is left."}
	}
	out, line := Say{Value: "Done", Tone: ui.ToneOK}, []string(nil)
	add := func(n int, one, many string) {
		if n > 0 {
			line = append(line, wording.Count(n, one, many))
		}
	}
	switch {
	case c.Req() > 0:
		out = Say{Value: strconv.Itoa(c.Req()) + " left", Tone: ui.ToneWarn}
	case !c.Done():
		out = Say{Value: "Checking"}
	}
	if c.Done() {
		line = append(line, "Every needed step is done.")
	}
	add(c.Steps(), "needed step is left.", "needed steps are left.")
	add(c.Reading, "step is still being read.", "steps are still being read.")
	add(c.Checks, "other check needs you.", "other checks need you.")
	add(c.Optional, "optional step is left.", "optional steps are left.")
	add(c.Blocked, "step is blocked by your plan.", "steps are blocked by your plan.")
	out.Line = strings.Join(line, " ")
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
