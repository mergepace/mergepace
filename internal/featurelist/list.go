// Package featurelist lists every feature of the app once: its name, its one
// line, the page and section it is on, the words people call it by, the
// settings it saves and the page actions it answers for
// (docs/design/lean/README.md, "One list of features"). Pages, side panels
// and Find read it, and its tests fail when a setting or a page action has no
// place, or two.
//
// It holds no HTML and knows no server. Allowed values, defaults and which
// direction is looser stay in internal/levels and internal/settings: the
// choices here are only the few a panel offers (internal/web/panels).
package featurelist

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
)

// Page is a page of the app, by the name on its tab.
type Page string

// The pages (the design's "Pages" table).
const (
	Today     Page = "Today"
	Work      Page = "Work"
	Agents    Page = "Agents"
	Knowledge Page = "Knowledge"
	Merging   Page = "Merging"
	Report    Page = "Report"
	Needs     Page = "Needs you"
	Settings  Page = "Settings"
	Home      Page = "Home"
	Defaults  Page = "Defaults"
	People    Page = "People"
	Workspace Page = "Workspace"
	Cases     Page = "Cases"
)

// WorkspaceKnowledge is a workspace's Knowledge page: the tab says
// "Knowledge", as a repository's does, and its rows are what every
// repository of the workspace gets.
const WorkspaceKnowledge Page = "Knowledge for everyone"

// Repository is the light page of one repository, at its /setup: its Setup,
// what changed in it, its data and Stop using Mergepace there. It is no tab:
// the repository menu and Home lead to it.
const Repository Page = "Repository"

// Feature is one feature: a row on its page that opens a side panel.
type Feature struct {
	ID, Name, Line string
	Page           Page
	Section        string
	// Of is the feature whose panel holds this one, a value few people
	// change ("Changed less often"); it has no row on the page then.
	Of string
	// Words are what people call it, for Find.
	Words []string
	// Settings are the settings it saves; each is in one feature only.
	Settings []levels.Setting
	// Keys are what it shows or saves beside Settings: a part of one (Ask), a
	// choice kept with the repository, or a key of the settings file.
	Keys []string
	// Routes are the page actions it answers for ("POST /r/{owner}/…"); a
	// {provider} stands for the code host's own name in an address.
	Routes []string
	// About is the panel's first sentence; empty, it is Line. Cost is what
	// using it costs, Needs what it needs first.
	About, Cost, Needs string
	// Final: what it does can't be undone (a red button, no Undo).
	Final bool
	// Confirm is what has to be typed first ("workspace" or "account": its
	// name); empty for none.
	Confirm string
	// Each marks a feature there can be many of (a task, a person): its page
	// draws one for each, so it is no row of a section.
	Each bool
	// Holds are the features whose panels a workspace default opens.
	Holds []string
	// Asks are its panel's questions. Switch, when set, is the key of the one
	// that turns it on: its value "off" is no choice but the Turn off button.
	Asks   []Ask
	Switch string
}

// Ask is one question of a panel: up to 4 choices, a value to type, or both
// (another number than the ones offered).
type Ask struct {
	// Key is a setting, or one of the feature's Keys.
	Key     string
	Text    string
	Choices []Choice
	Field   *Field
}

// Choice is one choice: the value saved, its name and up to one line.
type Choice struct{ Value, Name, Line string }

// Field is a value to type.
type Field struct {
	Kind        string
	Label, Hint string
	// Unit is what a number counts ("minutes").
	Unit string
}

// The kinds of Field.
const (
	Text    = "text"
	Long    = "long"  // several lines of text
	List    = "lines" // one entry a line
	Number  = "number"
	Address = "address"
	Tokens  = "tokens" // an amount such as 500M
	Hour    = "hour"   // a whole hour of the day
	Days    = "days"   // days of the week, each a button
	Zone    = "zone"   // a time zone
)

// Names are what the list leaves open, as only an adapter names a code host
// or a task tool: a text says {host} (its name), {hostkey} (its name in
// settings) and {trackers} ("A, B or C").
type Names struct{ Host, HostKey, Trackers string }

// For is f with n's names in every text, value and key.
func (f Feature) For(n Names) Feature {
	put := strings.NewReplacer("{host}", n.Host, "{hostkey}", n.HostKey, "{trackers}", n.Trackers).Replace
	each := func(list []string) []string {
		out := make([]string, len(list))
		for i, s := range list {
			out[i] = put(s)
		}
		return out
	}
	f.Name, f.Line, f.About, f.Cost, f.Needs = put(f.Name), put(f.Line), put(f.About), put(f.Cost), put(f.Needs)
	f.Keys = each(f.Keys)
	f.Words = strings.Fields(strings.ToLower(strings.ReplaceAll(strings.Join(each(f.Words), " "), ",", "")))
	asks := slices.Clone(f.Asks)
	for i, a := range asks {
		a.Key, a.Text, a.Choices = put(a.Key), put(a.Text), slices.Clone(a.Choices)
		for j, c := range a.Choices {
			a.Choices[j] = Choice{Value: put(c.Value), Name: put(c.Name), Line: put(c.Line)}
		}
		asks[i] = a
	}
	f.Asks = asks
	return f
}

