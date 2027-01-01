// Package wspages works out what a workspace's four pages say (Home,
// Defaults, People, Workspace; docs/design/lean/README.md, "Pages"): their
// tabs, the row of a repository, how many repositories differ from a default,
// and what each role may do. It takes saved facts as arguments, reads nothing
// and knows no server.
package wspages

import (
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Tab is one of the pages' tabs.
type Tab struct {
	Text, Link string
	On         bool
}

// paths are the pages after the workspace's address.
var paths = map[featurelist.Page]string{featurelist.Home: "", featurelist.Defaults: "/defaults", featurelist.WorkspaceKnowledge: "/knowledge", featurelist.People: "/people", featurelist.Workspace: "/settings"}

// Tabs are the tabs of the workspace at base with on open. Defaults and
// Knowledge have none with one repository, which has nobody to share with (its
// own Knowledge page is the one that counts); their addresses still answer.
func Tabs(base string, on featurelist.Page, repos int) []Tab {
	var out []Tab
	for _, p := range []featurelist.Page{featurelist.Home, featurelist.Defaults, featurelist.WorkspaceKnowledge, featurelist.People, featurelist.Workspace} {
		if (p == featurelist.Defaults || p == featurelist.WorkspaceKnowledge) && repos < 2 {
			continue
		}
		out = append(out, Tab{Text: Name(p), Link: base + paths[p], On: p == on})
	}
	return out
}

// questions are what each page answers, under its title.
var questions = map[featurelist.Page]string{
	featurelist.Home:     "Which of your repositories needs someone?",
	featurelist.Defaults: "What does every repository start with?",
	// The Knowledge page puts the workspace's name in (KnowledgeLine).
	featurelist.People:    "Who is here, and what may they do?",
	featurelist.Workspace: "What is this workspace, and what is connected to it?",
}

// Name is the name of page p on its tab and in its head.
func Name(p featurelist.Page) string {
	if p == featurelist.WorkspaceKnowledge {
		return string(featurelist.Knowledge)
	}
	return string(p)
}

// KnowledgeLine is what the workspace's Knowledge page asks under its title.
func KnowledgeLine(workspace string) string {
	return "What do agents know in every repository of " + workspace + "?"
}

// Head is page p's head.
func Head(p featurelist.Page) ui.PageHead {
	return ui.PageHead{Title: Name(p), Line: questions[p]}
}

// held are the features whose values a row of Defaults stands for: those it
// opens, and the rare ones under each.
func held(f featurelist.Feature) []featurelist.Feature {
	out := []featurelist.Feature{f}
	for _, id := range f.Holds {
		h, _ := featurelist.ByID(id)
		out = append(out, h)
		out = append(out, featurelist.Rare(id)...)
	}
	return out
}

// Settings are the settings behind f's row on Defaults.
func Settings(f featurelist.Feature) (out []levels.Setting) {
	for _, h := range held(f) {
		out = append(out, h.Settings...)
	}
	return out
}

// Holder is the row of Defaults that id's panel is reached from.
func Holder(id string) (featurelist.Feature, bool) {
	for _, page := range []featurelist.Page{featurelist.Defaults, featurelist.WorkspaceKnowledge} {
		for _, s := range featurelist.Sections(page) {
			for _, f := range s.Features {
				if f.ID != id && slices.ContainsFunc(held(f), func(h featurelist.Feature) bool { return h.ID == id }) {
					return f, true
				}
			}
		}
	}
	return featurelist.Feature{}, false
}

// OnKnowledge reports whether panel id is on a workspace's Knowledge page: a
// row of it, or held by one.
func OnKnowledge(id string) bool {
	f, ok := featurelist.ByID(id)
	if !ok {
		return false
	}
	if f.Page == featurelist.WorkspaceKnowledge {
		return true
	}
	h, ok := Holder(id)
	return ok && h.Page == featurelist.WorkspaceKnowledge
}

// PanelOf is the feature that saves set.
func PanelOf(set levels.Setting) string {
	for _, f := range featurelist.All() {
		if slices.Contains(f.Settings, set) {
			return f.ID
		}
	}
	return ""
}

// Differs says how many of the repositories seen changed a default: names are
// the ones that did, by setting; nil when that isn't known, and nothing is said.
func Differs(sets []levels.Setting, names map[levels.Setting][]string, seen int) (text, tone string) {
	if names == nil {
		return "", ""
	}
	who := map[string]bool{}
	for _, set := range sets {
		for _, name := range names[set] {
			who[strings.ToLower(name)] = true
		}
	}
	if len(who) == 0 {
		return "Same everywhere", ""
	}
	verb := " differ"
	if len(who) == 1 {
		verb = " differs"
	}
	return strconv.Itoa(len(who)) + " of " + strconv.Itoa(max(seen, len(who))) + verb, ui.ToneWarn
}

// Repo is what Home knows about one repository.
type Repo struct {
	Name, Href string
	// Known: its numbers were read. State is its state in words when it is
	// neither fine nor waiting for the person; Red says main is broken.
	Known, Red bool
	State      string
	// Needs is how many things need the person, Agents how many work, and
	// Merged how many changes merged this week (-1: not counted).
	Needs, Agents, Merged int
	// Setup is its Setup button: where its page is, where its panel is (it
	// opens beside the list), and how many steps are left (-1: not known).
	// Without Setup.Page there is no button.
	Setup SetupButton
}

// SetupButton is the Setup button on a repository's row.
type SetupButton struct {
	Page, Panel string
	Left        int
}

// Label says how many steps are left, or that none is.
func (b SetupButton) Label() string {
	switch {
	case b.Left < 0:
		return "Setup: checking"
	case b.Left == 0:
		return "Setup: done"
	}
	return "Setup: " + strconv.Itoa(b.Left) + " left"
}

// A paused repository's State: everything is paused, or only starting agents.
const (
	Paused       = "Paused"
	StartsPaused = "Starts paused"
)

// Row is r's row on Home: who works on it and what merged, and what needs the
// person there. A pause comes before what needs the person, as resuming is
// what most of it waits for; the line then has the number.
func (r Repo) Row() ui.Row {
	row := ui.Row{Title: r.Name, Href: r.Href, Value: "All good"}
	var line []string
	if r.Agents > 0 {
		line = append(line, wording.Count(r.Agents, "agent", "agents")+" working.")
	}
	if r.Merged >= 0 {
		line = append(line, strconv.Itoa(r.Merged)+" merged this week.")
	}
	paused := !r.Red && (r.State == Paused || r.State == StartsPaused)
	if paused && r.Needs > 0 {
		line = append(line, wording.Count(r.Needs, "thing needs", "things need")+" you.")
	}
	row.Line = strings.Join(line, " ")
	if r.Setup.Page != "" {
		row.Action = &ui.Action{Label: r.Setup.Label(), Href: r.Setup.Page, Get: r.Setup.Panel, Target: "#panel", Swap: "outerHTML",
			Aria: r.Setup.Label() + ", " + r.Name}
	}
	switch {
	case paused:
		row.Value, row.Tone = r.State, ui.ToneWarn
	case !r.Known:
		row.Value = "No numbers yet"
	case r.Red:
		row.Value, row.Tone = r.State, ui.ToneWarn
	case r.Needs == 1:
		row.Value, row.Tone = "1 needs you", ui.ToneWarn
	case r.Needs > 1:
		row.Value, row.Tone = strconv.Itoa(r.Needs)+" need you", ui.ToneWarn
	case r.State != "":
		row.Value = r.State
	}
	return row
}

// Role is one of the four roles and what it may do.
type Role struct{ Key, Name, Line string }

// Roles are the four roles, the least first, each with what it adds to the
// one before (docs/design/lean/README.md, "Easier than today").
var Roles = []Role{
	{"viewer", "Viewer", "Sees names, numbers, settings and task titles, never code."},
	{"member", "Member", "Also groups repositories."},
	{"admin", "Admin", "Also makes rules stricter and invites people."},
	{"owner", "Owner", "Also gives every role and renames the workspace."},
}

// RoleRows are Roles as rows, for the end of People.
func RoleRows() (out []ui.Row) {
	for _, r := range Roles {
		out = append(out, ui.Row{Title: r.Name, Line: r.Line})
	}
	return out
}
