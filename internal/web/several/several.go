// Package several works out Set up several on a workspace's Home: what can be
// turned on in many repositories at once, which of them to tick, and what one
// press did in each. It takes facts as arguments, reads nothing and knows no
// server: internal/web reads the facts and does what each repository's own
// Setup button does.
package several

import (
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Thing is one thing to turn on.
type Thing string

// The things: each is a button on a repository's own Setup.
const (
	SavedWork   Thing = "save"
	TokenCounts Thing = "tokens"
)

// The fields of its forms.
const (
	FieldThing = "what"
	FieldPick  = "pick" // the boxes of pick-rows
	FieldOne   = "repo" // one repository's own press
	// FieldListed is the thing the ticked list was read for.
	FieldListed = "listed"
)

// Most is the most repositories of one press: each is a pull request with a
// few writes on the code host, which slows down who writes too fast. Listed is
// the most the list reads.
const (
	Most   = 20
	Listed = 100
)

// Pick is the thing v names, out of those offered: the first of them when v
// names none. ok is false when nothing is offered.
func Pick(v string, offered []Thing) (Thing, bool) {
	if i := slices.Index(offered, Thing(v)); i >= 0 {
		return offered[i], true
	}
	if len(offered) == 0 {
		return "", false
	}
	return offered[0], true
}

// Ask is the question what to turn on, with on picked; none with one thing.
func Ask(on Thing, offered []Thing) *ui.Choices {
	c := &ui.Choices{Name: FieldThing, Label: "What do you want to turn on?"}
	for _, t := range offered {
		x := ui.Choice{Value: string(t), Title: "Saved work", Line: "Agents' unfinished edits are kept about every 5 minutes, so a run that stops early loses little.", On: t == on}
		if t == TokenCounts {
			x.Title, x.Line = "Token counts", "Each run reports how many tokens it used."
		}
		c.Items = append(c.Items, x)
	}
	return c
}

// Repo is what is known about one repository for a thing.
type Repo struct {
	Name string
	// May: the person may change it. Can: the thing can be turned on there.
	May, Can bool
	// On: it is on already. Half: the setting is on and the script isn't
	// there yet. PR is its open pull request, 0 when none is known.
	On, Half bool
	PR       int
	// Private: only people with access can read it. What isn't known counts
	// as public.
	Private bool
}

// List is the repositories to tick.
type List struct {
	// Of is the thing it was read for.
	Of   Thing
	Rows []ui.PickRow
	// Left says which ones aren't listed, and why; "" when all are.
	Left string
	// Say is what the list says about itself: that it is being read, that
	// nothing is left, or what happens after the press.
	Say string
	// From is where the list is read from, Wait that it asks for itself now,
	// and Plain its page for a browser without script.
	From, Plain string
	Wait        bool
	// None: there is nothing to tick, so no button either.
	None bool
}

// Rows are repos to tick for t: first those left to do, then those that need
// nothing. A public repository isn't ticked in advance for saved work, where
// anyone could then read unfinished edits. No more are ticked than one press
// takes.
func Rows(t Thing, repos []Repo, all int) List {
	l := List{Of: t}
	var have []ui.PickRow
	hidden, ticked := max(all-len(repos), 0), 0
	for _, r := range repos {
		if !r.May || !r.Can {
			hidden++
			continue
		}
		row := ui.PickRow{Value: r.Name, Title: r.Name}
		switch {
		case r.On:
			row.Have = "On already"
		case r.PR > 0:
			row.Have = "Pull request #" + strconv.Itoa(r.PR) + " waits for a merge"
		default:
			row.On = (t != SavedWork || r.Private) && ticked < Most
			if t == SavedWork && !r.Private {
				row.Line = "Public, so anyone can read unfinished edits there."
			}
			if r.Half {
				row.On, row.Line = false, strings.TrimSpace("Saving is on, but its pull request isn't merged yet. "+row.Line)
			}
		}
		if row.On {
			ticked++
		}
		if row.Have != "" {
			have = append(have, row)
		} else {
			l.Rows = append(l.Rows, row)
		}
	}
	l.None = len(l.Rows) == 0
	switch {
	case !l.None:
		l.Say = "Each one gets a pull request of its own. It starts there once somebody merges it."
	case len(have) > 0:
		l.Say = "Nothing is left to turn on here."
	default:
		l.Say = "There is no repository here that you can turn this on for."
	}
	l.Rows = append(l.Rows, have...)
	if hidden > 0 {
		l.Left = wording.Count(hidden, "repository isn't", "repositories aren't") + " listed: you aren't an admin there, or it can't be turned on there yet."
	}
	return l
}

// Start is what a press begins with: the picked repositories that are in the
// workspace, each once and in its own spelling, at most Most of them. left is
// how many more were picked.
func Start(picked, here []string) (start []string, left int) {
	for _, p := range picked {
		i := slices.IndexFunc(here, func(h string) bool { return strings.EqualFold(h, p) })
		if i >= 0 && !slices.Contains(start, here[i]) {
			start = append(start, here[i])
		}
	}
	if len(start) > Most {
		start, left = start[:Most], len(start)-Most
	}
	return start, left
}

// LeftOver says what a press left for the next one.
func LeftOver(left int) string {
	if left == 0 {
		return ""
	}
	return "These are the first " + strconv.Itoa(Most) + ". Go back for the other " + strconv.Itoa(left) + "."
}

// Did is what a press did in one repository.
type Did struct {
	Repo string
	// Number and URL are its pull request; Updated: it was open already.
	// Same: everything was there, so there is none.
	Number        int
	URL           string
	Updated, Same bool
	// Why says why nothing opened; Setup is the repository's own Setup.
	Why, Setup string
}

// Row is d's line.
func (d Did) Row() ui.Row {
	row := ui.Row{Title: d.Repo}
	n := "pull request #" + strconv.Itoa(d.Number)
	switch {
	case d.Why != "":
		// The copy steps are on Setup, not under this line.
		row.Line = strings.ReplaceAll(d.Why, "by hand below", "by hand on its Setup")
		row.Value, row.Tone = "Not done", ui.ToneWarn
		row.Action = &ui.Action{Label: "Setup", Aria: "Setup of " + d.Repo, Href: d.Setup}
		return row
	case d.Same:
		row.Line, row.Value, row.Tone = "Everything was there already.", "On", ui.ToneOK
		return row
	case d.Updated:
		row.Line = "Its " + n + " was open already. Merge it to start."
	default:
		row.Line = "Opened " + n + ". Merge it to start."
	}
	row.Action = &ui.Action{Label: "Open it ↗", Aria: "Open " + n + " of " + d.Repo, Href: d.URL}
	return row
}