// Section is one section of a page and its rows, in order.
type Section struct {
	Name     string
	Features []Feature
}

// All is every feature, page by page.
func All() []Feature { return slices.Clone(all) }

// ByID finds a feature.
func ByID(id string) (Feature, bool) {
	i := slices.IndexFunc(all, func(f Feature) bool { return f.ID == id })
	if i < 0 {
		return Feature{}, false
	}
	return all[i], true
}

// ThisRepository is the section of the Repository page: the repository's own
// setup, history, data and leaving. The page shows its name in its place.
const ThisRepository = "This repository"

// Sections are page p's sections in page order: its rows, without the rare
// values (Rare) and without those its page draws one by one (Each).
func Sections(p Page) []Section {
	var out []Section
	for _, f := range all {
		if f.Page != p || f.Of != "" || f.Each {
			continue
		}
		i := slices.IndexFunc(out, func(s Section) bool { return s.Name == f.Section })
		if i < 0 {
			out = append(out, Section{Name: f.Section})
			i = len(out) - 1
		}
		out[i].Features = append(out[i].Features, f)
	}
	return out
}

// Rare are the features under "Changed less often" in feature of's panel.
func Rare(of string) []Feature {
	var out []Feature
	for _, f := range all {
		if of != "" && f.Of == of {
			out = append(out, f)
		}
	}
	return out
}

// all is the list, put together once. A rare value is on its feature's page
// and section, so only its Of is written down.
var all = func() []Feature {
	list := slices.Concat(todayFeatures, workFeatures, agentsFeatures, knowledgeFeatures, mergingFeatures, reportFeatures, placeFeatures)
	for i, f := range list {
		if f.Of == "" {
			continue
		}
		j := slices.IndexFunc(list, func(o Feature) bool { return o.ID == f.Of })
		if j < 0 {
			panic("featurelist: " + f.ID + " is under " + f.Of + ", which isn't a feature")
		}
		list[i].Page, list[i].Section = list[j].Page, list[j].Section
	}
	return list
}()

// Offer is one row of the first setup's "What else should your agents do?"
// (docs/design/defaults/README.md, section 4): a job the first setup offers
// to turn on, in the row's own words. What it saves, whether it is picked
// in advance and who does it are internal/extrajobs'.
type Offer struct {
	// ID names the row; Feature is the feature whose panel turns the job on
	// or off afterwards.
	ID, Feature string
	// Name is the row's text, Cost what the row says it costs, Line what
	// else it says (the QA tester and the improver open issues).
	Name, Cost, Line string
	// Note stands under the value the row asks for, when it asks for one.
	Note string
	// Of is the row this one stands under (↳): it is picked on its own.
	Of string
}

// The rows' IDs.
const (
	OfferPlanner      = "planner"
	OfferHelper       = "helper"
	OfferFix          = "fix"
	OfferSecurity     = "security"
	OfferQA           = "qa"
	OfferDocs         = "docs"
	OfferReleaseNotes = "release_notes"
	OfferImprover     = "improver"
)

// offers are the rows, in the design's order. The issue sorter is never one:
// it reads strangers' text, so it needs an agent of its own that can only
// read.
var offers = []Offer{
	{ID: OfferPlanner, Feature: "planner", Name: "Answer builders' questions", Cost: "A run only when a builder asks"},
	{ID: OfferHelper, Feature: "helper", Name: "Explain what is stuck", Cost: "Nothing from your agents"},
	{ID: OfferFix, Feature: "stuck", Of: OfferHelper, Name: "Fix what is safe by itself", Cost: "Nothing, or one extra fixer"},
	{ID: OfferSecurity, Feature: "security", Name: "Check security after merging", Cost: "One run a week"},
	{ID: OfferQA, Feature: "qa", Name: "Test the app like a person", Cost: "One run after each deploy, or one a day",
		Line: "It opens issues in this repository.", Note: "It clicks and types there like a person. Use a test address if this one holds real data."},
	{ID: OfferDocs, Feature: "docs", Name: "Keep the docs up to date", Cost: "At most 10 small tasks a day"},
	{ID: OfferReleaseNotes, Feature: "z_notes", Of: OfferDocs, Name: "Write release notes each week", Cost: "One small task a week"},
	{ID: OfferImprover, Feature: "improver", Name: "Suggest improvements", Cost: "At most one run a day", Line: "It opens issues in this repository."},
}

// Offers are the first setup's rows, in order.
func Offers() []Offer { return slices.Clone(offers) }
