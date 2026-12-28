// Package knowledge works out what the Knowledge page and its side panels
// show, from saved facts: the house rules as one list, the documents and
// skills agents read, the decisions, and what Mergepace knows about the code
// (docs/design/lean/README.md, "Pages"). It holds no HTML and no server:
// internal/web reads the facts (knowledgepage.go), and today's handlers save.
//
// The house rules are one list on screen only. A rule agents are told, a rule
// that is checked and a line of the pull request checklist each keep their own
// saved form, limits and history, and each panel posts to its own handler.
package knowledge

import (
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Facts are what the page shows, as saved.
type Facts struct {
	// Rules are the house rules in the order agents get them: from the
	// levels above, then the repository's own.
	Rules []Rule
	// Basics are the server's own rules, Starter when they are the ones
	// Mergepace comes with.
	Basics  []agentrules.Block
	Starter bool
	// Lines are the lines of the pull request checklist, as they are in
	// force; none while they can't be read.
	Lines []Line
	// Suggested is how many edits of the AI helper wait for an admin.
	Suggested int
	// Note says why the rules can't be read or changed just now, or who
	// locked them.
	Note string
	// AddAbove: the page has the box that adds something.
	AddAbove bool
	Docs     DocFacts
	Dec      DecisionFacts
	Code     CodeFacts
	Files    FileFacts
}

// Line is one line of the pull request checklist.
type Line struct {
	Title, Text string
	On          bool
}

// Lines are the checklist's three lines with which are on. Without
// noteFiles no file counts as a change note, so that line says nothing yet.
func Lines(tests, docs, note, noteFiles bool) []Line {
	return []Line{{"Tests with a change", "Says so when code changes and no test does.", tests},
		{"Docs with a change", "Says so when code changes and no document does.", docs},
		{"A change note", "Says so when code changes and there is no note for people.", note && noteFiles}}
}

// DocFacts are the documents and skills. Unread: their last read failed.
// Hidden: some are there that the person may not see.
type DocFacts struct {
	Total, Waiting, Unread, Hidden int
}

// DecisionFacts are the decisions. Problem: they can't be read.
type DecisionFacts struct {
	Standing, Waiting int
	More              bool
	Problem           string
}

// CodeFacts are what Mergepace worked out about the code: the text agents
// get, and whether they get it.
type CodeFacts struct {
	On   bool
	Text string
}

// FileFacts are the files a repository should have. Known is false until
// they were checked.
type FileFacts struct {
	Known, Unread   bool
	Missing, Looked int
}

// The values a row says.
const (
	Told       = "Told"
	OnlyReport = "Only reports"
)

// Sections are the page's sections in the feature list's order, each a card
// of rows that open a panel.
func Sections(f Facts, names featurelist.Names, at panels.Page) []ui.Features {
	var out []ui.Features
	for _, s := range featurelist.Sections(featurelist.Knowledge) {
		c := ui.Features{ID: SectionID(s.Name), Title: s.Name}
		if s.Name == HouseRules {
			c.Line = f.Note
			c.Rows = f.houseRules(at)
		}
		for _, x := range s.Features {
			x = x.For(names)
			row := ui.Row{ID: "feature-" + x.ID, Title: x.Name, Line: x.Line, Href: at.Open(x.ID), Panel: at.Panel(x.ID)}
			switch x.ID {
			case "r2":
				if len(f.Lines) == 0 || f.anyLine() {
					continue // each line that is on has a row of its own
				}
				row.Value = "Off"
			case "r3":
				if len(f.Basics) == 0 {
					continue
				}
				row.Title, row.Line, row.Value = f.basicsTitle(), f.basicsLine(x.Line), "Always on"
			case "addrule":
				if f.AddAbove {
					continue // the box on top adds one ("What should agents know?")
				}
				row.Value, row.Tone = "Add", ui.ToneOK
			case "docs2":
				row.Value, row.Tone = f.Docs.value()
			case "dec":
				row.Value, row.Tone = f.Dec.value()
			case "code":
				if line := f.Code.line(); line != "" {
					row.Line = line
				}
				row.Value, row.Tone = f.Code.value()
			case "files":
				row.Value, row.Tone = f.Files.value()
			}
			c.Rows = append(c.Rows, row)
		}
		out = append(out, c)
	}
	return out
}

// HouseRules is the section that holds the rules.
const HouseRules = "House rules"

// SectionID is a section's place on the page.
func SectionID(name string) string {
	return "section-" + strings.ReplaceAll(strings.ToLower(name), " ", "-")
}

func (f Facts) anyLine() bool {
	for _, l := range f.Lines {
		if l.On {
			return true
		}
	}
	return false
}

// houseRules are the rows of the rules themselves: told and checked ones,
// the checklist's lines, and the AI helper's edits while some wait.
func (f Facts) houseRules(at panels.Page) []ui.Row {
	var out []ui.Row
	if f.Suggested > 0 {
		out = append(out, ui.Row{ID: "feature-" + SuggestedID, Title: "Suggested edits", Line: "From how this repository's runs went. Nothing changes until an admin applies one.",
			Value: strconv.Itoa(f.Suggested) + " waiting", Tone: ui.ToneWarn, Href: at.Open(SuggestedID), Panel: at.Panel(SuggestedID)})
	}
	for _, r := range f.Rules {
		row := ui.Row{ID: "feature-" + r.ID, Title: r.Title, Line: r.Line(), Href: at.Open(r.ID), Panel: at.Panel(r.ID)}
		row.Value, row.Tone = r.Value()
		out = append(out, row)
	}
	for i, l := range f.Lines {
		if l.On {
			out = append(out, ui.Row{ID: "feature-r2-" + strconv.Itoa(i), Title: l.Title, Line: "Checked by Mergepace. " + l.Text, Value: OnlyReport,
				Href: at.Open("r2"), Panel: at.Panel("r2")})
		}
	}
	return out
}

func (f Facts) basicsTitle() string {
	if f.Starter {
		return wording.Count(len(f.Basics), "basic", "basics")
	}
	return wording.Count(len(f.Basics), "rule from this server", "rules from this server")
}

// basicsLine names the first of the server's own rules; line says the
// starter ones in plain words.
func (f Facts) basicsLine(line string) string {
	if f.Starter {
		return line
	}
	var first []string
	for _, b := range f.Basics[:min(2, len(f.Basics))] {
		first = append(first, wording.Shorten(b.Title, 40))
	}
	return wording.AndMore(first, len(f.Basics)-len(first)) + "."
}

func (d DocFacts) value() (string, string) {
	switch {
	case d.Unread > 0:
		return strconv.Itoa(d.Unread) + " can't be read", ui.ToneWarn
	case d.Waiting > 0:
		return wording.Count(d.Waiting, "new version", "new versions"), ui.ToneWarn
	case d.Total > 0:
		return strconv.Itoa(d.Total), ""
	case d.Hidden > 0:
		return "Not shown", ""
	}
	return "None", ""
}

func (d DecisionFacts) value() (string, string) {
	switch {
	case d.Problem != "":
		return "Can't be read", ui.ToneWarn
	case d.Waiting > 0:
		return strconv.Itoa(d.Waiting) + " to confirm", ui.ToneWarn
	case d.Standing == 0:
		return "None", ""
	case d.More:
		return strconv.Itoa(d.Standing) + " or more", ""
	}
	return strconv.Itoa(d.Standing), ""
}

func (c CodeFacts) value() (string, string) {
	switch {
	case !c.On:
		return "Not sent", ""
	case c.Text == "":
		return "Nothing yet", ""
	}
	return "Sent", ui.ToneOK
}

// line is the first facts of the text agents get, without the marks around
// names of files.
func (c CodeFacts) line() string {
	var out string
	for _, l := range strings.Split(c.Text, "\n") {
		fact, ok := strings.CutPrefix(l, "- ")
		if !ok {
			continue
		}
		fact = strings.ReplaceAll(fact, "`", "")
		if out != "" && len(out)+len(fact) > 100 {
			break
		}
		out = strings.TrimSpace(out + " " + fact)
	}
	return wording.Shorten(out, 160)
}

func (f FileFacts) value() (string, string) {
	switch {
	case f.Unread || !f.Known:
		return "Not checked yet", ""
	case f.Looked == 0:
		return "Off", ""
	case f.Missing > 0:
		return strconv.Itoa(f.Missing) + " missing", ui.ToneWarn
	}
	return "All there", ui.ToneOK
}
